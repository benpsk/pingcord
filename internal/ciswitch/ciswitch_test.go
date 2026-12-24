package ciswitch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/benpsk/pingcord/internal/discord"
	"github.com/benpsk/pingcord/internal/githubapi"
	"github.com/benpsk/pingcord/internal/githubhook"
	"github.com/benpsk/pingcord/internal/notify"
	"github.com/benpsk/pingcord/internal/store"
)

const (
	runner = "ubicloud-standard-2"
	admin  = "323456789012345678"
	lead   = "423456789012345678"
)

// A job as GitHub reported it when it refused one, and one that really failed.
const (
	refusedJobJSON = `{"name":"check","conclusion":"failure","labels":["ubuntu-latest"],"runner_id":0,"steps":[],
		"created_at":"2026-12-09T18:25:39Z","completed_at":"2026-12-09T18:25:42Z"}`
	failedJobJSON = `{"name":"check","conclusion":"failure","labels":["ubuntu-latest"],"runner_id":7,"steps":[{"name":"test"}],
		"created_at":"2026-12-09T18:25:39Z","completed_at":"2026-12-09T18:25:45Z"}`
)

// world is a fake GitHub and Discord around a real store and real clients.
type world struct {
	t     *testing.T
	s     *Switcher
	store *store.Store

	mu       sync.Mutex
	now      time.Time
	vars     map[string]string // repo → CI_RUNNER, "" when unset
	broken   map[string]bool   // repos the token can't reach
	noRerun  bool
	repos    string // the organization's repositories
	jobs     string // the jobs of every run
	reruns   []string
	messages []discord.Message
	passed   int // events passed on as normal
}

func newWorld(t *testing.T, now string, vars map[string]string) *world {
	t.Helper()
	w := &world{t: t, vars: vars, broken: map[string]bool{}, jobs: refusedJobJSON,
		repos: `[{"name":"api"},{"name":"old","archived":true},{"name":"web"}]`}
	w.at(now)
	srv := httptest.NewServer(w.routes())
	t.Cleanup(srv.Close)
	st, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	w.store = st
	w.restart(srv.URL)
	return w
}

// restart replaces the switcher, as a restarted process would.
func (w *world) restart(url string) {
	w.s = New(Config{Runner: runner, AdminIDs: []string{admin}},
		githubapi.NewClient(url, "tok", "my-org", nil), w.store,
		discord.NewWebhookClient(url+"/discord", nil), w,
		WithClock(func() time.Time { w.mu.Lock(); defer w.mu.Unlock(); return w.now }),
		WithLogger(slog.New(slog.DiscardHandler)))
}

