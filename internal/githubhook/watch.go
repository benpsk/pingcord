package githubhook

// WatchActivity says whether an event concerns watchers and, if so, why they
// are pinged. A watch means "all activity" in its repo (or the whole org), so
// any event with a Reason reaches every matching watcher.
type WatchActivity struct {
	Reason string // empty: no watcher is pinged
	// CI is the run's conclusion (CIFailure or CISuccess) for CI events, so
	// only watchers who chose that outcome are pinged. Empty for other events.
	CI string
}

// Watched reports whether the event concerns watchers at all.
func (w WatchActivity) Watched() bool { return w.Reason != "" }

// watchActivity classifies an event for watchers. Draft PRs are skipped
// until they are marked ready for review; pushes, edits, labels and inline
// review comments never notify watchers.
func watchActivity(name string, p *ghPayload) WatchActivity {
	if p.PullRequest != nil && p.PullRequest.Draft {
		return WatchActivity{}
	}
	at := func(reason string) WatchActivity { return WatchActivity{Reason: reason} }

	switch name + "." + p.Action {
	case "pull_request.opened", "pull_request.ready_for_review":
		return at("new PR")
	case "pull_request.closed":
		if p.PullRequest != nil && p.PullRequest.Merged {
			return at("PR merged")
		}
		return at("PR closed")
	case "pull_request.reopened":
		return at("PR reopened")
	case "pull_request_review.submitted":
		return at("new review")
	case "issue_comment.created", "discussion_comment.created":
		return at("new comment")
	case "issues.opened":
		return at("new issue")
	case "issues.closed":
		return at("issue closed")
	case "issues.reopened":
		return at("issue reopened")
	case "discussion.created":
		return at("new discussion")
	case "release.published":
		return at("release published")
	}
	return WatchActivity{}
}
