package notify

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/benpsk/pingcord/internal/discord"
	"github.com/benpsk/pingcord/internal/githubapi"
	"github.com/benpsk/pingcord/internal/githubhook"
	"github.com/benpsk/pingcord/internal/mention"
	"github.com/benpsk/pingcord/internal/store"
)

// --- fakes -----------------------------------------------------------------

type fakeStore struct {
	links      map[int64]string // github id → discord id
	ignored    map[int64]bool
	refreshed  map[int64]string
	watchers   []store.Watcher
	repos      []string
	watchCalls int
	linkErr    error
	ignoredErr error
	refreshErr error
	watchErr   error
	repoErr    error
}

func (f *fakeStore) WatchersFor(_ context.Context, repo string) ([]store.Watcher, error) {
	f.watchCalls++
	if f.watchErr != nil {
		return nil, f.watchErr
	}
	var out []store.Watcher
	for _, w := range f.watchers {
		if w.Repo == "" || strings.EqualFold(w.Repo, repo) {
			out = append(out, w)
		}
	}
	return out, nil
}

func (f *fakeStore) RecordRepo(_ context.Context, name string) error {
	f.repos = append(f.repos, name)
	return f.repoErr
}

func (f *fakeStore) RefreshLogins(_ context.Context, logins map[int64]string) error {
	f.refreshed = logins
	return f.refreshErr
}

func (f *fakeStore) LinksByGitHubIDs(_ context.Context, ids []int64) (map[int64]store.Link, error) {
	if f.linkErr != nil {
		return nil, f.linkErr
	}
	out := map[int64]store.Link{}
	for _, id := range ids {
		if d, ok := f.links[id]; ok {
			out[id] = store.Link{GitHubID: id, DiscordID: d}
		}
	}
	return out, nil
}

func (f *fakeStore) IgnoredIDs(_ context.Context, ids []int64) (map[int64]bool, error) {
	if f.ignoredErr != nil {
		return nil, f.ignoredErr
	}
	out := map[int64]bool{}
	for _, id := range ids {
		if f.ignored[id] {
			out[id] = true
		}
	}
	return out, nil
}

type fakeDir struct {
	ids        map[string]int64
	teams      map[string][]githubapi.User
	resolveErr error
}

func (f *fakeDir) ResolveLogins(_ context.Context, logins []string) (map[string]int64, error) {
	out := map[string]int64{}
	for _, l := range logins {
		if id, ok := f.ids[l]; ok {
			out[l] = id
		}
	}
	return out, f.resolveErr
}

func (f *fakeDir) TeamMembers(_ context.Context, team string) ([]githubapi.User, error) {
	members, ok := f.teams[team]
	if !ok {
		return nil, errors.New("team not found")
	}
	return members, nil
}

type fakeSender struct {
	sent []discord.Message
	err  error
}

func (f *fakeSender) Send(_ context.Context, msg discord.Message) error {
	f.sent = append(f.sent, msg)
	return f.err
}

// --- fixtures ----------------------------------------------------------------

var (
	alice = githubhook.User{ID: 1, Login: "alice"}
	bob   = githubhook.User{ID: 2, Login: "bob"}
	carol = githubhook.User{ID: 3, Login: "carol"}
)

func setup() (*Notifier, *fakeStore, *fakeDir, *fakeSender) {
	st := &fakeStore{
		links:   map[int64]string{1: "100", 2: "200", 3: "300", 4: "400", 6: "600"},
		ignored: map[int64]bool{},
	}
	dir := &fakeDir{
		ids: map[string]int64{"alice": 1, "bob": 2, "carol": 3, "dave": 4, "erin": 5, "renovate[bot]": 6},
		teams: map[string][]githubapi.User{
			"my-org/qa": {{ID: 2, Login: "bob"}, {ID: 4, Login: "dave"}},
		},
	}
	snd := &fakeSender{}
	n := New(st, dir, snd,
		WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))),
		WithClock(func() time.Time { return time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC) }),
	)
	return n, st, dir, snd
}