func (w *world) routes() http.Handler {
	mux := http.NewServeMux()
	handle := func(pattern string, h func(http.ResponseWriter, *http.Request)) {
		mux.HandleFunc(pattern, func(rw http.ResponseWriter, r *http.Request) {
			w.mu.Lock()
			defer w.mu.Unlock()
			if repo := r.PathValue("repo"); repo != "" && w.broken[repo] {
				http.Error(rw, `{"message":"Not Found"}`, http.StatusNotFound)
				return
			}
			h(rw, r)
		})
	}
	handle("GET /orgs/my-org/repos", func(rw http.ResponseWriter, _ *http.Request) {
		if w.broken["*"] {
			http.Error(rw, `{"message":"down"}`, http.StatusBadGateway)
			return
		}
		fmt.Fprint(rw, w.repos)
	})
	const vars = "/repos/my-org/{repo}/actions/variables"
	missing := func(rw http.ResponseWriter, r *http.Request) bool {
		if w.vars[r.PathValue("repo")] != "" {
			return false
		}
		http.Error(rw, `{"message":"Not Found"}`, http.StatusNotFound)
		return true
	}
	save := func(rw http.ResponseWriter, r *http.Request) {
		var v struct{ Name, Value string }
		if err := json.NewDecoder(r.Body).Decode(&v); err != nil || v.Name != "CI_RUNNER" || v.Value == "" {
			w.t.Errorf("bad variable %+v: %v", v, err)
		}
		w.vars[r.PathValue("repo")] = v.Value
	}
	handle("GET "+vars, func(rw http.ResponseWriter, _ *http.Request) { fmt.Fprint(rw, `{"total_count":0}`) })
	handle("GET "+vars+"/CI_RUNNER", func(rw http.ResponseWriter, r *http.Request) {
		if !missing(rw, r) {
			fmt.Fprintf(rw, `{"name":"CI_RUNNER","value":%q}`, w.vars[r.PathValue("repo")])
		}
	})
	handle("PATCH "+vars+"/CI_RUNNER", func(rw http.ResponseWriter, r *http.Request) {
		if !missing(rw, r) {
			save(rw, r)
			rw.WriteHeader(http.StatusNoContent)
		}
	})
	handle("POST "+vars, func(rw http.ResponseWriter, r *http.Request) { save(rw, r); rw.WriteHeader(http.StatusCreated) })
	handle("DELETE "+vars+"/CI_RUNNER", func(rw http.ResponseWriter, r *http.Request) {
		if !missing(rw, r) {
			delete(w.vars, r.PathValue("repo"))
			rw.WriteHeader(http.StatusNoContent)
		}
	})
	handle("GET /repos/my-org/{repo}/actions/runs/{id}/attempts/{n}/jobs", func(rw http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(rw, `{"jobs":[%s]}`, w.jobs)
	})
	handle("POST /repos/my-org/{repo}/actions/runs/{id}/rerun-failed-jobs", func(rw http.ResponseWriter, r *http.Request) {
		if w.noRerun {
			http.Error(rw, `{"message":"no"}`, http.StatusForbidden)
			return
		}
		// Where the restarted run lands is what matters.
		w.reruns = append(w.reruns, r.PathValue("repo")+"/"+r.PathValue("id")+" on "+w.vars[r.PathValue("repo")])
		rw.WriteHeader(http.StatusCreated)
		fmt.Fprint(rw, `{}`)
	})
	handle("POST /discord", func(rw http.ResponseWriter, r *http.Request) {
		var m discord.Message
		_ = json.NewDecoder(r.Body).Decode(&m)
		w.messages = append(w.messages, m)
		rw.WriteHeader(http.StatusNoContent)
	})
	return mux
}

// Handle records events the switcher passed on.
func (w *world) Handle(context.Context, githubhook.Event) (notify.Result, error) {
	w.passed++
	return notify.Result{Pinged: []string{"author"}}, nil
}

func (w *world) at(now string) {
	t, err := time.Parse("2006-01-02 15:04", now)
	if err != nil {
		w.t.Fatal(err)
	}
	w.mu.Lock()
	w.now = t
	w.mu.Unlock()
}

// fail delivers a failed run and waits until it has been dealt with.
func (w *world) fail(repo string, id int64, attempt int) {
	w.t.Helper()
	w.deliver(repo, id, attempt)
	w.s.Wait()
}

func (w *world) deliver(repo string, id int64, attempt int) {
	w.t.Helper()
	_, err := w.s.Handle(context.Background(), githubhook.Event{
		Repo: "my-org/" + repo, URL: fmt.Sprintf("https://github.com/my-org/%s/actions/runs/%d", repo, id),
		CI: &githubhook.CIRun{Workflow: "check", Conclusion: githubhook.CIFailure, RunID: id, Attempt: attempt},
	})
	if err != nil {
		w.t.Fatal(err)
	}
}

func (w *world) wantVars(api, web string) {
	w.t.Helper()
	if w.vars["api"] != api || w.vars["web"] != web {
		w.t.Fatalf("CI_RUNNER = %v, want api=%q web=%q", w.vars, api, web)
	}
}

// wantMessage takes the only new message and checks its text and who it pings.
func (w *world) wantMessage(pings string, parts ...string) {
	w.t.Helper()
	if len(w.messages) != 1 {
		w.t.Fatalf("got %d messages, want 1: %+v", len(w.messages), w.messages)
	}
	m := w.messages[0]
	w.messages = nil
	if got := strings.Join(m.AllowedMentions.Users, ","); got != pings || !strings.HasPrefix(m.Content, "<@"+strings.Split(pings, ",")[0]+">") {
		w.t.Errorf("pings %q, want %q: %s", got, pings, m.Content)
	}
	for _, p := range parts {
		if !strings.Contains(m.Content, p) {
			w.t.Errorf("message lacks %q: %s", p, m.Content)
		}
	}
}

