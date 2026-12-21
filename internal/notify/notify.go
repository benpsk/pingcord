// Package notify selects linked users concerned by GitHub events and delivers
// shared Discord messages or individual Telegram notifications.
package notify

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/benpsk/pingcord/internal/discord"
	"github.com/benpsk/pingcord/internal/githubapi"
	"github.com/benpsk/pingcord/internal/githubhook"
	"github.com/benpsk/pingcord/internal/store"
)

// Store is the persistence the notifier needs.
type Store interface {
	RefreshLogins(ctx context.Context, logins map[int64]string) error
	LinksByGitHubIDs(ctx context.Context, ids []int64) (map[int64]store.Link, error)
	IgnoredIDs(ctx context.Context, ids []int64) (map[int64]bool, error)
	WatchersFor(ctx context.Context, repo string) ([]store.Watcher, error)
	RecordRepo(ctx context.Context, name string) error
}

// Directory resolves GitHub identities.
type Directory interface {
	ResolveLogins(ctx context.Context, logins []string) (map[string]int64, error)
	TeamMembers(ctx context.Context, team string) ([]githubapi.User, error)
}

// Sender delivers a shared message or an admin audit envelope.
type Sender interface {
	Send(ctx context.Context, msg discord.Message) error
}

// DirectSender delivers a separate message to each selected recipient. Each
// envelope contains only that recipient's reasons, before shared-channel caps.
type DirectSender interface {
	SendDirect(ctx context.Context, msg discord.Message, userID string) error
}

// Result describes what Handle did, for logging.
type Result struct {
	Pinged   []string // Platform user IDs successfully notified
	Unlinked []string // GitHub logins that would have been pinged but have no link
}

// Notifier turns events into notifications for selected platform users.
type Notifier struct {
	store      Store
	dir        Directory
	sender     Sender
	ignoreBots bool
	log        *slog.Logger
	now        func() time.Time
}

// Option configures a Notifier.
type Option func(*Notifier)

// WithLogger sets the logger.
func WithLogger(l *slog.Logger) Option { return func(n *Notifier) { n.log = l } }

// WithClock overrides the time source (for tests).
func WithClock(now func() time.Time) Option { return func(n *Notifier) { n.now = now } }

// WithIgnoreBots controls whether bot actors and bot recipients are skipped
// (default true).
func WithIgnoreBots(v bool) Option { return func(n *Notifier) { n.ignoreBots = v } }

// New returns a Notifier.
func New(st Store, dir Directory, sender Sender, opts ...Option) *Notifier {
	n := &Notifier{store: st, dir: dir, sender: sender, ignoreBots: true, log: slog.Default(), now: time.Now}
	for _, opt := range opts {
		opt(n)
	}
	return n
}

// candidate is a GitHub user who may be pinged, with one reason. self
// candidates are pinged even when they triggered the event.
type candidate struct {
	id     int64
	login  string
	isBot  bool
	reason string
	self   bool
}

// recipient is a Discord user to ping with all of their reasons.
type recipient struct {
	discordID string
	reasons   []string
}

