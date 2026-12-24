// Package ciswitch moves CI between GitHub's own runners and Ubicloud by
// setting or deleting the CI_RUNNER variable in each of the organization's
// repositories. Workflows read it with: runs-on: ${{ vars.CI_RUNNER || 'ubuntu-latest' }}
//
// CI moves to Ubicloud when GitHub refuses a run because the free minutes are
// used up, and back to GitHub when a new month starts. Admins can also switch
// by hand.
package ciswitch

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/benpsk/pingcord/internal/discord"
	"github.com/benpsk/pingcord/internal/githubapi"
	"github.com/benpsk/pingcord/internal/githubhook"
	"github.com/benpsk/pingcord/internal/notify"
	"github.com/benpsk/pingcord/internal/store"
)

// Modes say where CI runs.
const (
	GitHub   = "github"
	Ubicloud = "ubicloud"
)

const (
	variableName = "CI_RUNNER"
	opTimeout    = time.Minute
	// announceTimeout covers a wait for Discord's rate limit.
	announceTimeout = 15 * time.Second
	retryEvery      = time.Hour // while some repositories couldn't be changed
	maxReads        = 8         // repositories read at the same time
	maxNames        = 10        // repositories named in one message
)

// API is the part of the GitHub client the switch needs.
type API interface {
	OrgRepos(ctx context.Context) ([]string, error)
	RunJobs(ctx context.Context, repo string, runID int64, attempt int) ([]githubapi.Job, error)
	RerunFailedJobs(ctx context.Context, repo string, runID int64) error
	Variable(ctx context.Context, repo, name string) (string, error)
	SetVariable(ctx context.Context, repo, name, value string) error
	DeleteVariable(ctx context.Context, repo, name string) error
}

// Store keeps the switch's state and who to ping about it.
type Store interface {
	CISwitch(ctx context.Context) (store.CISwitch, error)
	SaveCISwitch(ctx context.Context, st store.CISwitch) error
	ListCINotify(ctx context.Context) ([]string, error)
}

// Sender posts to the Discord channel.
type Sender interface {
	Send(ctx context.Context, msg discord.Message) error
}

// EventHandler handles the GitHub events that aren't refused runs.
type EventHandler interface {
	Handle(ctx context.Context, ev githubhook.Event) (notify.Result, error)
}

// Config holds the switch's settings.
type Config struct {
	Runner   string   // Ubicloud's runs-on label
	AdminIDs []string // Discord users pinged while nobody else is chosen
}

// Switcher changes where CI runs.
type Switcher struct {
	cfg    Config
	api    API
	store  Store
	sender Sender
	next   EventHandler
	log    *slog.Logger
	now    func() time.Time

	mu        sync.Mutex     // held during a change, so changes never overlap
	restarted map[runKey]int // attempt last handled for each run since CI moved to Ubicloud
	nextRetry time.Time      // when to finish a pending change

	queueMu sync.Mutex
	queue   []refusedRun
	working bool

	wake       chan struct{} // tells Run that the schedule changed
	background sync.WaitGroup
}

// Option configures a Switcher.
type Option func(*Switcher)

// WithLogger sets the logger.
func WithLogger(l *slog.Logger) Option { return func(s *Switcher) { s.log = l } }

// WithClock overrides the time source (for tests).
func WithClock(now func() time.Time) Option { return func(s *Switcher) { s.now = now } }

