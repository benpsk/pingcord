package ciswitch

import (
	"context"
	"time"

	"github.com/benpsk/pingcord/internal/store"
)

// GitHub's free minutes start again with the month in UTC. resetDelay leaves
// GitHub an hour before CI moves back.
const (
	resetDelay = time.Hour
	// maxSleep keeps a suspended server or a corrected clock from delaying a
	// switch by more than a day. Waking up only reads the database.
	maxSleep = 24 * time.Hour
)

// shifted is a clock on which months and days start when pingcord acts.
func shifted(t time.Time) time.Time { return t.UTC().Add(-resetDelay) }

func monthOf(t time.Time) string { return shifted(t).Format("2006-01") }

// nextMonth is when CI next moves back to GitHub.
func nextMonth(t time.Time) time.Time {
	y, m, _ := shifted(t).Date()
	return time.Date(y, m+1, 1, 0, 0, 0, 0, time.UTC).Add(resetDelay)
}

// earlyReturn is when to try GitHub again after a refusal: the next day on the
// 1st and 2nd, in case GitHub gave out the new minutes late. Later in the
// month it is zero.
func earlyReturn(t time.Time) time.Time {
	y, m, d := shifted(t).Date()
	if d > 2 {
		return time.Time{}
	}
	return time.Date(y, m, d+1, 0, 0, 0, 0, time.UTC).Add(resetDelay)
}

// Run makes the scheduled switches until ctx ends. It starts with any switch
// missed while pingcord was down.
func (s *Switcher) Run(ctx context.Context) {
	for ctx.Err() == nil {
		t := time.NewTimer(max(s.tick().Sub(s.now()), time.Second))
		select {
		case <-ctx.Done():
		case <-s.wake:
		case <-t.C:
		}
		t.Stop()
	}
}

// tick makes the switch that is due, if any, and returns when to look again.
func (s *Switcher) tick() time.Time {
	ctx, cancel := context.WithTimeout(context.Background(), opTimeout)
	defer cancel()
	s.mu.Lock()
	defer s.mu.Unlock()

	now := s.now()
	st, err := s.load(ctx)
	if err != nil {
		s.log.Error("ci switch: read state", "error", err)
		return now.Add(retryEvery)
	}
	switch {
	case monthOf(now) > st.ResetMonth:
		st.ResetMonth = monthOf(now)
		err = s.backToGitHub(ctx, &st, "a new month started")
	case !st.RetryAt.IsZero() && !now.Before(st.RetryAt):
		err = s.backToGitHub(ctx, &st, "trying again after GitHub refused runs at the start of the month")
	case st.Pending && !now.Before(s.nextRetry):
		res := s.apply(ctx, st.Mode)
		s.settle(ctx, &st, res)
		if res.complete() {
			s.announce(ctx, "✅ The repositories that couldn't be changed are done: all CI now runs on "+label(st.Mode)+".")
		}
	}
	if err != nil {
		s.log.Error("ci switch: save state", "error", err)
		return now.Add(retryEvery)
	}
	return s.nextLook(st, now)
}

func (s *Switcher) backToGitHub(ctx context.Context, st *store.CISwitch, why string) error {
	before := st.Mode
	st.RetryAt = time.Time{}
	res, err := s.change(ctx, st, GitHub)
	if err != nil {
		return err
	}
	if before == Ubicloud || res.changed > 0 || !res.complete() {
		s.announce(ctx, "🔀 CI is back on GitHub: "+why+"."+res.problem())
	}
	return nil
}

func (s *Switcher) nextLook(st store.CISwitch, now time.Time) time.Time {
	next := now.Add(maxSleep)
	due := []time.Time{nextMonth(now), st.RetryAt}
	if st.Pending {
		due = append(due, s.nextRetry)
	}
	for _, t := range due {
		if !t.IsZero() && t.Before(next) {
			next = t
		}
	}
	return next
}
