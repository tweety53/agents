package store

// older.go — the older_issues table (0143_older_issues.sql): a late
// review's older defects, recorded per change and filed into Jira at
// landing.

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/tweety53/agents/stats/internal/records"
)

// RecordOlder records one older defect against a change. A text identical
// to one the change already holds is not inserted again: that row is
// returned instead, as RecordPass does. An unknown (projectKey, change) is
// ErrChangeNotFound.
func (s *Store) RecordOlder(ctx context.Context, projectKey, change string, in records.Older) (records.Older, error) {
	out := records.Older{Change: change}
	err := s.pool.QueryRow(ctx, `
		WITH c AS (
			SELECT id FROM changes WHERE project_key = $1 AND name = $2
		), existing AS (
			SELECT o.id, o.text, o.created_at, o.filed_in FROM older_issues o JOIN c ON o.change_id = c.id
			WHERE o.text = $3
			ORDER BY o.id LIMIT 1
		), ins AS (
			INSERT INTO older_issues (change_id, text)
			SELECT c.id, $3 FROM c
			WHERE NOT EXISTS (SELECT 1 FROM existing)
			RETURNING id, text, created_at, filed_in
		)
		SELECT id, text, created_at, filed_in FROM existing
		UNION ALL
		SELECT id, text, created_at, filed_in FROM ins
	`, projectKey, change, in.Text).Scan(&out.ID, &out.Text, &out.CreatedAt, &out.FiledIn)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return records.Older{}, fmt.Errorf("%w: %s/%s", ErrChangeNotFound, projectKey, change)
		}
		return records.Older{}, fmt.Errorf("store: record older for %s/%s: %w", projectKey, change, err)
	}
	return out, nil
}

// ListOlder reads projectKey's older defects across its changes in id
// order; unfiledOnly keeps the rows not yet filed.
func (s *Store) ListOlder(ctx context.Context, projectKey string, unfiledOnly bool) ([]records.Older, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT o.id, c.name, o.text, o.created_at, o.filed_in
		FROM older_issues o JOIN changes c ON c.id = o.change_id
		WHERE c.project_key = $1 AND (NOT $2 OR o.filed_in = '')
		ORDER BY o.id
	`, projectKey, unfiledOnly)
	if err != nil {
		return nil, fmt.Errorf("store: list older for %s: %w", projectKey, err)
	}
	out, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (records.Older, error) {
		var o records.Older
		err := row.Scan(&o.ID, &o.Change, &o.Text, &o.CreatedAt, &o.FiledIn)
		return o, err
	})
	if err != nil {
		return nil, fmt.Errorf("store: list older for %s: %w", projectKey, err)
	}
	return out, nil
}

// MarkOlderFiled sets row ids[i]'s filed_in to keys[i], each only where the
// row is still unfiled, in one statement.
func (s *Store) MarkOlderFiled(ctx context.Context, ids []int64, keys []string) error {
	if len(ids) != len(keys) {
		return fmt.Errorf("store: mark older filed: %d ids, %d keys", len(ids), len(keys))
	}
	_, err := s.pool.Exec(ctx, `
		UPDATE older_issues o SET filed_in = f.key
		FROM unnest($1::bigint[], $2::text[]) AS f(id, key)
		WHERE o.id = f.id AND o.filed_in = ''
	`, ids, keys)
	if err != nil {
		return fmt.Errorf("store: mark older filed: %w", err)
	}
	return nil
}
