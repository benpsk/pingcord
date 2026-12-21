package discordcmd

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/benpsk/pingcord/internal/store"
)

var repoNameRe = regexp.MustCompile(`^[A-Za-z0-9._-]{1,100}$`)

// ciLabels name each CI choice in the ci option's dropdown and in replies.
var ciLabels = map[string]string{
	store.CIFailure: "Failures only",
	store.CISuccess: "Successes only",
	store.CIBoth:    "Both",
}

// ciOrder is the order the CI choices are offered in.
var ciOrder = []string{store.CIFailure, store.CISuccess, store.CIBoth}

// watch makes someone a watcher: pinged for all activity in a repo, or in the
// whole org, on top of the pings they get for being involved, and for the CI
// run outcomes they chose (failures only unless ci says otherwise).
func (h *Handler) watch(ctx context.Context, in *interaction, admin string, opts []option) string {
	discordID := optionValue(opts, "user")
	if discordID == "" {
		return "Missing `user` option."
	}
	if u, ok := in.Data.Resolved.Users[discordID]; ok && u.Bot {
		return "That Discord account is a bot; watchers must be people."
	}
	ci := strings.TrimSpace(optionValue(opts, "ci"))
	if ci == "" {
		ci = store.CIFailure
	}
	if !store.ValidCI(ci) {
		return fmt.Sprintf("Unknown ci `%s`; pick failure, success or both.", sanitize(ci))
	}
	repos, msg := h.watchRepos(optionValue(opts, "repo"))
	if msg != "" {
		return msg
	}
	if linked, msg := h.isLinked(ctx, discordID); !linked {
		return msg
	}

	var watches []store.Watch
	var scopes []string
	for _, repo := range repos {
		watches = append(watches, store.Watch{DiscordID: discordID, Repo: repo, CI: ci, CreatedBy: admin})
		scopes = append(scopes, scope(repo))
	}
	if err := h.store.SetWatches(ctx, watches); err != nil {
		return h.internal(ctx, "watch", err)
	}
	where, what := strings.Join(scopes, ", "), strings.ToLower(ciLabels[ci])
	h.announce(fmt.Sprintf("👀 <@%s> set <@%s> to watch all activity in %s (CI: %s)", admin, discordID, where, what))
	return fmt.Sprintf("<@%s> now watches all activity in %s (CI: %s).", discordID, where, what)
}

func (h *Handler) unwatch(ctx context.Context, admin string, opts []option) string {
	discordID := optionValue(opts, "user")
	if discordID == "" {
		return "Missing `user` option."
	}
	repos, msg := h.watchRepos(optionValue(opts, "repo"))
	if msg != "" {
		return msg
	}

	removed, err := h.store.RemoveWatches(ctx, discordID, repos)
	if errors.Is(err, store.ErrNotFound) {
		if len(repos) > 1 {
			return "At least one selected watch is missing. No watches were removed."
		}
		return fmt.Sprintf("<@%s> isn't watching %s.", discordID, scope(repos[0]))
	}
	if err != nil {
		return h.internal(ctx, "unwatch", err)
	}
	var scopes []string
	for _, w := range removed {
		scopes = append(scopes, scope(w.Repo))
	}
	where := strings.Join(scopes, ", ")
	h.announce(fmt.Sprintf("🙈 <@%s> stopped <@%s> watching %s", admin, discordID, where))
	return fmt.Sprintf("<@%s> no longer watches %s.", discordID, where)
}

// orgWideRepo is the repo option value meaning "the whole org"; it is stored
// as an empty repo.
const orgWideRepo = "*"

func (h *Handler) watchRepos(raw string) ([]string, string) {
	var repos []string
	seen := map[string]bool{}
	for part := range strings.SplitSeq(raw, ",") {
		repo, msg := h.parseRepo(part)
		if msg != "" {
			return nil, msg
		}
		if repo == "" && strings.Contains(raw, ",") {
			return nil, "Use `*` by itself for the whole org."
		}
		key := strings.ToLower(repo)
		if !seen[key] {
			repos = append(repos, repo)
			seen[key] = true
		}
	}
	if len(repos) > 25 || len(strings.Join(repos, ",")) > 1500 {
		return nil, "Split this selection into smaller groups (up to 25 repositories and 1500 characters)."
	}
	return repos, ""
}

func (h *Handler) parseRepo(raw string) (string, string) {
	repo := strings.TrimSpace(raw)
	switch repo {
	case orgWideRepo:
		return "", ""
	case "":
		return "", "Missing `repo` option; pick a repository, or `*` for the whole org."
	}
	if org, name, ok := strings.Cut(repo, "/"); ok {
		if !strings.EqualFold(org, h.cfg.Org) {
			return "", fmt.Sprintf("Only repositories in %s can be watched.", h.cfg.Org)
		}
		repo = name
	}
	if !repoNameRe.MatchString(repo) {
		return "", fmt.Sprintf("`%s` isn't a valid repository name.", sanitize(repo))
	}
	return repo, ""
}

func (h *Handler) isLinked(ctx context.Context, discordID string) (bool, string) {
	links, err := h.store.ListLinks(ctx)
	if err != nil {
		return false, h.internal(ctx, "list links", err)
	}
	for _, l := range links {
		if l.DiscordID == discordID {
			return true, ""
		}
	}
	return false, fmt.Sprintf("<@%s> isn't linked yet. Link them first with `/admin link`.", discordID)
}

func scope(repo string) string {
	if repo == "" {
		return "the whole org"
	}
	return "`" + repo + "`"
}

// watcherLines renders "• <@id> all activity: org (CI: failures only) · api
// (CI: both)", one per user.
func watcherLines(watches []store.Watch) []string {
	var (
		order []string
		parts = map[string][]string{}
	)
	for _, w := range watches {
		if _, ok := parts[w.DiscordID]; !ok {
			order = append(order, w.DiscordID)
		}
		where := "org"
		if w.Repo != "" {
			where = w.Repo
		}
		ci := w.CI
		if ci == "" {
			ci = store.CIFailure
		}
		parts[w.DiscordID] = append(parts[w.DiscordID], fmt.Sprintf("%s (CI: %s)", where, strings.ToLower(ciLabels[ci])))
		for _, repo := range w.ExcludedRepos {
			parts[w.DiscordID] = append(parts[w.DiscordID], "except "+repo)
		}
	}
	var lines []string
	for _, id := range order {
		// Repeat the owner on continuation lines so long watch lists can span pages.
		for group := range slices.Chunk(parts[id], 10) {
			lines = append(lines, fmt.Sprintf("• <@%s> all activity: %s", id, strings.Join(group, " · ")))
		}
	}
	return lines
}