func (w *world) wantQuiet() {
	w.t.Helper()
	if len(w.messages) != 0 {
		w.t.Fatalf("unexpected messages: %+v", w.messages)
	}
}

func unix(s string) string {
	t, _ := time.Parse("2006-01-02 15:04", s)
	return fmt.Sprintf("<t:%d:f>", t.Unix())
}

func TestRefusedRunMovesCIToUbicloudAndRestartsIt(t *testing.T) {
	w := newWorld(t, "2027-01-20 10:00", map[string]string{})

	w.fail("api", 1, 1)

	w.wantVars(runner, runner)
	w.wantMessage(admin, "now runs on Ubicloud", "restarted: 1", "back to GitHub "+unix("2027-02-01 01:00"))
	if !slices.Equal(w.reruns, []string{"api/1 on " + runner}) {
		t.Fatalf("reruns = %v", w.reruns)
	}
	if w.passed != 0 {
		t.Fatal("the author was pinged about a refused run")
	}

	// One more that was refused before the switch: restarted, no new message.
	w.fail("web", 2, 1)
	w.wantQuiet()
	// GitHub delivers the first one twice: nothing happens.
	w.fail("api", 1, 1)
	w.wantQuiet()
	if len(w.reruns) != 2 {
		t.Fatalf("reruns = %v", w.reruns)
	}
	// The restarted run is refused too: say so, never loop.
	w.fail("api", 1, 2)
	w.wantMessage(admin, "Refused again", "/actions/runs/1")
	if len(w.reruns) != 2 {
		t.Fatalf("restarted in a loop: %v", w.reruns)
	}
}

func TestRunsRefusedTogetherSwitchOnce(t *testing.T) {
	w := newWorld(t, "2027-01-20 10:00", map[string]string{})
	w.s.mu.Lock() // hold the switch until all five are waiting
	for id := range int64(5) {
		w.deliver("api", id+1, 1)
	}
	w.s.mu.Unlock()
	w.s.Wait()

	w.wantMessage(admin, "restarted: 5")
	if len(w.reruns) != 5 {
		t.Fatalf("reruns = %v", w.reruns)
	}
}

func TestNormalFailuresArePassedOn(t *testing.T) {
	job := func(old, repl string) string { return strings.Replace(refusedJobJSON, old, repl, 1) }
	tests := map[string]string{
		"a test failed":        failedJobJSON,
		"no jobs":              "",
		"already on Ubicloud":  job("ubuntu-latest", runner),
		"only Windows refused": job("ubuntu-latest", "windows-latest"),
		"waited for a machine": job("18:25:42Z", "19:25:42Z"),
		"cancelled":            job("failure", "cancelled"),
	}
	for name, jobs := range tests {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t, "2027-01-20 10:00", map[string]string{})
			w.jobs = jobs
			w.fail("api", 1, 1)
			if w.passed != 1 {
				t.Fatal("a normal failure was swallowed")
			}
			w.wantVars("", "")
			w.wantQuiet()
		})
	}
	t.Run("GitHub can't be asked, or not CI", func(t *testing.T) {
		w := newWorld(t, "2027-01-20 10:00", map[string]string{})
		w.broken["api"] = true
		w.fail("api", 1, 1)
		_, _ = w.s.Handle(context.Background(), githubhook.Event{Repo: "my-org/web"})
		if w.passed != 2 {
			t.Fatalf("passed on %d of 2", w.passed)
		}
	})
}