// Handle notifies everyone ev concerns. Lookup problems for individual users
// are logged and skipped; store and delivery failures are returned so the
// webhook delivery fails and can be redelivered from GitHub.
func (n *Notifier) Handle(ctx context.Context, ev githubhook.Event) (Result, error) {
	if len(ev.Users) > 0 {
		if err := n.store.RefreshLogins(ctx, ev.Users); err != nil {
			n.log.WarnContext(ctx, "refresh logins failed", "error", err)
		}
	}
	if name := repoName(ev.Repo); name != "" {
		if err := n.store.RecordRepo(ctx, name); err != nil {
			n.log.WarnContext(ctx, "record repo failed", "repo", name, "error", err)
		}
	}
	if n.ignoreBots && ev.Actor.IsBot {
		return Result{}, nil
	}

	all, err := n.candidates(ctx, ev)
	if err != nil {
		return Result{}, err
	}
	cands, err := n.filter(ctx, ev.Actor, all)
	if err != nil {
		return Result{}, err
	}
	recipients, unlinked, err := n.link(ctx, cands)
	if err != nil {
		return Result{}, err
	}
	res := Result{Unlinked: unlinked}
	if len(recipients) == 0 {
		return res, nil
	}

	if direct, ok := n.sender.(DirectSender); ok {
		var errs []error
		now := n.now()
		for _, r := range recipients {
			if err := direct.SendDirect(ctx, buildMessage(ev, []recipient{r}, now), r.discordID); err != nil {
				errs = append(errs, fmt.Errorf("send notification to %s: %w", r.discordID, err))
				continue
			}
			res.Pinged = append(res.Pinged, r.discordID)
		}
		return res, errors.Join(errs...)
	}

	if err := n.sender.Send(ctx, buildMessage(ev, recipients, n.now())); err != nil {
		return res, fmt.Errorf("send notification: %w", err)
	}
	for _, r := range recipients {
		res.Pinged = append(res.Pinged, r.discordID)
	}
	return res, nil
}

// Per-event caps on GitHub lookups, so one comment full of @mentions can't
// exhaust the token's rate limit or the delivery deadline.
const (
	maxMentionLookups = 25
	maxTeamMentions   = 5
)

// candidates lists everyone the event concerns, in display order: role
// targets, then @user mentions, then @team mentions. A requested team that
// can't be resolved is an error (the delivery fails and can be redelivered);
// unresolvable mentions are logged and skipped.
func (n *Notifier) candidates(ctx context.Context, ev githubhook.Event) ([]candidate, error) {
	var out []candidate
	for _, t := range ev.Targets {
		if t.Team == "" {
			out = append(out, candidate{id: t.User.ID, login: t.User.Login, isBot: t.User.IsBot, reason: targetReason(ev.Actor.Login, t.Reason), self: t.Self})
			continue
		}
		members, err := n.teamCandidates(ctx, t.Team, string(t.Reason)+" via @\u200b"+t.Team)
		if err != nil {
			return nil, fmt.Errorf("resolve requested team %s: %w", t.Team, err)
		}
		out = append(out, members...)
	}

	users := capList(ctx, n.log, "user mentions", ev.Mentions.Users, maxMentionLookups)
	if len(users) > 0 {
		ids, err := n.dir.ResolveLogins(ctx, users)
		if err != nil {
			n.log.WarnContext(ctx, "some mentions could not be resolved", "error", err)
		}
		for _, login := range users {
			if id, ok := ids[login]; ok {
				out = append(out, candidate{id: id, login: login, reason: string(githubhook.ReasonMentioned)})
			}
		}
	}

	for _, team := range capList(ctx, n.log, "team mentions", ev.Mentions.Teams, maxTeamMentions) {
		members, err := n.teamCandidates(ctx, team, string(githubhook.ReasonMentioned)+" via @\u200b"+team)
		if err != nil {
			n.log.WarnContext(ctx, "team members unavailable", "team", team, "error", err)
			continue
		}
		out = append(out, members...)
	}

	watchers, err := n.watcherCandidates(ctx, ev)
	if err != nil {
		return nil, err
	}
	return append(out, watchers...), nil
}

func targetReason(actor string, reason githubhook.Reason) string {
	switch reason {
	case githubhook.ReasonCommentOnIssue, githubhook.ReasonCommentOnPR, githubhook.ReasonCommentOnDiscussion,
		githubhook.ReasonApproved, githubhook.ReasonChangesRequested:
		if actor == "" {
			actor = "Someone"
		}
		return actor + " " + string(reason)
	default:
		return string(reason)
	}
}

