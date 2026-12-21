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
	case "pull_request.opened":
		return at("opened the PR")
	case "pull_request.ready_for_review":
		return at("marked the PR ready for review")
	case "pull_request.closed":
		if p.PullRequest != nil && p.PullRequest.Merged {
			return at("merged the PR")
		}
		return at("closed the PR")
	case "pull_request.reopened":
		return at("reopened the PR")
	case "pull_request_review.submitted":
		return at("submitted a review")
	case "issue_comment.created", "discussion_comment.created":
		return at("posted a comment")
	case "issues.opened":
		return at("opened the issue")
	case "issues.closed":
		return at("closed the issue")
	case "issues.reopened":
		return at("reopened the issue")
	case "discussion.created":
		return at("started the discussion")
	case "release.published":
		return at("published the release")
	}
	return WatchActivity{}
}
