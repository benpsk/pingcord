package githubhook

import "fmt"

// ciConclusions maps GitHub's workflow run conclusions to the ones pingcord
// reports. Anything else (cancelled, skipped, neutral, stale,
// action_required) is not reported.
var ciConclusions = map[string]string{
	"success":         CISuccess,
	"failure":         CIFailure,
	"timed_out":       CIFailure,
	"startup_failure": CIFailure,
}

// parseWorkflowRun turns a workflow_run delivery into an Event. Only finished
// runs that succeeded or failed are reported. A failure pings the people who
// started the run (who pushed or opened the PR, and who re-ran it), even
// though they triggered it; watchers are pinged per their CI choice.
func parseWorkflowRun(name string, p *ghPayload) Event {
	ev := Event{Name: name, Action: p.Action, Actor: p.Sender.toUser(), Org: p.org()}
	if p.Repository != nil {
		ev.Repo = p.Repository.FullName
	}
	run := p.WorkflowRun
	if p.Action != "completed" || run == nil {
		return ev
	}
	conclusion, ok := ciConclusions[run.Conclusion]
	if !ok {
		return ev
	}

	outcome, watchReason := "passed", "CI passed"
	if conclusion == CIFailure {
		outcome, watchReason = "failed", "CI failed"
	}
	title := fmt.Sprintf("%s %s", run.Name, outcome)
	if run.HeadBranch != "" {
		title += " on " + run.HeadBranch
	}

	ev.CI = &CIRun{Workflow: run.Name, Branch: run.HeadBranch, Conclusion: conclusion, RunID: run.ID, Attempt: run.RunAttempt}
	ev.Subject = Subject{Kind: KindCIRun, Number: run.RunNumber, Title: title, URL: run.HTMLURL}
	ev.URL = run.HTMLURL
	ev.Excerpt = run.DisplayTitle
	ev.Watch = WatchActivity{Reason: watchReason, CI: conclusion}
	if conclusion == CIFailure {
		ev.Targets = ciTargets(run)
	}

	ev.Users = map[int64]string{}
	for _, u := range []*ghUser{p.Sender, run.Actor, run.TriggeringActor} {
		if u != nil && u.ID > 0 && u.Login != "" {
			ev.Users[u.ID] = u.Login
		}
	}
	return ev
}

// ciTargets returns the run's actor and, if someone else re-ran it, the
// triggering actor, each once.
func ciTargets(run *ghWorkflowRun) []Target {
	var out []Target
	seen := map[int64]bool{}
	for _, u := range []*ghUser{run.Actor, run.TriggeringActor} {
		user := u.toUser()
		if user.ID == 0 || seen[user.ID] {
			continue
		}
		seen[user.ID] = true
		out = append(out, Target{User: user, Reason: ReasonCIFailed, Self: true})
	}
	return out
}
