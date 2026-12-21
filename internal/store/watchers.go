package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// Which CI run outcomes a watcher is pinged for, named as GitHub names a
// run's conclusion.
const (
	CIFailure = "failure" // the default
	CISuccess = "success"
	CIBoth    = "both"
)

// ValidCI reports whether ci is a CI choice a watch can store.
func ValidCI(ci string) bool {
	return ci == CIFailure || ci == CISuccess || ci == CIBoth
}

// CICovers reports whether a watcher's CI choice includes a run's conclusion
// (CIFailure or CISuccess).
func CICovers(choice, conclusion string) bool {
	return choice == CIBoth || choice == conclusion
}

// Watch is an admin-configured watch: DiscordID is pinged for all activity,
// org-wide (Repo == "") or in one repo, and for the CI run outcomes in CI.
type Watch struct {
	DiscordID     string
	Repo          string
	CI            string // CIFailure, CISuccess or CIBoth; empty means CIFailure
	CreatedBy     string
	CreatedAt     time.Time
	ExcludedRepos []string // Populated by ListWatches for org-wide watches.
}

// Watcher is a watch joined with its owner's link, as needed to ping them.
type Watcher struct {
	DiscordID   string
	Repo        string
	CI          string
	GitHubID    int64
	GitHubLogin string
}

// SetWatch creates a watch, or replaces the CI choice and creator of an
// existing one for the same user and repo.
func (s *Store) SetWatch(ctx context.Context, w Watch) error {
	return s.SetWatches(ctx, []Watch{w})
}

// SetWatches applies the entire selection atomically.
func (s *Store) SetWatches(ctx context.Context, watches []Watch) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		for _, w := range watches {
			if w.CI == "" {
				w.CI = CIFailure
			}
			if w.DiscordID == "" || w.CreatedBy == "" || !ValidCI(w.CI) {
				return errors.New("set watch: discord id, creator and a valid CI choice are required")
			}
			if w.Repo != "" {
				if _, err := tx.ExecContext(ctx, `DELETE FROM watch_exclusions WHERE discord_id = ? AND repo = ?`, w.DiscordID, w.Repo); err != nil {
					return fmt.Errorf("restore repo watch: %w", err)
				}
			}
			_, err := tx.ExecContext(ctx, `
		INSERT INTO watchers (discord_id, repo, ci, created_by, created_at) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT (discord_id, repo) DO UPDATE SET
			ci         = excluded.ci,
			created_by = excluded.created_by`,
				w.DiscordID, w.Repo, w.CI, w.CreatedBy, s.timestamp())
			if err != nil {
				return fmt.Errorf("set watch: %w", err)
			}
		}
		return nil
	})
}

// RemoveWatch stops one explicit or inherited watch (repo "" means org-wide).
func (s *Store) RemoveWatch(ctx context.Context, discordID, repo string) (Watch, error) {
	removed, err := s.RemoveWatches(ctx, discordID, []string{repo})
	if err != nil {
		return Watch{}, err
	}
	return removed[0], nil
}