func prComment() githubhook.Event {
	return githubhook.Event{
		Name: "issue_comment", Action: "created", Repo: "my-org/api", Actor: bob,
		Subject:  githubhook.Subject{Kind: githubhook.KindPR, Number: 12, Title: "Add login flow", URL: "https://github.com/my-org/api/pull/12", Author: alice},
		URL:      "https://github.com/my-org/api/pull/12#issuecomment-1",
		Excerpt:  "LGTM @carol, cc @my-org/qa",
		Targets:  []githubhook.Target{{User: alice, Reason: githubhook.ReasonCommentOnPR}},
		Mentions: mention.Result{Users: []string{"carol"}, Teams: []string{"my-org/qa"}},
		Users:    map[int64]string{1: "alice", 2: "bob"},
	}
}

// --- tests -------------------------------------------------------------------

func TestHandlePingsEveryoneConcernedExceptActor(t *testing.T) {
	n, st, _, snd := setup()

	res, err := n.Handle(context.Background(), prComment())

	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if len(snd.sent) != 1 {
		t.Fatalf("sent %d messages, want 1", len(snd.sent))
	}
	msg := snd.sent[0]
	wantContent := "<@100> — bob commented on your PR\n<@300> — bob mentioned you\n<@400> — bob mentioned you via @\u200bmy-org/qa"
	if msg.Content != wantContent {
		t.Errorf("Content =\n%s\nwant\n%s", msg.Content, wantContent)
	}
	if want := []string{"100", "300", "400"}; !reflect.DeepEqual(msg.AllowedMentions.Users, want) {
		t.Errorf("allowed users = %v, want %v", msg.AllowedMentions.Users, want)
	}
	if msg.AllowedMentions.Parse == nil || len(msg.AllowedMentions.Parse) != 0 {
		t.Errorf("Parse = %#v, want empty non-nil", msg.AllowedMentions.Parse)
	}
	if !reflect.DeepEqual(res.Pinged, []string{"100", "300", "400"}) {
		t.Errorf("res.Pinged = %v", res.Pinged)
	}
	if !reflect.DeepEqual(st.refreshed, map[int64]string{1: "alice", 2: "bob"}) {
		t.Errorf("logins not refreshed: %v", st.refreshed)
	}
}

func TestHandleGroupsReasonsPerPerson(t *testing.T) {
	n, _, _, snd := setup()
	ev := prComment()
	ev.Targets = []githubhook.Target{{User: carol, Reason: githubhook.ReasonReviewRequested}}
	ev.Mentions = mention.Result{Users: []string{"carol", "carol"}}

	if _, err := n.Handle(context.Background(), ev); err != nil {
		t.Fatal(err)
	}
	if got := snd.sent[0].Content; got != "<@300> — bob requested your review and mentioned you" {
		t.Errorf("Content = %q", got)
	}
}

func TestHandleTeamReviewRequest(t *testing.T) {
	n, _, _, snd := setup()
	ev := prComment()
	ev.Actor = alice
	ev.Targets = []githubhook.Target{{Team: "my-org/qa", Reason: githubhook.ReasonReviewRequested}}
	ev.Mentions = mention.Result{}

	if _, err := n.Handle(context.Background(), ev); err != nil {
		t.Fatal(err)
	}
	want := "<@200> — alice requested your review via @\u200bmy-org/qa\n<@400> — alice requested your review via @\u200bmy-org/qa"
	if got := snd.sent[0].Content; got != want {
		t.Errorf("Content = %q, want %q", got, want)
	}
}

