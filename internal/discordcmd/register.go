package discordcmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// ciGroup is the /admin subcommand group of the CI switch.
const ciGroup = "ci"

const (
	registerTimeout = 15 * time.Second
	// permManageGuild hides /admin from members without "Manage Server".
	permManageGuild = "32"

	optSubcommand      = 1
	optSubcommandGroup = 2
	optString          = 3
	optUser            = 6
)

type commandOption struct {
	Type         int             `json:"type"`
	Name         string          `json:"name"`
	Description  string          `json:"description"`
	Required     bool            `json:"required,omitempty"`
	Autocomplete bool            `json:"autocomplete,omitempty"`
	Choices      []choice        `json:"choices,omitempty"`
	Options      []commandOption `json:"options,omitempty"`
}

type commandDef struct {
	Name                     string          `json:"name"`
	Description              string          `json:"description"`
	DefaultMemberPermissions string          `json:"default_member_permissions"`
	Options                  []commandOption `json:"options"`
}

func userOpt() commandOption {
	return commandOption{Type: optUser, Name: "user", Description: "Discord user", Required: true}
}

func githubOpt(desc string) commandOption {
	return commandOption{Type: optString, Name: "github", Description: desc, Required: true, Autocomplete: true}
}

func ciOpt() commandOption {
	opt := commandOption{Type: optString, Name: "ci", Description: "Which CI run outcomes to ping them for (default: failures only)"}
	for _, ci := range ciOrder {
		opt.Choices = append(opt.Choices, choice{Name: ciLabels[ci], Value: ci})
	}
	return opt
}

func repoOpt() commandOption {
	return commandOption{Type: optString, Name: "repo", Description: "Repositories separated by commas, or * for the whole org", Required: true, Autocomplete: true}
}

// commands is the full /admin command tree, with the CI switch if it is on.
func commands(ci bool) []commandDef {
	sub := func(name, desc string, opts ...commandOption) commandOption {
		return commandOption{Type: optSubcommand, Name: name, Description: desc, Options: opts}
	}
	page := commandOption{Type: optString, Name: "page", Description: "Page number (starts at 1)"}
	defs := []commandDef{{
		Name:                     adminCommand,
		Description:              "Manage pingcord GitHub ↔ Discord links",
		DefaultMemberPermissions: permManageGuild,
		Options: []commandOption{
			sub("link", "Link a Discord user to a GitHub account", userOpt(), githubOpt("GitHub username")),
			sub("unlink", "Remove a Discord user's link", userOpt()),
			sub("list", "Show links and watches", page),
			sub("unlinked", "Org members without a link, excluding ignored users", page),
			sub("ignored", "Show ignored GitHub users", page),
			sub("ignore", "Never ping a GitHub user", githubOpt("GitHub username to ignore")),
			sub("unignore", "Allow pinging an ignored GitHub user again", githubOpt("Ignored GitHub username")),
			sub("watch", "Ping someone for all activity in a repo or the whole org", userOpt(), repoOpt(), ciOpt()),
			sub("unwatch", "Stop watches (repo * is the org-wide one)", userOpt(), repoOpt()),
		},
	}}
	if ci {
		defs[0].Options = append(defs[0].Options, commandOption{
			Type: optSubcommandGroup, Name: ciGroup, Description: "Where CI runs: GitHub or Ubicloud",
			Options: []commandOption{
				sub("status", "Show where each repository's CI runs and the next automatic switch"),
				sub("github", "Run CI on GitHub's own machines now"),
				sub("ubicloud", "Run CI on Ubicloud now, until next month"),
				sub("notify-list", "Show who is pinged about CI switches"),
				sub("notify-add", "Ping someone about CI switches", userOpt()),
				sub("notify-remove", "Stop pinging someone about CI switches", userOpt()),
			},
		})
	}
	return defs
}

// RegisterCommands bulk-overwrites the guild's slash commands with /admin.
// ci adds the CI switch's commands. It is idempotent and safe to call on every start. Errors never include the
// bot token.
func RegisterCommands(ctx context.Context, client *http.Client, apiBase, appID, guildID, botToken string, ci bool) error {
	if client == nil {
		client = &http.Client{Timeout: registerTimeout}
	}
	body, err := json.Marshal(commands(ci))
	if err != nil {
		return fmt.Errorf("register commands: encode: %w", err)
	}
	endpoint := strings.TrimRight(apiBase, "/") + "/applications/" + url.PathEscape(appID) +
		"/guilds/" + url.PathEscape(guildID) + "/commands"

	req, err := http.NewRequestWithContext(ctx, http.MethodPut, endpoint, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("register commands: build request: %w", err)
	}
	req.Header.Set("Authorization", "Bot "+botToken)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "DiscordBot (https://github.com/benpsk/pingcord, 1)")

	resp, err := client.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return fmt.Errorf("register commands: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("register commands: discord returned %d: %s", resp.StatusCode, strings.TrimSpace(string(respBody)))
	}
	return nil
}
