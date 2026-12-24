package store

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"
)

func TestSetAndListWatches(t *testing.T) {
	ctx := context.Background()
	s, _ := newTestStore(t)

	mustWatch(t, s, Watch{DiscordID: "100", Repo: "", CreatedBy: "9"})
	mustWatch(t, s, Watch{DiscordID: "100", Repo: "api", CI: "failure", CreatedBy: "9"})
	mustWatch(t, s, Watch{DiscordID: "200", Repo: "web", CI: "success", CreatedBy: "9"})
	// Same user + repo again updates the CI choice and creator instead of
	// adding a row.
	mustWatch(t, s, Watch{DiscordID: "100", Repo: "API", CI: "both", CreatedBy: "8"})

	got, err := s.ListWatches(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := []Watch{
		{DiscordID: "100", Repo: "", CI: "failure", CreatedBy: "9", CreatedAt: t0},
		{DiscordID: "100", Repo: "api", CI: "both", CreatedBy: "8", CreatedAt: t0},
		{DiscordID: "200", Repo: "web", CI: "success", CreatedBy: "9", CreatedAt: t0},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("watches =\n%+v\nwant\n%+v", got, want)
	}
}

func TestSetWatchValidates(t *testing.T) {
	s, _ := newTestStore(t)
	for _, w := range []Watch{
		{Repo: "", CreatedBy: "9"},
		{DiscordID: "1"},
		{DiscordID: "1", CI: "always", CreatedBy: "9"},
	} {
		if err := s.SetWatch(context.Background(), w); err == nil {
			t.Errorf("SetWatch(%+v) expected error", w)
		}
	}
}

func TestRemoveWatch(t *testing.T) {
	ctx := context.Background()
	s, _ := newTestStore(t)
	mustWatch(t, s, Watch{DiscordID: "100", Repo: "api", CreatedBy: "9"})

	got, err := s.RemoveWatch(ctx, "100", "API")
	if err != nil || got.Repo != "api" {
		t.Fatalf("RemoveWatch = %+v, %v", got, err)
	}
	if _, err := s.RemoveWatch(ctx, "100", "api"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second remove err = %v", err)
	}
}

func TestWatchersForJoinsLinksAndMatchesRepo(t *testing.T) {
	ctx := context.Background()
	s, _ := newTestStore(t)
	mustUpsert(t, s, Link{GitHubID: 1, GitHubLogin: "alice", DiscordID: "100", CreatedBy: "9"})
	mustUpsert(t, s, Link{GitHubID: 2, GitHubLogin: "bob", DiscordID: "200", CreatedBy: "9"})
	mustWatch(t, s, Watch{DiscordID: "100", Repo: "", CreatedBy: "9"})
	mustWatch(t, s, Watch{DiscordID: "100", Repo: "api", CreatedBy: "9"})
	mustWatch(t, s, Watch{DiscordID: "200", Repo: "web", CreatedBy: "9"})
	mustWatch(t, s, Watch{DiscordID: "300", Repo: "", CreatedBy: "9"}) // not linked

	got, err := s.WatchersFor(ctx, "API")
	if err != nil {
		t.Fatal(err)
	}
	want := []Watcher{
		{DiscordID: "100", Repo: "", CI: "failure", GitHubID: 1, GitHubLogin: "alice"},
		{DiscordID: "100", Repo: "api", CI: "failure", GitHubID: 1, GitHubLogin: "alice"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("WatchersFor(api) =\n%+v\nwant\n%+v", got, want)
	}
}

func TestUnlinkRemovesWatches(t *testing.T) {
	ctx := context.Background()
	s, _ := newTestStore(t)
	mustUpsert(t, s, Link{GitHubID: 1, GitHubLogin: "alice", DiscordID: "100", CreatedBy: "9"})
	mustWatch(t, s, Watch{DiscordID: "100", CreatedBy: "9"})

	if _, err := s.DeleteLinkByDiscordID(ctx, "100"); err != nil {
		t.Fatal(err)
	}

	if got, _ := s.ListWatches(ctx); len(got) != 0 {
		t.Fatalf("watches survived unlink: %+v", got)
	}
}

func TestRelinkKeepsWatchesButMovingAccountAwayDropsThem(t *testing.T) {
	ctx := context.Background()
	s, _ := newTestStore(t)
	mustUpsert(t, s, Link{GitHubID: 1, GitHubLogin: "alice", DiscordID: "100", CreatedBy: "9"})
	mustWatch(t, s, Watch{DiscordID: "100", CreatedBy: "9"})

	// Discord 100 relinked to another GitHub account: the watch stays.
	mustUpsert(t, s, Link{GitHubID: 5, GitHubLogin: "alice2", DiscordID: "100", CreatedBy: "9"})
	if got, _ := s.ListWatches(ctx); len(got) != 1 {
		t.Fatalf("watch should follow the Discord user: %+v", got)
	}

	// GitHub 5 moved to Discord 200: Discord 100 has no link left, so its
	// watches go too.
	mustUpsert(t, s, Link{GitHubID: 5, GitHubLogin: "alice2", DiscordID: "200", CreatedBy: "9"})
	if got, _ := s.ListWatches(ctx); len(got) != 0 {
		t.Fatalf("orphaned watch kept: %+v", got)
	}
}

func TestSeenRepos(t *testing.T) {
	ctx := context.Background()
	s, now := newTestStore(t)

	for _, r := range []string{"web", "api", "API", "mobile"} {
		if err := s.RecordRepo(ctx, r); err != nil {
			t.Fatal(err)
		}
		*now = now.Add(time.Minute)
	}
	if err := s.RecordRepo(ctx, ""); err != nil {
		t.Fatal("empty repo should be ignored, not an error")
	}

	got, err := s.ListRepos(ctx)
	if err != nil || !reflect.DeepEqual(got, []string{"api", "mobile", "web"}) {
		t.Fatalf("ListRepos = %v, %v", got, err)
	}
}

func TestWatchMethodsOnClosedStore(t *testing.T) {
	ctx := context.Background()
	s, _ := newTestStore(t)
	_ = s.Close()

	errs := []error{
		s.SetWatch(ctx, Watch{DiscordID: "1", CreatedBy: "9"}),
		func() error { _, err := s.RemoveWatch(ctx, "1", ""); return err }(),
		func() error { _, err := s.ListWatches(ctx); return err }(),
		func() error { _, err := s.WatchersFor(ctx, "api"); return err }(),
		s.RecordRepo(ctx, "api"),
		func() error { _, err := s.ListRepos(ctx); return err }(),
	}
	for i, err := range errs {
		if err == nil || errors.Is(err, ErrNotFound) {
			t.Errorf("call %d: err = %v", i, err)
		}
	}
}

func mustWatch(t *testing.T, s *Store, w Watch) {
	t.Helper()
	if err := s.SetWatch(context.Background(), w); err != nil {
		t.Fatalf("SetWatch(%+v): %v", w, err)
	}
}

func TestMigrationTurnsLevelWatchesIntoAllActivity(t *testing.T) {
	ctx := context.Background()
	s, _ := newTestStore(t)
	// Simulate a database before migration 004: watches with levels.
	if _, err := s.db.ExecContext(ctx, `
		DROP TABLE ci_switch;
		DROP TABLE ci_notify;
		DROP TABLE watch_exclusions;
		DROP TABLE watchers;
		CREATE TABLE watchers (
			discord_id TEXT NOT NULL,
			repo       TEXT NOT NULL DEFAULT '' COLLATE NOCASE,
			level      TEXT NOT NULL CHECK (level IN ('new-prs', 'prs', 'all')),
			created_by TEXT NOT NULL,
			created_at TEXT NOT NULL,
			PRIMARY KEY (discord_id, repo)
		);
		INSERT INTO watchers VALUES
			('100', '', 'new-prs', '9', '2026-01-02T03:04:05Z'),
			('100', 'api', 'all', '9', '2026-01-02T03:04:05Z'),
			('200', 'web', 'prs', '8', '2026-01-02T03:04:05Z');
		DELETE FROM schema_version WHERE version >= 4`); err != nil {
		t.Fatal(err)
	}
	if err := s.migrate(ctx); err != nil {
		t.Fatal(err)
	}

	got, err := s.ListWatches(ctx)
	if err != nil {
		t.Fatal(err)
	}
	when := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	want := []Watch{
		{DiscordID: "100", Repo: "", CI: "failure", CreatedBy: "9", CreatedAt: when},
		{DiscordID: "100", Repo: "api", CI: "failure", CreatedBy: "9", CreatedAt: when},
		{DiscordID: "200", Repo: "web", CI: "failure", CreatedBy: "8", CreatedAt: when},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("watches after migration =\n%+v\nwant\n%+v", got, want)
	}
}

func TestCIChoices(t *testing.T) {
	for _, ci := range []string{CIFailure, CISuccess, CIBoth} {
		if !ValidCI(ci) {
			t.Errorf("%q should be valid", ci)
		}
	}
	if ValidCI("") || ValidCI("failed") {
		t.Error("only failure, success and both are valid")
	}
	covers := map[[2]string]bool{
		{CIFailure, "failure"}: true, {CIFailure, "success"}: false,
		{CISuccess, "success"}: true, {CISuccess, "failure"}: false,
		{CIBoth, "failure"}: true, {CIBoth, "success"}: true,
	}
	for in, want := range covers {
		if got := CICovers(in[0], in[1]); got != want {
			t.Errorf("CICovers(%q, %q) = %v", in[0], in[1], got)
		}
	}
}

func TestSetWatchesRollback(t *testing.T) {
	s, _ := newTestStore(t)
	ctx := context.Background()
	if err := s.SetWatches(ctx, []Watch{{DiscordID: "1", Repo: "api", CreatedBy: "9"}, {}}); err == nil {
		t.Fatal("accepted invalid watch")
	}
	if got, err := s.ListWatches(ctx); err != nil || len(got) != 0 {
		t.Fatal(got, err)
	}
}

func TestRemoveWatchesAtomic(t *testing.T) {
	ctx := context.Background()
	s, _ := newTestStore(t)
	for _, repo := range []string{"api", "web", "other"} {
		mustWatch(t, s, Watch{DiscordID: "100", Repo: repo, CreatedBy: "9"})
	}
	if _, err := s.RemoveWatches(ctx, "100", []string{"api", "missing"}); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	removed, err := s.RemoveWatches(ctx, "100", []string{"API", "web"})
	if err != nil || len(removed) != 2 {
		t.Fatal(removed, err)
	}
	left, err := s.ListWatches(ctx)
	if err != nil || len(left) != 1 || left[0].Repo != "other" {
		t.Fatal(left, err)
	}
}
