package ciswitch

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/benpsk/pingcord/internal/githubapi"
	"github.com/benpsk/pingcord/internal/githubhook"
	"github.com/benpsk/pingcord/internal/notify"
)

const (
	// checkTimeout leaves time for the normal notification within GitHub's
	// 10s delivery deadline.
	checkTimeout = 4 * time.Second
	// maxRefusal is how fast GitHub ends a job it refuses to start (it takes
	// seconds). Jobs that waited longer failed for another reason.
	maxRefusal = time.Minute
)

type runKey struct {
	repo string
	id   int64
}

type refusedRun struct {
	runKey
	attempt  int
	workflow string
	url      string
}

func (r refusedRun) String() string {
	return fmt.Sprintf("[%s in `%s`](<%s>)", strings.NewReplacer("[", "(", "]", ")", "@", "@\u200b").Replace(r.workflow), r.repo, r.url)
}

// Handle implements the server's event handler. A run GitHub refused to start
// moves CI to Ubicloud and pings nobody as a CI failure; every other event is
// passed on.
func (s *Switcher) Handle(ctx context.Context, ev githubhook.Event) (notify.Result, error) {
	run, ok := s.refused(ctx, ev)
	if !ok {
		return s.next.Handle(ctx, ev)
	}
	s.log.InfoContext(ctx, "github refused a run", "repo", run.repo, "run", run.id, "attempt", run.attempt)

	s.queueMu.Lock()
	defer s.queueMu.Unlock()
	s.queue = append(s.queue, run)
	if !s.working {
		s.working = true
		s.background.Go(s.work)
	}
	return notify.Result{}, nil
}

// refused reports whether ev is a run that GitHub didn't start for lack of
// minutes. If GitHub can't be asked it is treated as a normal failure.
func (s *Switcher) refused(ctx context.Context, ev githubhook.Event) (refusedRun, bool) {
	if ev.CI == nil || ev.CI.Conclusion != githubhook.CIFailure || ev.CI.RunID == 0 {
		return refusedRun{}, false
	}
	_, repo, _ := strings.Cut(ev.Repo, "/")
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	run := refusedRun{runKey{repo, ev.CI.RunID}, max(ev.CI.Attempt, 1), ev.CI.Workflow, ev.URL}
	jobs, err := s.api.RunJobs(ctx, repo, run.id, run.attempt)
	if err != nil {
		s.log.WarnContext(ctx, "ci switch: read failed run", "repo", repo, "run", run.id, "error", err)
		return refusedRun{}, false
	}
	return run, slices.ContainsFunc(jobs, refusedJob)
}

// refusedJob recognizes a job GitHub refused: it failed within seconds without
// a machine or a single step. GitHub explains why only in an annotation, which
// fine-grained tokens can't read. Only GitHub's Linux machines count, because
// Ubicloud can't replace the Windows and macOS ones.
func refusedJob(j githubapi.Job) bool {
	linux := false
	for _, l := range j.Labels {
		linux = linux || strings.HasPrefix(strings.ToLower(l), "ubuntu-")
	}
	return linux && j.Conclusion == "failure" && j.RunnerID == 0 && len(j.Steps) == 0 &&
		j.CompletedAt.Sub(j.CreatedAt) <= maxRefusal
}

// work handles refused runs until none are left. Runs that arrive while CI is
// being switched are restarted together.
func (s *Switcher) work() {
	for {
		s.handleRefused()
		s.queueMu.Lock()
		if len(s.queue) == 0 {
			s.working = false
			s.queueMu.Unlock()
			return
		}
		s.queueMu.Unlock()
	}
}

func (s *Switcher) takeQueue() []refusedRun {
	s.queueMu.Lock()
	defer s.queueMu.Unlock()
	q := s.queue
	s.queue = nil
	return q
}

func (s *Switcher) handleRefused() {
	ctx, cancel := context.WithTimeout(context.Background(), opTimeout)
	defer cancel()
	s.mu.Lock()
	defer s.mu.Unlock()
	defer s.reschedule()

	st, err := s.load(ctx)
	switched := st.Mode != Ubicloud
	var res result
	if err == nil {
		if switched {
			st.RetryAt = earlyReturn(s.now())
		}
		res, err = s.change(ctx, &st, Ubicloud)
	}
	runs := s.takeQueue()
	if err != nil {
		s.log.Error("ci switch: state", "error", err)
		s.announce(ctx, "⚠️ GitHub refused a CI run, but pingcord couldn't use its database, so CI was not switched. Run again by hand:"+list(runs))
		return
	}

	var again, manual []refusedRun
	restarted := 0
	for _, r := range runs {
		last, seen := s.restarted[r.runKey]
		if seen && r.attempt <= last {
			continue // the same delivery twice
		}
		s.restarted[r.runKey] = r.attempt
		if seen {
			again = append(again, r)
			continue
		}
		if !res.ok(r.repo) {
			manual = append(manual, r)
			continue
		}
		if err := s.api.RerunFailedJobs(ctx, r.repo, r.id); err != nil {
			s.log.Error("ci switch: re-run", "repo", r.repo, "run", r.id, "error", err)
			manual = append(manual, r)
			continue
		}
		restarted++
	}

	var b strings.Builder
	if switched {
		b.WriteString("🔀 GitHub refused a CI run: the free minutes are used up (or there is a billing problem). CI now runs on Ubicloud.")
		if restarted > 0 {
			fmt.Fprintf(&b, " Refused runs restarted: %d.", restarted)
		}
		b.WriteString(res.problem() + s.outlook(st))
	}
	if len(manual) > 0 {
		b.WriteString("\n⚠️ Couldn't restart these, please re-run them by hand:" + list(manual))
	}
	if len(again) > 0 {
		b.WriteString("\n⚠️ Refused again after a restart. Does the workflow use `" + variableName + "`?" + list(again))
	}
	if b.Len() > 0 {
		s.announce(ctx, strings.TrimSpace(b.String()))
	}
}

func list(runs []refusedRun) string {
	const most = 5
	var b strings.Builder
	for i, r := range runs {
		if i == most {
			fmt.Fprintf(&b, "\n• and %d more", len(runs)-most)
			break
		}
		b.WriteString("\n• " + r.String())
	}
	return b.String()
}