func TestHandleSkipsIgnoredUnlinkedAndBots(t *testing.T) {
	n, st, _, snd := setup()
	st.ignored[3] = true // carol ignored
	ev := prComment()
	ev.Targets = []githubhook.Target{
		{User: githubhook.User{ID: 5, Login: "erin"}, Reason: githubhook.ReasonAssigned},                       // unlinked
		{User: githubhook.User{ID: 6, Login: "renovate[bot]", IsBot: true}, Reason: githubhook.ReasonAssigned}, // bot
	}
	ev.Mentions = mention.Result{Users: []string{"carol", "renovate[bot]"}}

	res, err := n.Handle(context.Background(), ev)

	if err != nil {
		t.Fatal(err)
	}
	if len(snd.sent) != 0 {
		t.Fatalf("nothing should be sent, got %+v", snd.sent)
	}
	if !reflect.DeepEqual(res.Unlinked, []string{"erin"}) {
		t.Errorf("Unlinked = %v", res.Unlinked)
	}
}

func TestHandleBotRecipientsAllowedWhenIgnoreBotsOff(t *testing.T) {
	n, _, _, snd := setup()
	n.ignoreBots = false
	ev := prComment()
	ev.Targets = []githubhook.Target{{User: githubhook.User{ID: 6, Login: "renovate[bot]", IsBot: true}, Reason: githubhook.ReasonAssigned}}
	ev.Mentions = mention.Result{}

	if _, err := n.Handle(context.Background(), ev); err != nil {
		t.Fatal(err)
	}
	if len(snd.sent) != 1 {
		t.Fatal("bot recipient should be pinged when IgnoreBots is off")
	}
}

func TestHandleIgnoresBotActors(t *testing.T) {
	n, _, _, snd := setup()
	ev := prComment()
	ev.Actor = githubhook.User{ID: 49699333, Login: "dependabot[bot]", IsBot: true}

	if _, err := n.Handle(context.Background(), ev); err != nil {
		t.Fatal(err)
	}
	if len(snd.sent) != 0 {
		t.Fatal("events from bots should be ignored")
	}
}

func TestHandleDegradesGracefullyOnLookupErrors(t *testing.T) {
	n, st, dir, snd := setup()
	st.refreshErr = errors.New("db locked")
	dir.resolveErr = errors.New("github down")
	ev := prComment()
	ev.Mentions.Teams = []string{"my-org/unknown"}

	if _, err := n.Handle(context.Background(), ev); err != nil {
		t.Fatalf("Handle should not fail on lookup errors: %v", err)
	}
	if len(snd.sent) != 1 || !strings.Contains(snd.sent[0].Content, "<@300> — bob mentioned you") {
		t.Fatalf("partial results should still be sent: %+v", snd.sent)
	}
}

func TestHandleReturnsStoreAndSendErrors(t *testing.T) {
	ctx := context.Background()

	n, st, _, _ := setup()
	st.linkErr = errors.New("db gone")
	if _, err := n.Handle(ctx, prComment()); err == nil {
		t.Error("link lookup error should be returned")
	}

	n, st, _, _ = setup()
	st.ignoredErr = errors.New("db gone")
	if _, err := n.Handle(ctx, prComment()); err == nil {
		t.Error("ignored lookup error should be returned")
	}

	n, _, _, snd := setup()
	snd.err = errors.New("discord down")
	if _, err := n.Handle(ctx, prComment()); err == nil {
		t.Error("send error should be returned")
	}
}

func TestHandleNoRecipientsSendsNothing(t *testing.T) {
	n, _, _, snd := setup()
	ev := githubhook.Event{Name: "star", Action: "created", Actor: bob}

	res, err := n.Handle(context.Background(), ev)

	if err != nil || len(snd.sent) != 0 || len(res.Pinged) != 0 {
		t.Fatalf("res=%+v err=%v sent=%d", res, err, len(snd.sent))
	}
}

func TestHandleFailsWhenRequestedTeamCannotBeResolved(t *testing.T) {
	n, _, _, snd := setup()
	ev := prComment()
	ev.Targets = []githubhook.Target{{Team: "my-org/unknown", Reason: githubhook.ReasonReviewRequested}}

	_, err := n.Handle(context.Background(), ev)

	if err == nil {
		t.Fatal("a review request whose team can't be resolved must fail the delivery so it can be redelivered")
	}
	if len(snd.sent) != 0 {
		t.Fatal("nothing should be sent on failure")
	}
}

