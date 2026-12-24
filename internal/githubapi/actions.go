package githubapi

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"
)

// Job is one job of a GitHub Actions workflow run.
type Job struct {
	Name        string     `json:"name"`
	Conclusion  string     `json:"conclusion"`
	Labels      []string   `json:"labels"`    // what the job's runs-on asked for
	RunnerID    int64      `json:"runner_id"` // 0 when no machine took the job
	Steps       []struct{} `json:"steps"`
	CreatedAt   time.Time  `json:"created_at"`
	CompletedAt time.Time  `json:"completed_at"`
}

// RunJobs lists the jobs of one attempt of a workflow run (the first 100).
func (c *Client) RunJobs(ctx context.Context, repo string, runID int64, attempt int) ([]Job, error) {
	u := c.endpoint("repos", c.org, repo, "actions", "runs", strconv.FormatInt(runID, 10),
		"attempts", strconv.Itoa(attempt), "jobs")
	q := u.Query()
	q.Set("per_page", perPage)
	u.RawQuery = q.Encode()
	var page struct {
		Jobs []Job `json:"jobs"`
	}
	if _, err := c.getJSON(ctx, u, &page); err != nil {
		return nil, err
	}
	return page.Jobs, nil
}

// RerunFailedJobs runs a finished workflow run's failed jobs again.
func (c *Client) RerunFailedJobs(ctx context.Context, repo string, runID int64) error {
	u := c.endpoint("repos", c.org, repo, "actions", "runs", strconv.FormatInt(runID, 10), "rerun-failed-jobs")
	_, err := c.do(ctx, http.MethodPost, u, nil, nil)
	return err
}

type variable struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// Variable returns a repository's Actions variable, or "" if it isn't set.
// GitHub answers 404 both for a missing variable and for a repository the
// token can't reach; the second is returned as an error.
func (c *Client) Variable(ctx context.Context, repo, name string) (string, error) {
	var v variable
	_, err := c.getJSON(ctx, c.endpoint("repos", c.org, repo, "actions", "variables", name), &v)
	if err == nil {
		return v.Value, nil
	}
	if !errors.Is(err, ErrNotFound) {
		return "", err
	}
	var list struct{}
	if _, err := c.getJSON(ctx, c.endpoint("repos", c.org, repo, "actions", "variables"), &list); err != nil {
		return "", err
	}
	return "", nil
}

// SetVariable creates or updates a repository's Actions variable.
func (c *Client) SetVariable(ctx context.Context, repo, name, value string) error {
	v := variable{Name: name, Value: value}
	_, err := c.do(ctx, http.MethodPatch, c.endpoint("repos", c.org, repo, "actions", "variables", name), v, nil)
	if errors.Is(err, ErrNotFound) {
		_, err = c.do(ctx, http.MethodPost, c.endpoint("repos", c.org, repo, "actions", "variables"), v, nil)
	}
	return err
}

// DeleteVariable removes a repository's Actions variable. Call Variable first:
// here a 404 is an error, since it can also mean the token has no access.
func (c *Client) DeleteVariable(ctx context.Context, repo, name string) error {
	_, err := c.do(ctx, http.MethodDelete, c.endpoint("repos", c.org, repo, "actions", "variables", name), nil, nil)
	return err
}