func TestNewMonthMovesCIBackOnce(t *testing.T) {
	w := newWorld(t, "2026-12-26 10:00", map[string]string{"api": runner, "web": runner})

	// Installed while CI is on Ubicloud: nothing moves this month.
	next := w.s.tick()
	w.wantVars(runner, runner)
	w.wantQuiet()
	if got := next.Sub(w.now); got != maxSleep {
		t.Fatalf("looks again in %s", got)
	}

	// The 1st in UTC, but GitHub still gets its hour.
	w.at("2027-01-01 00:59")
	next = w.s.tick()
	w.wantVars(runner, runner)
	if want := w.now.Add(time.Minute); !next.Equal(want) {
		t.Fatalf("next look %s, want %s", next, want)
	}

	w.at("2027-01-01 01:00")
	w.s.tick()
	w.wantVars("", "")
	w.wantMessage(admin, "back on GitHub", "new month")

	// Later ticks and restarts leave January alone, even on Ubicloud.
	w.s.Switch(Ubicloud, lead)
	w.s.Wait()
	w.wantMessage(admin, "<@"+lead+"> switched CI to Ubicloud")
	w.at("2027-01-31 23:00")
	w.s.tick()
	w.wantVars(runner, runner)

	// Down on February 1st: the first look afterwards catches up.
	w.at("2027-02-04 08:00")
	w.s.tick()
	w.wantVars("", "")
	w.wantMessage(admin, "new month")

	// Already on GitHub: a new month is nothing to report.
	w.at("2027-03-01 02:00")
	w.s.tick()
	w.wantQuiet()
}

func TestRefusedAtTheStartOfTheMonthTriesGitHubAgain(t *testing.T) {
	w := newWorld(t, "2026-12-26 10:00", map[string]string{"api": runner, "web": runner})
	w.s.tick()
	w.at("2027-01-01 01:00")
	w.s.tick()
	w.messages = nil

	w.at("2027-01-01 09:00")
	w.fail("api", 1, 1)
	w.wantVars(runner, runner)
	w.wantMessage(admin, "try GitHub again "+unix("2027-01-02 01:00"))

	w.at("2027-01-02 01:00")
	w.s.tick()
	w.wantVars("", "")
	w.wantMessage(admin, "back on GitHub", "trying again")

	w.at("2027-01-02 05:00")
	w.fail("api", 1, 2) // the same run again: a new switch may restart it
	w.wantMessage(admin, "restarted: 1", "try GitHub again "+unix("2027-01-03 01:00"))

	w.at("2027-01-03 01:00")
	w.s.tick()
	w.messages = nil
	w.at("2027-01-03 05:00")
	w.fail("api", 2, 1)
	w.wantMessage(admin, "back to GitHub "+unix("2027-02-01 01:00")) // no more tries
	w.at("2027-01-04 05:00")
	w.s.tick()
	w.wantVars(runner, runner)
}

func TestManualSwitchCancelsTheEarlyReturn(t *testing.T) {
	w := newWorld(t, "2027-01-01 09:00", map[string]string{})
	w.fail("api", 1, 1)
	w.messages = nil
	w.s.Switch(Ubicloud, admin)
	w.s.Wait()
	w.wantMessage(admin, "back to GitHub "+unix("2027-02-01 01:00"))

	w.at("2027-01-02 01:00")
	w.s.tick()
	w.wantVars(runner, runner)

	w.s.Switch(GitHub, admin)
	w.s.Wait()
	w.wantVars("", "")
	w.wantMessage(admin, "switched CI to GitHub")
}

func TestRepositoryThatFailsIsRetriedHourly(t *testing.T) {
	w := newWorld(t, "2026-12-26 10:00", map[string]string{"api": runner, "web": runner})
	w.s.tick()
	w.broken["web"] = true
	w.at("2027-01-01 01:00")

	next := w.s.tick()

	// A 404 must never pass for "no variable, so already on GitHub".
	w.wantVars("", runner)
	w.wantMessage(admin, "Couldn't change `web`", "every hour")
	if got := next.Sub(w.now); got != time.Hour {
		t.Fatalf("retries in %s", got)
	}
	if s := w.s.Status(context.Background()); !strings.Contains(s, "Couldn't read (1): `web`") || !strings.Contains(s, "every hour") {
		t.Fatalf("status = %s", s)
	}

	w.at("2027-01-01 02:00")
	w.s.tick()
	w.wantQuiet() // still broken: no ping every hour

	w.broken["web"] = false
	w.at("2027-01-01 02:30")
	w.s.tick()
	w.wantVars("", runner) // not due yet
	w.at("2027-01-01 03:00")
	w.s.tick()
	w.wantVars("", "")
	w.wantMessage(admin, "all CI now runs on GitHub")
}