// New returns a Switcher. Events that aren't refused runs go to next.
func New(cfg Config, api API, st Store, sender Sender, next EventHandler, opts ...Option) *Switcher {
	s := &Switcher{
		cfg: cfg, api: api, store: st, sender: sender, next: next,
		log: slog.Default(), now: time.Now,
		restarted: map[runKey]int{}, wake: make(chan struct{}, 1),
	}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// Wait blocks until changes in progress have finished.
func (s *Switcher) Wait() { s.background.Wait() }

// Switch moves every repository to mode in the background and posts the
// result to the channel. by is the Discord user who asked. It cancels a
// planned early return to GitHub; the monthly one always happens.
func (s *Switcher) Switch(mode, by string) {
	s.background.Go(func() {
		ctx, cancel := context.WithTimeout(context.Background(), opTimeout)
		defer cancel()
		s.mu.Lock()
		defer s.mu.Unlock()
		defer s.reschedule()

		st, err := s.load(ctx)
		if err != nil {
			s.log.Error("ci switch: read state", "error", err)
			s.announce(ctx, "⚠️ CI was not switched: pingcord couldn't read its database.")
			return
		}
		st.RetryAt = time.Time{}
		res, err := s.change(ctx, &st, mode)
		if err != nil {
			s.log.Error("ci switch: save state", "error", err)
			s.announce(ctx, "⚠️ CI was not switched: pingcord couldn't write its database.")
			return
		}
		s.announce(ctx, "🔀 <@"+by+"> switched CI to "+label(mode)+"."+res.problem()+s.outlook(st))
	})
}

// load returns the saved state. The first time, this month counts as already
// reset, so installing pingcord mid-month doesn't move CI.
func (s *Switcher) load(ctx context.Context) (store.CISwitch, error) {
	st, err := s.store.CISwitch(ctx)
	if !errors.Is(err, store.ErrNotFound) {
		return st, err
	}
	st = store.CISwitch{ResetMonth: monthOf(s.now())}
	return st, s.store.SaveCISwitch(ctx, st)
}

// result is what a change did.
type result struct {
	changed int
	failed  []string // repositories that couldn't be changed
	unknown bool     // the repositories couldn't be listed, so nothing changed
}

func (r result) complete() bool { return !r.unknown && len(r.failed) == 0 }

func (r result) ok(repo string) bool { return !r.unknown && !slices.Contains(r.failed, repo) }

func (r result) problem() string {
	const retry = " I'll retry every hour until it works; the reason is in the pingcord logs."
	switch {
	case r.complete():
		return ""
	case r.unknown:
		return "\n⚠️ Couldn't read the repositories from GitHub, so nothing changed yet." + retry
	}
	return "\n⚠️ Couldn't change " + names(r.failed) + "." + retry
}

// change moves every repository to mode. The state is saved as pending first,
// so a restart halfway finishes the job.
func (s *Switcher) change(ctx context.Context, st *store.CISwitch, mode string) (result, error) {
	if mode != st.Mode {
		clear(s.restarted)
	}
	st.Mode, st.Pending = mode, true
	if err := s.store.SaveCISwitch(ctx, *st); err != nil {
		return result{}, err
	}
	res := s.apply(ctx, mode)
	s.settle(ctx, st, res)
	return res, nil
}

// settle records whether the change reached every repository.
func (s *Switcher) settle(ctx context.Context, st *store.CISwitch, res result) {
	if !res.complete() {
		s.nextRetry = s.now().Add(retryEvery)
		return
	}
	st.Pending = false
	if err := s.store.SaveCISwitch(ctx, *st); err != nil {
		// Still pending in the database: the next retry finds nothing to do.
		s.nextRetry = s.now().Add(retryEvery)
		s.log.ErrorContext(ctx, "ci switch: save state", "error", err)
	}
}

// apply sets or deletes the variable where it differs, one repository at a
// time as GitHub asks for writes.
func (s *Switcher) apply(ctx context.Context, mode string) result {
	want := ""
	if mode == Ubicloud {
		want = s.cfg.Runner
	}
	repos, err := s.read(ctx)
	if err != nil {
		s.log.ErrorContext(ctx, "ci switch: list repositories", "error", err)
		return result{unknown: true}
	}
	var res result
	for _, r := range repos {
		err := r.err
		if err == nil && r.runner == want {
			continue
		}
		if err == nil && want == "" {
			err = s.api.DeleteVariable(ctx, r.name, variableName)
		} else if err == nil {
			err = s.api.SetVariable(ctx, r.name, variableName, want)
		}
		if err != nil {
			s.log.ErrorContext(ctx, "ci switch: change repository", "repo", r.name, "mode", mode, "error", err)
			res.failed = append(res.failed, r.name)
			continue
		}
		res.changed++
	}
	s.log.InfoContext(ctx, "ci switch applied", "mode", mode, "repos", len(repos), "changed", res.changed, "failed", len(res.failed))
	return res
}

type repoRunner struct {
	name   string
	runner string // CI_RUNNER, or "" when it isn't set
	err    error
}

// read returns the variable of every repository that isn't archived.
func (s *Switcher) read(ctx context.Context) ([]repoRunner, error) {
	list, err := s.api.OrgRepos(ctx)
	if err != nil {
		return nil, err
	}
	if len(list) == 0 {
		return nil, errors.New("the token sees no repositories")
	}
	out := make([]repoRunner, len(list))
	slots := make(chan struct{}, maxReads)
	var wg sync.WaitGroup
	for i, name := range list {
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			value, err := s.api.Variable(ctx, name, variableName)
			out[i] = repoRunner{name, value, err}
		})
	}
	wg.Wait()
	return out, nil
}

// reschedule makes Run look at the state again.
func (s *Switcher) reschedule() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}