func TestHandleCapsMentionLookups(t *testing.T) {
	n, _, dir, _ := setup()
	var asked []string
	counting := &countingDir{fakeDir: dir, asked: &asked}
	n.dir = counting
	ev := prComment()
	ev.Mentions.Users = nil
	for i := range maxMentionLookups + 50 {
		ev.Mentions.Users = append(ev.Mentions.Users, fmt.Sprintf("user%d", i))
	}
	for i := range maxTeamMentions + 3 {
		ev.Mentions.Teams = append(ev.Mentions.Teams, fmt.Sprintf("my-org/t%d", i))
	}

	if _, err := n.Handle(context.Background(), ev); err != nil {
		t.Fatal(err)
	}
	if len(asked) != maxMentionLookups {
		t.Fatalf("resolved %d logins, want cap %d", len(asked), maxMentionLookups)
	}
	if counting.teamCalls != maxTeamMentions {
		t.Fatalf("team lookups = %d, want cap %d", counting.teamCalls, maxTeamMentions)
	}
}

type countingDir struct {
	*fakeDir
	asked     *[]string
	teamCalls int
}

func (c *countingDir) ResolveLogins(ctx context.Context, logins []string) (map[string]int64, error) {
	*c.asked = append(*c.asked, logins...)
	return c.fakeDir.ResolveLogins(ctx, logins)
}

func (c *countingDir) TeamMembers(ctx context.Context, team string) ([]githubapi.User, error) {
	c.teamCalls++
	return c.fakeDir.TeamMembers(ctx, team)
}

// --- watchers ------------------------------------------------------------------

func newPR() githubhook.Event {
	return githubhook.Event{
		Name: "pull_request", Action: "opened", Repo: "my-org/api", Actor: bob,
		Subject: githubhook.Subject{Kind: githubhook.KindPR, Number: 57, Title: "Fix rounding", Author: bob},
		Watch:   githubhook.WatchActivity{Reason: "opened the PR"},
	}
}

func TestHandlePingsWatchers(t *testing.T) {
	n, st, _, snd := setup()
	st.watchers = []store.Watcher{{DiscordID: "100", Repo: "", GitHubID: 1, GitHubLogin: "alice"}}

	if _, err := n.Handle(context.Background(), newPR()); err != nil {
		t.Fatal(err)
	}
	if len(snd.sent) != 1 || snd.sent[0].Content != "<@100> — bob opened the PR" {
		t.Fatalf("sent = %+v", snd.sent)
	}
	if !reflect.DeepEqual(st.repos, []string{"api"}) {
		t.Fatalf("repo not recorded by name: %v", st.repos)
	}
}