func TestRefusedRunThatCannotBeRestarted(t *testing.T) {
	w := newWorld(t, "2027-01-20 10:00", map[string]string{})
	w.noRerun = true
	for id := range int64(7) {
		w.s.queue = append(w.s.queue, refusedRun{runKey{"api", id + 1}, 1, "check", "https://x/" + fmt.Sprint(id+1)})
	}
	w.s.work()
	w.wantVars(runner, runner)
	w.wantMessage(admin, "now runs on Ubicloud", "by hand", "https://x/5", "and 2 more")
}

func TestChosenPeopleArePingedInsteadOfAdmins(t *testing.T) {
	w := newWorld(t, "2027-01-20 10:00", map[string]string{})
	ctx := context.Background()
	if err := w.store.AddCINotify(ctx, lead, admin); err != nil {
		t.Fatal(err)
	}
	w.fail("api", 1, 1)
	w.wantMessage(lead, "Ubicloud")
}

func TestStatus(t *testing.T) {
	w := newWorld(t, "2027-01-20 10:00", map[string]string{"web": runner})
	w.s.tick()
	got := w.s.Status(context.Background())
	for _, want := range []string{"GitHub (1): `api`", "Ubicloud (1): `web`", "to GitHub " + unix("2027-02-01 01:00")} {
		if !strings.Contains(got, want) {
			t.Errorf("status lacks %q: %s", want, got)
		}
	}
	w.vars["web"] = "self-hosted"
	if got := w.s.Status(context.Background()); !strings.Contains(got, "Other (1): `web`") {
		t.Errorf("status = %s", got)
	}
}

// brokenStore can't be read or written.
type brokenStore struct{ Store }

func (brokenStore) CISwitch(context.Context) (store.CISwitch, error) {
	return store.CISwitch{}, errors.New("disk full")
}

func TestDatabaseFailureChangesNothing(t *testing.T) {
	w := newWorld(t, "2027-01-20 10:00", map[string]string{})
	w.s.store = brokenStore{w.store}

	w.fail("api", 1, 1)
	w.wantMessage(admin, "not switched", "/actions/runs/1")
	w.s.Switch(Ubicloud, admin)
	w.s.Wait()
	w.wantMessage(admin, "not switched")
	if next := w.s.tick(); next.Sub(w.now) != time.Hour {
		t.Fatalf("next look %s", next)
	}
	w.wantVars("", "")
}

func TestRunMakesTheMissedSwitchAndStops(t *testing.T) {
	w := newWorld(t, "2027-01-20 10:00", map[string]string{"api": runner, "web": runner})
	if err := w.store.SaveCISwitch(context.Background(), store.CISwitch{Mode: Ubicloud, ResetMonth: "2026-12"}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { w.s.Run(ctx); close(done) }()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		w.mu.Lock()
		n := len(w.messages)
		w.mu.Unlock()
		if n > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the missed switch was not made")
		}
	}
	w.s.reschedule()
	cancel()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not stop")
	}
	w.wantVars("", "")
}

func TestRepositoriesThatCannotBeListed(t *testing.T) {
	w := newWorld(t, "2026-12-26 10:00", map[string]string{"api": runner, "web": runner})
	w.s.tick()
	w.broken["*"] = true
	w.at("2027-01-01 01:00")
	w.s.tick()
	w.wantVars(runner, runner)
	w.wantMessage(admin, "Couldn't read the repositories", "every hour")
	if s := w.s.Status(context.Background()); !strings.Contains(s, "Couldn't read the repositories") {
		t.Fatalf("status = %s", s)
	}

	// A token that sees nothing must not count as done either.
	w.broken["*"] = false
	repos := w.repos
	w.repos = `[]`
	w.at("2027-01-01 02:00")
	w.s.tick()
	w.wantQuiet()

	w.repos = repos
	w.at("2027-01-01 03:00")
	w.s.tick()
	w.wantVars("", "")
	w.wantMessage(admin, "all CI now runs on GitHub")
}

func TestNamesCutsALongList(t *testing.T) {
	if got := names(strings.Split("a b c d e f g h i j k l", " ")); !strings.HasSuffix(got, "`j` and 2 more") {
		t.Fatalf("names = %s", got)
	}
}
