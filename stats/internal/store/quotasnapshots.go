package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// QuotaSnapshot is the account's cumulative weekly-quota % at one instant.
type QuotaSnapshot struct {
	TakenAt time.Time `json:"takenAt"`
	Pct     float64   `json:"pct"`
}

// QuotaSnapshots reads the snapshots taken in [from, to), in time order.
func (s *Store) QuotaSnapshots(ctx context.Context, from, to time.Time) ([]QuotaSnapshot, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT taken_at, pct FROM quota_snapshots
		WHERE taken_at >= $1 AND taken_at < $2
		ORDER BY taken_at
	`, from, to)
	if err != nil {
		return nil, fmt.Errorf("store: quota snapshots: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (QuotaSnapshot, error) {
		var q QuotaSnapshot
		err := r.Scan(&q.TakenAt, &q.Pct)
		q.TakenAt = q.TakenAt.UTC()
		return q, err
	})
	if err != nil {
		return nil, fmt.Errorf("store: quota snapshots: %w", err)
	}
	if out == nil {
		out = []QuotaSnapshot{}
	}
	return out, nil
}

// LatestQuotaSnapshot reads the newest snapshot; ok is false when none exists.
func (s *Store) LatestQuotaSnapshot(ctx context.Context) (q QuotaSnapshot, ok bool, err error) {
	err = s.pool.QueryRow(ctx, `SELECT taken_at, pct FROM quota_snapshots ORDER BY taken_at DESC LIMIT 1`).Scan(&q.TakenAt, &q.Pct)
	if errors.Is(err, pgx.ErrNoRows) {
		return QuotaSnapshot{}, false, nil
	}
	if err != nil {
		return QuotaSnapshot{}, false, fmt.Errorf("store: latest quota snapshot: %w", err)
	}
	q.TakenAt = q.TakenAt.UTC()
	return q, true, nil
}

// PutQuotaSnapshot records pct as taken at at unless a snapshot exists in the
// hour up to at (a later one does not count), in one statement so concurrent
// puts cannot both pass the check; a skipped put still succeeds.
func (s *Store) PutQuotaSnapshot(ctx context.Context, at time.Time, pct float64) error {
	if _, err := s.pool.Exec(ctx, `
		INSERT INTO quota_snapshots (taken_at, pct)
		SELECT $1, $2
		WHERE NOT EXISTS (
			SELECT 1 FROM quota_snapshots
			WHERE taken_at > $1::timestamptz - interval '1 hour' AND taken_at <= $1
		)
		ON CONFLICT (taken_at) DO NOTHING
	`, at, pct); err != nil {
		return fmt.Errorf("store: put quota snapshot: %w", err)
	}
	return nil
}
