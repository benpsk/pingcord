// Package config loads and validates pingcord's configuration from the
// environment. All required values are checked at startup and every problem
// is reported at once. Secret values never appear in error messages.
package config

import (
	"crypto/ed25519"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

const (
	defaultPort          = "8080"
	defaultDBPath        = "/data/pingcord.db"
	minWebhookSecretLen  = 16
	defaultGitHubAPIURL  = "https://api.github.com"
	defaultDiscordAPIURL = "https://discord.com/api/v10"
	defaultCIRunner      = "ubicloud-standard-2"
)

var (
	snowflakeRe = regexp.MustCompile(`^[0-9]{17,20}$`)
	runnerRe    = regexp.MustCompile(`^[A-Za-z0-9._-]{1,100}$`)
	orgRe       = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,37}[A-Za-z0-9])?$`)
)

// Config is the fully validated runtime configuration.
type Config struct {
	Provider        string
	Telegram        Telegram
	Addr            string
	DBPath          string
	LogLevel        slog.Level
	IgnoreBots      bool
	AdminDiscordIDs []string
	GitHub          GitHub
	Discord         Discord
	CISwitch        CISwitch
}

// CISwitch holds the optional CI switch's settings.
type CISwitch struct {
	Enabled bool
	Runner  string // runs-on label used when GitHub's minutes run out
}

// GitHub holds GitHub-side settings.
type GitHub struct {
	WebhookSecret []byte
	Token         string
	Org           string
	APIBaseURL    string
}

// Discord holds Discord-side settings.
type Discord struct {
	WebhookURL string
	AppID      string
	PublicKey  ed25519.PublicKey
	BotToken   string
	GuildID    string
	APIBaseURL string
}

// Telegram holds Telegram delivery and inbound webhook settings.
type Telegram struct {
	BotToken      string
	WebhookSecret string
	AdminIDs      []string
	APIBaseURL    string
}

// IsAdmin reports whether the Discord user ID is a configured admin.
func (c Config) IsAdmin(discordID string) bool {
	return slices.Contains(c.AdminDiscordIDs, discordID)
}

// Load reads configuration using getenv (normally os.Getenv).
func Load(getenv func(string) string) (Config, error) {
	l := loader{getenv: getenv}

	cfg := Config{
		Addr:       l.listenAddr(),
		DBPath:     l.optional("DB_PATH", defaultDBPath),
		LogLevel:   l.logLevel("LOG_LEVEL"),
		IgnoreBots: l.boolean("IGNORE_BOTS", true),
		Provider:   l.optional("NOTIFICATION_PROVIDER", "discord"),
		GitHub: GitHub{
			WebhookSecret: []byte(l.secret("GITHUB_WEBHOOK_SECRET", minWebhookSecretLen)),
			Token:         l.required("GITHUB_TOKEN"),
			Org:           l.matching("GITHUB_ORG", orgRe, "must be a valid GitHub organization login"),
			APIBaseURL:    l.apiURL("GITHUB_API_URL", defaultGitHubAPIURL),
		},
	}
	switch cfg.Provider {
	case "discord":
		cfg.AdminDiscordIDs = l.snowflakeList("ADMIN_DISCORD_IDS")
		cfg.Discord = Discord{
			WebhookURL: l.discordWebhookURL("DISCORD_WEBHOOK_URL"),
			AppID:      l.matching("DISCORD_APP_ID", snowflakeRe, "must be a Discord ID (17-20 digits)"),
			PublicKey:  l.publicKey("DISCORD_PUBLIC_KEY"),
			BotToken:   l.required("DISCORD_BOT_TOKEN"),
			GuildID:    l.matching("DISCORD_GUILD_ID", snowflakeRe, "must be a Discord ID (17-20 digits)"),
			APIBaseURL: l.apiURL("DISCORD_API_URL", defaultDiscordAPIURL),
		}
	case "telegram":
		cfg.Telegram = Telegram{
			BotToken:      l.matching("TELEGRAM_BOT_TOKEN", regexp.MustCompile(`^[0-9]+:[A-Za-z0-9_-]+$`), "must be a bot token from BotFather"),
			WebhookSecret: l.matching("TELEGRAM_WEBHOOK_SECRET", regexp.MustCompile(`^[A-Za-z0-9_-]{16,256}$`), "must be 16-256 letters, digits, underscores or hyphens"),
			APIBaseURL:    l.apiURL("TELEGRAM_API_URL", "https://api.telegram.org"),
		}
		for part := range strings.SplitSeq(l.required("ADMIN_TELEGRAM_IDS"), ",") {
			id := strings.TrimSpace(part)
			if n, err := strconv.ParseInt(id, 10, 64); err != nil || n <= 0 || strconv.FormatInt(n, 10) != id {
				l.fail("ADMIN_TELEGRAM_IDS", "must contain positive numeric user IDs")
			} else {
				cfg.Telegram.AdminIDs = append(cfg.Telegram.AdminIDs, id)
			}
		}
	default:
		l.fail("NOTIFICATION_PROVIDER", "must be discord or telegram")
	}

	cfg.CISwitch = l.ciSwitch(cfg.Provider)

	if err := errors.Join(l.errs...); err != nil {
		return Config{}, fmt.Errorf("invalid configuration:\n%w", err)
	}
	return cfg, nil
}

// loader accumulates validation errors so all of them are reported together.
type loader struct {
	getenv func(string) string
	errs   []error
}

func (l *loader) fail(key, msg string) {
	l.errs = append(l.errs, fmt.Errorf("  %s %s", key, msg))
}

func (l *loader) value(key string) string {
	return strings.TrimSpace(l.getenv(key))
}

func (l *loader) required(key string) string {
	v := l.value(key)
	if v == "" {
		l.fail(key, "is required")
	}
	return v
}

func (l *loader) optional(key, def string) string {
	if v := l.value(key); v != "" {
		return v
	}
	return def
}

func (l *loader) secret(key string, minLen int) string {
	v := l.required(key)
	if v != "" && len(v) < minLen {
		l.fail(key, fmt.Sprintf("must be at least %d characters", minLen))
	}
	return v
}

func (l *loader) matching(key string, re *regexp.Regexp, msg string) string {
	v := l.required(key)
	if v != "" && !re.MatchString(v) {
		l.fail(key, msg)
	}
	return v
}

// apiURL reads an optional API base URL override (e.g. GitHub Enterprise).
// Tokens are sent to it, so it must be https; plain http is only allowed for
// localhost (tests, local proxies).
func (l *loader) apiURL(key, def string) string {
	v := strings.TrimRight(l.optional(key, def), "/")
	u, err := url.Parse(v)
	switch {
	case err != nil || u.Host == "":
		l.fail(key, "must be an absolute https URL")
	case u.Scheme == "https":
	case u.Scheme == "http" && isLoopback(u.Hostname()):
	default:
		l.fail(key, "must use https (plain http is only allowed for localhost)")
	}
	return v
}

func isLoopback(host string) bool {
	return host == "localhost" || host == "127.0.0.1" || host == "::1"
}

// listenAddr is LISTEN_ADDR ("127.0.0.1:8090") if set, else ":" + PORT.
func (l *loader) listenAddr() string {
	v := l.value("LISTEN_ADDR")
	if v == "" {
		return ":" + l.port("PORT")
	}
	_, port, err := net.SplitHostPort(v)
	n, perr := strconv.Atoi(port)
	if err != nil || perr != nil || n < 1 || n > 65535 {
		l.fail("LISTEN_ADDR", "must be host:port, e.g. 127.0.0.1:8090")
	}
	return v
}

func (l *loader) port(key string) string {
	v := l.optional(key, defaultPort)
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 || n > 65535 {
		l.fail(key, "must be a number between 1 and 65535")
	}
	return v
}

func (l *loader) boolean(key string, def bool) bool {
	v := l.value(key)
	if v == "" {
		return def
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		l.fail(key, "must be true or false")
		return def
	}
	return b
}

func (l *loader) logLevel(key string) slog.Level {
	var lvl slog.Level
	if err := lvl.UnmarshalText([]byte(l.optional(key, "info"))); err != nil {
		l.fail(key, "must be one of debug, info, warn, error")
		return slog.LevelInfo
	}
	return lvl
}

func (l *loader) ciSwitch(provider string) CISwitch {
	c := CISwitch{Enabled: l.boolean("CI_SWITCH", false), Runner: l.optional("CI_SWITCH_RUNNER", defaultCIRunner)}
	if c.Enabled && provider != "discord" {
		l.fail("CI_SWITCH", "works only with NOTIFICATION_PROVIDER=discord")
	}
	if !runnerRe.MatchString(c.Runner) {
		l.fail("CI_SWITCH_RUNNER", "must be one runner label, e.g. "+defaultCIRunner)
	}
	return c
}

func (l *loader) snowflakeList(key string) []string {
	raw := l.required(key)
	if raw == "" {
		return nil
	}
	var ids []string
	for part := range strings.SplitSeq(raw, ",") {
		id := strings.TrimSpace(part)
		if id == "" {
			continue
		}
		if !snowflakeRe.MatchString(id) {
			l.fail(key, fmt.Sprintf("contains an invalid Discord ID %q", id))
			continue
		}
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		l.fail(key, "must contain at least one Discord user ID")
	}
	return ids
}

// discordWebhookURL validates the URL without echoing it: it contains a token.
func (l *loader) discordWebhookURL(key string) string {
	v := l.required(key)
	if v == "" {
		return ""
	}
	u, err := url.Parse(v)
	validHost := err == nil && (u.Host == "discord.com" || u.Host == "discordapp.com" ||
		u.Host == "canary.discord.com" || u.Host == "ptb.discord.com")
	if !validHost || u.Scheme != "https" || !strings.HasPrefix(u.Path, "/api/webhooks/") {
		l.fail(key, "must be an https://discord.com/api/webhooks/... URL")
	}
	return v
}

func (l *loader) publicKey(key string) ed25519.PublicKey {
	v := l.required(key)
	if v == "" {
		return nil
	}
	b, err := hex.DecodeString(v)
	if err != nil || len(b) != ed25519.PublicKeySize {
		l.fail(key, "must be the 64-character hex public key from the Discord developer portal")
		return nil
	}
	return ed25519.PublicKey(b)
}