// watcherCandidates returns everyone watching the org or this repo, once
// each, for events that concern watchers. For CI runs only watchers whose CI
// choice covers the run's outcome are returned; a person's watch on this repo
// decides over their org-wide one.
func (n *Notifier) watcherCandidates(ctx context.Context, ev githubhook.Event) ([]candidate, error) {
	if !ev.Watch.Watched() {
		return nil, nil
	}
	rows, err := n.store.WatchersFor(ctx, repoName(ev.Repo))
	if err != nil {
		return nil, fmt.Errorf("load watchers: %w", err)
	}

	var (
		order []string
		best  = map[string]store.Watcher{}
	)
	for _, w := range rows {
		prev, seen := best[w.DiscordID]
		if !seen {
			order = append(order, w.DiscordID)
		}
		if !seen || (prev.Repo == "" && w.Repo != "") {
			best[w.DiscordID] = w
		}
	}

	var out []candidate
	for _, id := range order {
		w := best[id]
		if ev.Watch.CI != "" && !store.CICovers(w.CI, ev.Watch.CI) {
			continue
		}
		out = append(out, candidate{id: w.GitHubID, login: w.GitHubLogin, reason: ev.Watch.Reason})
	}
	return out, nil
}

// repoName returns "api" for "my-org/api".
func repoName(fullName string) string {
	if _, name, ok := strings.Cut(fullName, "/"); ok {
		return name
	}
	return fullName
}

func capList(ctx context.Context, log *slog.Logger, what string, list []string, limit int) []string {
	if len(list) <= limit {
		return list
	}
	log.WarnContext(ctx, "too many "+what+" in one event; ignoring the rest", "count", len(list), "limit", limit)
	return list[:limit]
}

func (n *Notifier) teamCandidates(ctx context.Context, team, reason string) ([]candidate, error) {
	members, err := n.dir.TeamMembers(ctx, team)
	if err != nil {
		return nil, err
	}
	out := make([]candidate, 0, len(members))
	for _, m := range members {
		out = append(out, candidate{id: m.ID, login: m.Login, reason: reason})
	}
	return out, nil
}

// filter drops the actor (unless the candidate is about their own action, like
// a CI run they started), bots (when configured) and ignored users.
func (n *Notifier) filter(ctx context.Context, actor githubhook.User, cands []candidate) ([]candidate, error) {
	ids := make([]int64, 0, len(cands))
	for _, c := range cands {
		ids = append(ids, c.id)
	}
	ignored, err := n.store.IgnoredIDs(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("load ignored users: %w", err)
	}

	out := make([]candidate, 0, len(cands))
	for _, c := range cands {
		isBot := c.isBot || strings.HasSuffix(c.login, "[bot]")
		if c.id <= 0 || (c.id == actor.ID && !c.self) || ignored[c.id] || (n.ignoreBots && isBot) {
			continue
		}
		out = append(out, c)
	}
	return out, nil
}

// link maps candidates to Discord users, grouping reasons per person in
// first-seen order, and reports candidates that have no link.
func (n *Notifier) link(ctx context.Context, cands []candidate) ([]recipient, []string, error) {
	ids := make([]int64, 0, len(cands))
	for _, c := range cands {
		ids = append(ids, c.id)
	}
	links, err := n.store.LinksByGitHubIDs(ctx, ids)
	if err != nil {
		return nil, nil, fmt.Errorf("load links: %w", err)
	}

	var (
		recipients []recipient
		unlinked   []string
		index      = map[string]int{}
		seenLogin  = map[string]bool{}
	)
	for _, c := range cands {
		l, ok := links[c.id]
		if !ok {
			if !seenLogin[c.login] {
				seenLogin[c.login] = true
				unlinked = append(unlinked, c.login)
			}
			continue
		}
		i, ok := index[l.DiscordID]
		if !ok {
			i = len(recipients)
			index[l.DiscordID] = i
			recipients = append(recipients, recipient{discordID: l.DiscordID})
		}
		if !slices.Contains(recipients[i].reasons, c.reason) {
			recipients[i].reasons = append(recipients[i].reasons, c.reason)
		}
	}
	return recipients, unlinked, nil
}