// RemoveWatches rolls back the entire selection if any watch is missing.
func (s *Store) RemoveWatches(ctx context.Context, discordID string, repos []string) ([]Watch, error) {
	var removed []Watch
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		for _, repo := range repos {
			// Prefer explicit watch metadata, falling back to inherited coverage.
			w, err := scanWatch(tx.QueryRowContext(ctx, `
				SELECT discord_id, repo, ci, created_by, created_at, NULL
				FROM watchers
				WHERE discord_id = ?1 AND (repo = ?2 OR (repo = '' AND NOT EXISTS (
					SELECT 1 FROM watch_exclusions WHERE discord_id = ?1 AND repo = ?2
				)))
				ORDER BY repo DESC LIMIT 1`, discordID, repo))
			if err != nil {
				return err
			}
			if repo != "" {
				if w.Repo == "" {
					w.Repo = repo
				}
				if _, err := tx.ExecContext(ctx, `
					INSERT INTO watch_exclusions (discord_id, repo)
					SELECT discord_id, ? FROM watchers WHERE discord_id = ? AND repo = ''`, w.Repo, discordID); err != nil {
					return fmt.Errorf("exclude watched repo: %w", err)
				}
			}
			if _, err := tx.ExecContext(ctx,
				`DELETE FROM watchers WHERE discord_id = ? AND repo = ?`, discordID, repo); err != nil {
				return fmt.Errorf("remove watch: %w", err)
			}
			removed = append(removed, w)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return removed, nil
}

// ListWatches returns every watch, ordered by user then repo (org-wide first).
func (s *Store) ListWatches(ctx context.Context) ([]Watch, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT w.discord_id, w.repo, w.ci, w.created_by, w.created_at, e.repo
		FROM watchers w LEFT JOIN watch_exclusions e ON w.discord_id = e.discord_id AND w.repo = e.scope
		ORDER BY w.discord_id, w.repo, e.repo`)
	if err != nil {
		return nil, fmt.Errorf("list watches: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []Watch
	for rows.Next() {
		w, err := scanWatch(rows)
		if err != nil {
			return nil, err
		}
		if n := len(out); n > 0 && w.Repo == "" && out[n-1].Repo == "" && out[n-1].DiscordID == w.DiscordID {
			out[n-1].ExcludedRepos = append(out[n-1].ExcludedRepos, w.ExcludedRepos...)
		} else {
			out = append(out, w)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate watches: %w", err)
	}
	return out, nil
}

// WatchersFor returns the org-wide watches plus the watches for repo, for
// users who are linked (unlinked users can't be pinged).
func (s *Store) WatchersFor(ctx context.Context, repo string) ([]Watcher, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT w.discord_id, w.repo, w.ci, l.github_id, l.github_login
		FROM watchers w JOIN links l ON l.discord_id = w.discord_id
		WHERE w.repo = ?1 OR (w.repo = '' AND NOT EXISTS (
			SELECT 1 FROM watch_exclusions e WHERE e.discord_id = w.discord_id AND e.repo = ?1
		))
		ORDER BY w.discord_id, w.repo`, repo)
	if err != nil {
		return nil, fmt.Errorf("query watchers: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []Watcher
	for rows.Next() {
		var w Watcher
		if err := rows.Scan(&w.DiscordID, &w.Repo, &w.CI, &w.GitHubID, &w.GitHubLogin); err != nil {
			return nil, fmt.Errorf("scan watcher: %w", err)
		}
		out = append(out, w)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate watchers: %w", err)
	}
	return out, nil
}

// RecordRepo remembers a repo name seen in a webhook, for autocomplete.
func (s *Store) RecordRepo(ctx context.Context, name string) error {
	if name == "" {
		return nil
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO seen_repos (name, last_seen) VALUES (?, ?)
		ON CONFLICT (name) DO UPDATE SET last_seen = excluded.last_seen`,
		name, s.timestamp())
	if err != nil {
		return fmt.Errorf("record repo: %w", err)
	}
	return nil
}

// ListRepos returns the repo names seen so far, alphabetically.
func (s *Store) ListRepos(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT name FROM seen_repos ORDER BY name`)
	if err != nil {
		return nil, fmt.Errorf("list repos: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, fmt.Errorf("scan repo: %w", err)
		}
		out = append(out, name)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate repos: %w", err)
	}
	return out, nil
}

func scanWatch(r rowScanner) (Watch, error) {
	var (
		w       Watch
		created string
	)
	var excluded sql.NullString
	err := r.Scan(&w.DiscordID, &w.Repo, &w.CI, &w.CreatedBy, &created, &excluded)
	if excluded.Valid {
		w.ExcludedRepos = []string{excluded.String}
	}
	if errors.Is(err, sql.ErrNoRows) {
		return Watch{}, ErrNotFound
	}
	if err != nil {
		return Watch{}, fmt.Errorf("scan watch: %w", err)
	}
	if w.CreatedAt, err = parseTime(created); err != nil {
		return Watch{}, err
	}
	return w, nil
}

// deleteWatches removes all watches of a Discord user (inside a link change).
func deleteWatches(ctx context.Context, tx *sql.Tx, discordID string) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM watchers WHERE discord_id = ?`, discordID); err != nil {
		return fmt.Errorf("delete watches: %w", err)
	}
	return nil
}
