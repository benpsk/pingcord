package githubhook

import (
	"reflect"
	"testing"
)

func TestParseWorkflowRun(t *testing.T) {
	alice := User{ID: 1, Login: "alice"}
	bob := User{ID: 2, Login: "bob"}
	tests := []struct {
		fixture     string
		wantCI      *CIRun
		wantTitle   string
		wantWatch   WatchActivity
		wantTargets []Target
	}{
		{
			fixture:     "workflow_run_failure",
			wantCI:      &CIRun{Workflow: "ci", Branch: "feature/login", Conclusion: CIFailure, RunID: 555, Attempt: 1},
			wantTitle:   "ci failed on feature/login",
			wantWatch:   WatchActivity{Reason: "CI failed", CI: CIFailure},
			wantTargets: []Target{{User: alice, Reason: ReasonCIFailed, Self: true}},
		},
		{
			fixture:     "workflow_run_timed_out",
			wantCI:      &CIRun{Workflow: "ci", Branch: "feature/login", Conclusion: CIFailure, RunID: 555, Attempt: 1},
			wantTitle:   "ci failed on feature/login",
			wantWatch:   WatchActivity{Reason: "CI failed", CI: CIFailure},
			wantTargets: []Target{{User: alice, Reason: ReasonCIFailed, Self: true}},
		},
		{
			// Someone else re-ran alice's run: both are pinged.
			fixture:   "workflow_run_rerun_failure",
			wantCI:    &CIRun{Workflow: "ci", Branch: "feature/login", Conclusion: CIFailure, RunID: 555, Attempt: 2},
			wantTitle: "ci failed on feature/login",
			wantWatch: WatchActivity{Reason: "CI failed", CI: CIFailure},
			wantTargets: []Target{
				{User: alice, Reason: ReasonCIFailed, Self: true},
				{User: bob, Reason: ReasonCIFailed, Self: true},
			},
		},
		{
			// Success only reaches watchers who asked for it.
			fixture:   "workflow_run_success",
			wantCI:    &CIRun{Workflow: "ci", Branch: "feature/login", Conclusion: CISuccess, RunID: 555, Attempt: 1},
			wantTitle: "ci passed on feature/login",
			wantWatch: WatchActivity{Reason: "CI passed", CI: CISuccess},
		},
		{fixture: "workflow_run_cancelled"},
		{fixture: "workflow_run_requested"},
	}
	for _, tt := range tests {
		t.Run(tt.fixture, func(t *testing.T) {
			ev, err := Parse("workflow_run", loadFixture(t, tt.fixture))
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(ev.CI, tt.wantCI) {
				t.Fatalf("CI = %+v, want %+v", ev.CI, tt.wantCI)
			}
			if ev.Subject.Title != tt.wantTitle || ev.Watch != tt.wantWatch {
				t.Fatalf("title %q watch %+v, want %q %+v", ev.Subject.Title, ev.Watch, tt.wantTitle, tt.wantWatch)
			}
			if !reflect.DeepEqual(ev.Targets, tt.wantTargets) {
				t.Fatalf("targets = %+v, want %+v", ev.Targets, tt.wantTargets)
			}
			if ev.Repo != "my-org/api" || ev.Org != "my-org" {
				t.Fatalf("repo/org = %q %q", ev.Repo, ev.Org)
			}
			if len(ev.Mentions.Users) != 0 {
				t.Fatalf("CI runs never ping @mentions from the run title: %+v", ev.Mentions)
			}
			if tt.wantCI == nil {
				return
			}
			if ev.Subject.Kind != KindCIRun || ev.Subject.Number != 42 ||
				ev.URL != "https://github.com/my-org/api/actions/runs/555" ||
				ev.Excerpt != "Add login flow (@dave please look)" {
				t.Fatalf("subject %+v url %q excerpt %q", ev.Subject, ev.URL, ev.Excerpt)
			}
			if ev.Users[1] != "alice" {
				t.Fatalf("users = %v", ev.Users)
			}
		})
	}
}

func TestParseWorkflowRunFromBot(t *testing.T) {
	ev, err := Parse("workflow_run", loadFixture(t, "workflow_run_bot_failure"))
	if err != nil {
		t.Fatal(err)
	}
	if !ev.Actor.IsBot || len(ev.Targets) != 1 || !ev.Targets[0].User.IsBot {
		t.Fatalf("bot run must be marked as bot so the notifier can skip it: %+v", ev)
	}
}

func TestParseWorkflowRunWithoutBranch(t *testing.T) {
	body := []byte(`{"action":"completed","workflow_run":{"name":"nightly","run_number":7,"conclusion":"failure"},` +
		`"repository":{"full_name":"my-org/api"},"sender":{"login":"alice","id":1}}`)
	ev, err := Parse("workflow_run", body)
	if err != nil {
		t.Fatal(err)
	}
	if ev.Subject.Title != "nightly failed" {
		t.Fatalf("title = %q", ev.Subject.Title)
	}
	if len(ev.Targets) != 0 {
		t.Fatalf("no actor in the run means nobody is involved: %+v", ev.Targets)
	}
}
