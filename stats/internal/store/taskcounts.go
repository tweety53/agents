package store

// taskcounts.go — the change_task_counts table (0026_task_counts.sql):
// one append-only row per observation of a change plan's total task
// count and, since 0055, its plan-correction count. Nothing here upserts; the series is the trend, so every insert
// is a new observation exactly as recordPass's routes treat their rows.

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/tweety53/agents/stats/internal/records"
)

// ErrInvalidTaskCount is a caller mistake: a total that is not a positive
// integer counts no plan, and the CHECK constraint in the migration would
// refuse it anyway -- refused here first, before the store is touched, so
// the route answers 400 rather than 500.
var ErrInvalidTaskCount = errors.New("store: task count needs a positive total and non-negative corrections")

// RecordTaskCount records one observation of a change plan's total task
// count. An unknown (projectKey, change) pair is ErrChangeNotFound, the
// same resolution RecordDecision applies.
func (s *Store) RecordTaskCount(ctx context.Context, projectKey, change string, in records.TaskCount) (records.TaskCount, error) {
	if in.TotalTasks <= 0 {
		return records.TaskCount{}, fmt.Errorf("%w: got total %d", ErrInvalidTaskCount, in.TotalTasks)
	}
	if in.Corrections < 0 {
		return records.TaskCount{}, fmt.Errorf("%w: got corrections %d", ErrInvalidTaskCount, in.Corrections)
	}

	var out records.TaskCount
	err := s.pool.QueryRow(ctx, `
		INSERT INTO change_task_counts (change_id, total_tasks, corrections)
		SELECT c.id, $3, $4
		FROM changes c
		WHERE c.project_key = $1 AND c.name = $2
		RETURNING id, total_tasks, corrections, observed_at
	`, projectKey, change, in.TotalTasks, in.Corrections).
		Scan(&out.ID, &out.TotalTasks, &out.Corrections, &out.ObservedAt)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return records.TaskCount{}, fmt.Errorf("%w: %s/%s", ErrChangeNotFound, projectKey, change)
		}
		return records.TaskCount{}, fmt.Errorf("store: record task count for %s/%s: %w", projectKey, change, err)
	}
	return out, nil
}
