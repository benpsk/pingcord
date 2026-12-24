package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// CISwitch is the saved state of the CI switch.
type CISwitch struct {
	Mode       string    // "github", "ubicloud" or "" when not known yet
	ResetMonth string    // last month switched back to GitHub, e.g. "2027-01"
	RetryAt    time.Time // when to try GitHub again early; zero means no plan
	Pending    bool      // some repositories still need the last change
}

// CISwitch returns the saved state, or ErrNotFound before the first save.
func (s *Store) CISwitch(ctx context.Context) (CISwitch, error) {
	var (
		st    CISwitch
		retry string
	)
	err := s.db.QueryRowContext(ctx,
		`SELECT mode, reset_month, retry_at, pending FROM ci_switch WHERE singleton = 1`).
		Scan(&st.Mode, &st.ResetMonth, &retry, &st.Pending)
	if errors.Is(err, sql.ErrNoRows) {
		return CISwitch{}, ErrNotFound
	}
	if err != nil {
		return CISwitch{}, fmt.Errorf("read ci switch: %w", err)
	}
	if retry != "" {
		if st.RetryAt, err = parseTime(retry); err != nil {
			return CISwitch{}, err
		}
	}
	return st, nil
}

// SaveCISwitch replaces the saved state.
func (s *Store) SaveCISwitch(ctx context.Context, st CISwitch) error {
	retry := ""
	if !st.RetryAt.IsZero() {
		retry = st.RetryAt.UTC().Format(time.RFC3339Nano)
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO ci_switch (singleton, mode, reset_month, retry_at, pending) VALUES (1, ?, ?, ?, ?)
		ON CONFLICT (singleton) DO UPDATE SET mode = excluded.mode, reset_month = excluded.reset_month,
			retry_at = excluded.retry_at, pending = excluded.pending`,
		st.Mode, st.ResetMonth, retry, st.Pending)
	if err != nil {
		return fmt.Errorf("save ci switch: %w", err)
	}
	return nil
}

// AddCINotify adds a Discord user to the people pinged about CI switches.
// Adding someone twice is a no-op.
func (s *Store) AddCINotify(ctx context.Context, discordID, createdBy string) error {
	if discordID == "" || createdBy == "" {
		return errors.New("ci notify: user and creator are required")
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO ci_notify (discord_id, created_by, created_at) VALUES (?, ?, ?)
		ON CONFLICT (discord_id) DO NOTHING`, discordID, createdBy, s.timestamp())
	if err != nil {
		return fmt.Errorf("add ci notify: %w", err)
	}
	return nil
}

// RemoveCINotify removes a Discord user, or returns ErrNotFound.
func (s *Store) RemoveCINotify(ctx context.Context, discordID string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM ci_notify WHERE discord_id = ?`, discordID)
	if err != nil {
		return fmt.Errorf("remove ci notify: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("remove ci notify: %w", err)
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// ListCINotify returns the Discord users to ping, in the order they were added.
func (s *Store) ListCINotify(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT discord_id FROM ci_notify ORDER BY created_at, discord_id`)
	if err != nil {
		return nil, fmt.Errorf("list ci notify: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan ci notify: %w", err)
		}
		out = append(out, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate ci notify: %w", err)
	}
	return out, nil
}
