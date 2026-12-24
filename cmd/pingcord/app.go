package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/benpsk/pingcord/internal/ciswitch"
	"github.com/benpsk/pingcord/internal/config"
	"github.com/benpsk/pingcord/internal/discord"
	"github.com/benpsk/pingcord/internal/discordcmd"
	"github.com/benpsk/pingcord/internal/githubapi"
	"github.com/benpsk/pingcord/internal/notify"
	"github.com/benpsk/pingcord/internal/server"
	"github.com/benpsk/pingcord/internal/store"
	"github.com/benpsk/pingcord/internal/telegram"
)

const (
	shutdownTimeout     = 10 * time.Second
	startupCheckTimeout = 15 * time.Second
	tokenExpiryWarning  = 14 * 24 * time.Hour
)

// serve wires everything together and runs the HTTP server until ctx ends.
func serve(ctx context.Context, getenv func(string) string, logOut io.Writer) error {
	cfg, err := config.Load(getenv)
	if err != nil {
		return err
	}
	log := slog.New(slog.NewJSONHandler(logOut, &slog.HandlerOptions{Level: cfg.LogLevel}))

	st, err := store.Open(ctx, cfg.DBPath)
	if err != nil {
		return fmt.Errorf("open store: %w", err)
	}
	defer func() { _ = st.Close() }()

	if err := st.BindProvider(ctx, cfg.Provider); err != nil {
		return err
	}

	gh := githubapi.NewClient(cfg.GitHub.APIBaseURL, cfg.GitHub.Token, cfg.GitHub.Org, nil)
	dir := githubapi.NewDirectory(gh, st, githubapi.WithLogger(log))
	var interactions http.Handler
	var telegramHandler http.Handler
	var commands *discordcmd.Handler
	var switcher *ciswitch.Switcher
	var events server.EventHandler
	newNotifier := func(s notify.Sender) *notify.Notifier {
		return notify.New(st, dir, s, notify.WithLogger(log), notify.WithIgnoreBots(cfg.IgnoreBots))
	}
	if cfg.Provider == "telegram" {
		t := cfg.Telegram
		client := telegram.NewClient(t.APIBaseURL, t.BotToken, t.AdminIDs, nil)
		events = newNotifier(client)
		commands = discordcmd.NewHandler(discordcmd.Config{
			Org:     cfg.GitHub.Org,
			IsAdmin: func(id string) bool { return slices.Contains(t.AdminIDs, id) },
		}, st, dir, client, discordcmd.WithLogger(log))
		telegramHandler = telegram.NewHandler(t.WebhookSecret, client, commands, log)
	} else {
		client := discord.NewWebhookClient(cfg.Discord.WebhookURL, nil)
		events = newNotifier(client)
		cmdCfg := discordcmd.Config{
			PublicKey:  cfg.Discord.PublicKey,
			GuildID:    cfg.Discord.GuildID,
			AppID:      cfg.Discord.AppID,
			APIBaseURL: cfg.Discord.APIBaseURL,
			Org:        cfg.GitHub.Org,
			IsAdmin:    cfg.IsAdmin,
		}
		if ci := cfg.CISwitch; ci.Enabled {
			switcher = ciswitch.New(
				ciswitch.Config{Runner: ci.Runner, AdminIDs: cfg.AdminDiscordIDs},
				gh, st, client, events, ciswitch.WithLogger(log))
			events, cmdCfg.CI = switcher, switcher
		}
		commands = discordcmd.NewHandler(cmdCfg, st, dir, client, discordcmd.WithLogger(log))
		interactions = commands
		go registerCommands(ctx, cfg.Discord, switcher != nil, log)
	}
	go checkGitHubAccess(ctx, gh, dir, log)

	handler := server.NewHandler(server.Options{
		WebhookSecret: cfg.GitHub.WebhookSecret,
		Org:           cfg.GitHub.Org,
		Events:        events,
		Interactions:  interactions,
		Telegram:      telegramHandler,
		Logger:        log,
	})

	// The switch's schedule ends with the server, even if listening fails.
	runCtx, stop := context.WithCancel(ctx)
	defer stop()
	var schedule sync.WaitGroup
	if switcher != nil {
		log.Info("ci switch on", "runner", cfg.CISwitch.Runner)
		schedule.Go(func() { switcher.Run(runCtx) })
	}
	err = listen(ctx, server.NewHTTPServer(cfg.Addr, handler), log)
	stop()
	commands.Wait() // flush in-flight audit announcements
	schedule.Wait()
	if switcher != nil {
		switcher.Wait() // finish a CI switch in progress
	}
	return err
}

func listen(ctx context.Context, srv *http.Server, log *slog.Logger) error {
	errCh := make(chan error, 1)
	go func() {
		log.Info("pingcord listening", "addr", srv.Addr, "version", version)
		errCh <- srv.ListenAndServe()
	}()

	select {
	case err := <-errCh:
		return fmt.Errorf("http server: %w", err)
	case <-ctx.Done():
	}

	log.Info("shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		return fmt.Errorf("shutdown: %w", err)
	}
	if err := <-errCh; err != nil && !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("http server: %w", err)
	}
	return nil
}

// checkGitHubAccess verifies the token at startup, warns before it expires,
// and warms the org member and repo caches used by /admin autocomplete.
func checkGitHubAccess(ctx context.Context, gh *githubapi.Client, dir *githubapi.Directory, log *slog.Logger) {
	ctx, cancel := context.WithTimeout(ctx, startupCheckTimeout)
	defer cancel()

	expiry, err := gh.CheckAccess(ctx)
	switch {
	case err != nil:
		log.Error("GITHUB_TOKEN cannot read org members; @mentions and team pings will not resolve",
			"org", gh.Org(), "error", err)
	case expiry.IsZero():
		log.Info("github token ok", "org", gh.Org())
	case time.Until(expiry) < tokenExpiryWarning:
		log.Warn("GITHUB_TOKEN expires soon; rotate it", "expires", expiry)
	default:
		log.Info("github token ok", "org", gh.Org(), "expires", expiry)
	}
	if err == nil {
		if _, err := dir.OrgMembers(ctx); err != nil {
			log.Warn("could not preload org members", "error", err)
		}
		// Only public repos are visible without the token's repository
		// access, so the count shows whether private ones are included.
		if repos, err := dir.OrgRepos(ctx); err != nil {
			log.Warn("could not list org repos; /admin watch suggests only repos seen in webhooks", "error", err)
		} else {
			log.Info("github repos visible", "count", len(repos))
		}
	}
}

// registerCommands installs /admin in the guild. Failure is logged, not
// fatal: GitHub notifications keep working without the admin commands.
func registerCommands(ctx context.Context, d config.Discord, ci bool, log *slog.Logger) {
	ctx, cancel := context.WithTimeout(ctx, startupCheckTimeout)
	defer cancel()

	if err := discordcmd.RegisterCommands(ctx, nil, d.APIBaseURL, d.AppID, d.GuildID, d.BotToken, ci); err != nil {
		log.Error("could not register /admin slash commands; check DISCORD_APP_ID, DISCORD_GUILD_ID, DISCORD_BOT_TOKEN and that the app is in the server", "error", err)
		return
	}
	log.Info("registered /admin slash commands", "guild", d.GuildID)
}
