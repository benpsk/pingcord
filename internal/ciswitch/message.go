package ciswitch

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/benpsk/pingcord/internal/discord"
	"github.com/benpsk/pingcord/internal/store"
)

func label(mode string) string {
	if mode == Ubicloud {
		return "Ubicloud"
	}
	return "GitHub"
}

// discordTime renders in each reader's own timezone.
func discordTime(t time.Time) string { return fmt.Sprintf("<t:%d:f>", t.Unix()) }

// outlook says when CI next moves by itself.
func (s *Switcher) outlook(st store.CISwitch) string {
	if st.Mode != Ubicloud {
		return ""
	}
	if !st.RetryAt.IsZero() {
		return "\nI'll try GitHub again " + discordTime(st.RetryAt) + "."
	}
	return "\nIt goes back to GitHub " + discordTime(nextMonth(s.now())) + "."
}

// announce posts text, pinging the chosen people, or the admins if there are
// none. A failure is only logged: the switch itself is done. It has its own
// deadline, so a switch that ran out of time is still reported.
func (s *Switcher) announce(ctx context.Context, text string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), announceTimeout)
	defer cancel()
	ids, err := s.store.ListCINotify(ctx)
	if err != nil {
		s.log.ErrorContext(ctx, "ci switch: read who to notify", "error", err)
	}
	if len(ids) == 0 {
		ids = s.cfg.AdminIDs
	}
	msg := discord.Message{
		Content:         "<@" + strings.Join(ids, "> <@") + "> — " + text,
		AllowedMentions: discord.AllowedMentions{Parse: []string{}, Users: ids},
	}
	if err := s.sender.Send(ctx, msg); err != nil {
		s.log.ErrorContext(ctx, "ci switch: send message", "text", text, "error", err)
	}
}

// names lists repositories, cutting a long list short.
func names(repos []string) string {
	more := ""
	if n := len(repos) - maxNames; n > 0 {
		repos, more = repos[:maxNames], fmt.Sprintf(" and %d more", n)
	}
	return "`" + strings.Join(repos, "`, `") + "`" + more
}

// Status describes where each repository's CI runs now, read from GitHub, and
// the next automatic switch.
func (s *Switcher) Status(ctx context.Context) string {
	repos, err := s.read(ctx)
	if err != nil {
		s.log.WarnContext(ctx, "ci switch: list repositories", "error", err)
		return "Couldn't read the repositories from GitHub; the reason is in the pingcord logs."
	}
	groups := map[string][]string{}
	for _, r := range repos {
		where := "Other"
		switch {
		case r.err != nil:
			s.log.WarnContext(ctx, "ci switch: read repository", "repo", r.name, "error", r.err)
			where = "⚠️ Couldn't read"
		case r.runner == "":
			where = "GitHub"
		case r.runner == s.cfg.Runner:
			where = "Ubicloud"
		}
		groups[where] = append(groups[where], r.name)
	}
	text := "**Where CI runs**"
	for _, where := range []string{"GitHub", "Ubicloud", "Other", "⚠️ Couldn't read"} {
		if list := groups[where]; len(list) > 0 {
			text += fmt.Sprintf("\n%s (%d): %s", where, len(list), names(list))
		}
	}
	st, err := s.store.CISwitch(ctx)
	if err != nil {
		s.log.WarnContext(ctx, "ci switch: read state", "error", err)
		return text
	}
	next := nextMonth(s.now())
	if !st.RetryAt.IsZero() {
		next = st.RetryAt
	}
	text += "\nNext automatic switch: to GitHub " + discordTime(next) + "."
	if st.Pending {
		text += "\n⚠️ The last switch hasn't reached every repository; I retry every hour."
	}
	return text
}