func TestHandleWatcherRepos(t *testing.T) {
	review := newPR()
	review.Name, review.Action = "pull_request_review", "submitted"
	review.Watch = githubhook.WatchActivity{Reason: "submitted a review"}

	tests := []struct {
		name     string
		watchers []store.Watcher
		ev       githubhook.Event
		want     string
	}{
		{
			name:     "org-wide watch gets every watched event",
			watchers: []store.Watcher{{DiscordID: "100", GitHubID: 1, GitHubLogin: "alice"}},
			ev:       review,
			want:     "<@100> — bob submitted a review",
		},
		{
			name: "org-wide and repo watch ping once",
			watchers: []store.Watcher{
				{DiscordID: "100", GitHubID: 1, GitHubLogin: "alice"},
				{DiscordID: "100", Repo: "api", GitHubID: 1, GitHubLogin: "alice"},
			},
			ev:   review,
			want: "<@100> — bob submitted a review",
		},
		{
			name:     "watching another repo",
			watchers: []store.Watcher{{DiscordID: "100", Repo: "web", GitHubID: 1, GitHubLogin: "alice"}},
			ev:       review,
		},
		{
			name:     "watcher is the actor",
			watchers: []store.Watcher{{DiscordID: "200", GitHubID: 2, GitHubLogin: "bob"}},
			ev:       newPR(),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			n, st, _, snd := setup()
			st.watchers = tt.watchers

			if _, err := n.Handle(context.Background(), tt.ev); err != nil {
				t.Fatal(err)
			}
			got := ""
			if len(snd.sent) > 0 {
				got = snd.sent[0].Content
			}
			if got != tt.want {
				t.Fatalf("content = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestHandleWatcherReasonCombinesWithMention(t *testing.T) {
	n, st, _, snd := setup()
	st.watchers = []store.Watcher{{DiscordID: "300", GitHubID: 3, GitHubLogin: "carol"}}
	ev := newPR()
	ev.Mentions = mention.Result{Users: []string{"carol"}}

	if _, err := n.Handle(context.Background(), ev); err != nil {
		t.Fatal(err)
	}
	if got := snd.sent[0].Content; got != "<@300> — bob mentioned you and opened the PR" {
		t.Fatalf("content = %q", got)
	}
}

func TestHandleSkipsWatcherLookupForUnwatchableEvents(t *testing.T) {
	n, st, _, _ := setup()
	ev := newPR()
	ev.Watch = githubhook.WatchActivity{}

	if _, err := n.Handle(context.Background(), ev); err != nil {
		t.Fatal(err)
	}
	if st.watchCalls != 0 {
		t.Fatal("watchers should not be loaded for events no watcher cares about")
	}
}

func TestHandleWatcherErrors(t *testing.T) {
	n, st, _, _ := setup()
	st.watchErr = errors.New("db gone")
	if _, err := n.Handle(context.Background(), newPR()); err == nil {
		t.Fatal("watcher lookup failure should fail the delivery")
	}

	n, st, _, snd := setup()
	st.repoErr = errors.New("db busy")
	st.watchers = []store.Watcher{{DiscordID: "100", GitHubID: 1, GitHubLogin: "alice"}}
	if _, err := n.Handle(context.Background(), newPR()); err != nil || len(snd.sent) != 1 {
		t.Fatalf("recording the repo is best effort: err=%v sent=%d", err, len(snd.sent))
	}
}

type directSender struct {
	fakeSender
	ids      []string
	messages []discord.Message
	failID   string
}

func (s *directSender) SendDirect(_ context.Context, msg discord.Message, id string) error {
	s.ids = append(s.ids, id)
	s.messages = append(s.messages, msg)
	if id == s.failID {
		return errors.New("recipient blocked bot")
	}
	return nil
}

func TestDirectDeliveryIsolatesRecipientsAndContinuesAfterFailure(t *testing.T) {
	for _, failID := range []string{"", "100"} {
		t.Run("failed recipient "+failID, func(t *testing.T) {
			n, _, _, _ := setup()
			sender := &directSender{failID: failID}
			n.sender = sender
			result, err := n.Handle(context.Background(), prComment())
			if (err != nil) != (failID != "") {
				t.Fatalf("error = %v", err)
			}
			if !reflect.DeepEqual(sender.ids, []string{"100", "300", "400"}) || len(sender.sent) != 0 {
				t.Fatalf("wrong delivery paths: %+v", sender)
			}
			for i, msg := range sender.messages {
				if !reflect.DeepEqual(msg.AllowedMentions.Users, []string{sender.ids[i]}) {
					t.Fatal("recipient list leaked", msg)
				}
				for _, other := range sender.ids {
					if other != sender.ids[i] && strings.Contains(msg.Content, "<@"+other+">") {
						t.Fatal("another recipient's reasons leaked", msg.Content)
					}
				}
			}
			want := []string{"100", "300", "400"}
			if failID != "" {
				want = want[1:]
			}
			if !reflect.DeepEqual(result.Pinged, want) {
				t.Fatalf("successful deliveries: %v, want %v", result.Pinged, want)
			}
		})
	}
}

func TestDirectDeliveryDoesNotInheritSharedChannelRecipientLimit(t *testing.T) {
	n, st, _, _ := setup()
	sender := &directSender{}
	n.sender = sender
	ev := prComment()
	ev.Targets = nil
	ev.Mentions = mention.Result{}
	for i := int64(10); i < 160; i++ {
		id := fmt.Sprint(i)
		st.links[i] = id
		ev.Targets = append(ev.Targets, githubhook.Target{User: githubhook.User{ID: i, Login: "user" + id}, Reason: githubhook.ReasonAssigned})
	}
	result, err := n.Handle(context.Background(), ev)
	if err != nil || len(result.Pinged) != 150 || len(sender.ids) != 150 {
		t.Fatalf("deliveries = %d; error = %v", len(result.Pinged), err)
	}
}

// --- CI runs -----------------------------------------------------------------

func ciRun(conclusion string) githubhook.Event {
	ev := githubhook.Event{
		Name: "workflow_run", Action: "completed", Repo: "my-org/api", Actor: alice,
		Subject: githubhook.Subject{Kind: githubhook.KindCIRun, Number: 42, Title: "ci failed on feature/login"},
		URL:     "https://github.com/my-org/api/actions/runs/555",
		CI:      &githubhook.CIRun{Workflow: "ci", Branch: "feature/login", Conclusion: conclusion},
		Watch:   githubhook.WatchActivity{Reason: "CI failed", CI: conclusion},
	}
	if conclusion == githubhook.CIFailure {
		ev.Targets = []githubhook.Target{{User: alice, Reason: githubhook.ReasonCIFailed, Self: true}}
	} else {
		ev.Subject.Title, ev.Watch.Reason = "ci passed on feature/login", "CI passed"
	}
	return ev
}

func TestHandleCIFailurePingsWhoeverStartedTheRun(t *testing.T) {
	n, _, _, snd := setup()

	if _, err := n.Handle(context.Background(), ciRun(githubhook.CIFailure)); err != nil {
		t.Fatal(err)
	}
	if len(snd.sent) != 1 || snd.sent[0].Content != "<@100> — your CI run failed" {
		t.Fatalf("sent = %+v", snd.sent)
	}
	embed := snd.sent[0].Embeds[0]
	if embed.Title != "[my-org/api] CI run #42: ci failed on feature/login" || embed.Footer.Text != "workflow_run · failure" {
		t.Fatalf("embed = %q / %q", embed.Title, embed.Footer.Text)
	}
}

func TestHandleCIWatchersByChoice(t *testing.T) {
	tests := []struct {
		name     string
		ev       githubhook.Event
		watchers []store.Watcher
		want     string
	}{
		{
			name:     "failure watcher on a failure",
			ev:       ciRun(githubhook.CIFailure),
			watchers: []store.Watcher{{DiscordID: "300", CI: store.CIFailure, GitHubID: 3, GitHubLogin: "carol"}},
			want:     "<@100> — your CI run failed\n<@300> — CI failed",
		},
		{
			name:     "failure watcher on a success",
			ev:       ciRun(githubhook.CISuccess),
			watchers: []store.Watcher{{DiscordID: "300", CI: store.CIFailure, GitHubID: 3, GitHubLogin: "carol"}},
		},
		{
			name:     "success watcher on a success",
			ev:       ciRun(githubhook.CISuccess),
			watchers: []store.Watcher{{DiscordID: "300", CI: store.CISuccess, GitHubID: 3, GitHubLogin: "carol"}},
			want:     "<@300> — CI passed",
		},
		{
			name:     "both on a success",
			ev:       ciRun(githubhook.CISuccess),
			watchers: []store.Watcher{{DiscordID: "300", CI: store.CIBoth, GitHubID: 3, GitHubLogin: "carol"}},
			want:     "<@300> — CI passed",
		},
		{
			name: "repo watch decides over the org-wide one",
			ev:   ciRun(githubhook.CISuccess),
			watchers: []store.Watcher{
				{DiscordID: "300", CI: store.CIFailure, GitHubID: 3, GitHubLogin: "carol"},
				{DiscordID: "300", Repo: "api", CI: store.CIBoth, GitHubID: 3, GitHubLogin: "carol"},
			},
			want: "<@300> — CI passed",
		},
		{
			name: "repo watch can also narrow the org-wide one",
			ev:   ciRun(githubhook.CISuccess),
			watchers: []store.Watcher{
				{DiscordID: "300", CI: store.CIBoth, GitHubID: 3, GitHubLogin: "carol"},
				{DiscordID: "300", Repo: "api", CI: store.CIFailure, GitHubID: 3, GitHubLogin: "carol"},
			},
		},
		{
			name:     "the actor is pinged once, for their own run",
			ev:       ciRun(githubhook.CIFailure),
			watchers: []store.Watcher{{DiscordID: "100", CI: store.CIFailure, GitHubID: 1, GitHubLogin: "alice"}},
			want:     "<@100> — your CI run failed",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			n, st, _, snd := setup()
			st.watchers = tt.watchers

			if _, err := n.Handle(context.Background(), tt.ev); err != nil {
				t.Fatal(err)
			}
			got := ""
			if len(snd.sent) > 0 {
				got = snd.sent[0].Content
			}
			if got != tt.want {
				t.Fatalf("content = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestHandleCIRunsByBotsAreSkipped(t *testing.T) {
	n, st, _, snd := setup()
	st.watchers = []store.Watcher{{DiscordID: "300", CI: store.CIBoth, GitHubID: 3, GitHubLogin: "carol"}}
	ev := ciRun(githubhook.CIFailure)
	bot := githubhook.User{ID: 6, Login: "renovate[bot]", IsBot: true}
	ev.Actor, ev.Targets = bot, []githubhook.Target{{User: bot, Reason: githubhook.ReasonCIFailed, Self: true}}

	if _, err := n.Handle(context.Background(), ev); err != nil {
		t.Fatal(err)
	}
	if len(snd.sent) != 0 {
		t.Fatalf("bot runs notify nobody: %+v", snd.sent)
	}
}

func TestIssueAuthorAlsoMentioned(t *testing.T) {
	n, st, _, snd := setup()
	st.watchers = []store.Watcher{{DiscordID: "100", GitHubID: 1, GitHubLogin: "alice"}}
	ev := prComment()
	ev.Subject.Kind = githubhook.KindIssue
	ev.Watch = githubhook.WatchActivity{Reason: "posted a comment"}
	ev.Targets[0].Reason = githubhook.ReasonCommentOnIssue
	ev.Mentions = mention.Result{Users: []string{"alice"}}
	if _, err := n.Handle(context.Background(), ev); err != nil {
		t.Fatal(err)
	}
	want := "<@100> — bob commented on your issue and mentioned you"
	if len(snd.sent) != 1 || snd.sent[0].Content != want {
		t.Fatalf("expected one notification %q, got %+v", want, snd.sent)
	}
}

func TestIssueClosedNamesActorForWatcher(t *testing.T) {
	n, st, _, snd := setup()
	st.watchers = []store.Watcher{{DiscordID: "100", GitHubID: 1, GitHubLogin: "alice"}}
	ev, err := githubhook.Parse("issues", []byte(`{"action":"closed","sender":{"id":2,"login":"paung29"},"repository":{"full_name":"my-org/api"},"issue":{"number":48,"title":"Housekeeping"}}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := n.Handle(context.Background(), ev); err != nil {
		t.Fatal(err)
	}
	if len(snd.sent) != 1 || snd.sent[0].Content != "<@100> — paung29 closed the issue" {
		t.Fatalf("sent = %+v", snd.sent)
	}
}
