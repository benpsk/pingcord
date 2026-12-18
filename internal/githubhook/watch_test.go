package githubhook

import "testing"

func TestParseWatchActivity(t *testing.T) {
	tests := []struct {
		event, fixture string
		wantReason     string
	}{
		{"pull_request", "pull_request_opened", "new PR"},
		{"pull_request", "pull_request_opened_draft", ""},
		{"pull_request", "pull_request_ready_for_review", "new PR"},
		{"pull_request", "pull_request_closed_merged", "PR merged"},
		{"pull_request", "pull_request_closed_unmerged", "PR closed"},
		{"pull_request", "pull_request_closed_draft", ""},
		{"pull_request", "pull_request_reopened", "PR reopened"},
		{"pull_request", "pull_request_synchronize", ""},
		{"pull_request", "pull_request_review_requested_user", ""},
		{"pull_request", "pull_request_edited_body", ""},
		{"pull_request_review", "pull_request_review_approved", "new review"},
		{"pull_request_review", "pull_request_review_on_draft", ""},
		{"pull_request_review_comment", "pull_request_review_comment_created", ""},
		{"issue_comment", "issue_comment_created_pr", "new comment"},
		{"issue_comment", "issue_comment_edited", ""},
		{"issues", "issues_opened", "new issue"},
		{"issues", "issues_closed", "issue closed"},
		{"issues", "issues_reopened", "issue reopened"},
		{"issues", "issues_labeled", ""},
		{"discussion", "discussion_created", "new discussion"},
		{"discussion_comment", "discussion_comment_created", "new comment"},
		{"release", "release_published", "release published"},
		{"release", "release_created", ""},
		{"commit_comment", "commit_comment_created", ""},
	}
	for _, tt := range tests {
		t.Run(tt.fixture, func(t *testing.T) {
			ev, err := Parse(tt.event, loadFixture(t, tt.fixture))
			if err != nil {
				t.Fatal(err)
			}
			if ev.Watch.Reason != tt.wantReason || ev.Watch.Watched() != (tt.wantReason != "") {
				t.Fatalf("Watch = %+v, want reason %q", ev.Watch, tt.wantReason)
			}
		})
	}
}
