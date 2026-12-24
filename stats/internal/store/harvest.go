package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// GetHarvestOffset returns transcriptPath's committed byte offset and whether one
// was ever committed; an unknown transcript is (0, false, nil), not an error.
func (s *Store) GetHarvestOffset(ctx context.Context, transcriptPath string) (int64, bool, error) {
	var offset int64
	err := s.pool.QueryRow(ctx, `
		SELECT byte_offset FROM harvest_offsets WHERE transcript_path = $1
	`, transcriptPath).Scan(&offset)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return 0, false, nil
		}
		return 0, false, fmt.Errorf("store: get harvest offset for %s: %w", transcriptPath, err)
	}
	return offset, true, nil
}

// CommitHarvestBatch applies additive per-stage-run token patches and advances
// transcriptPath's offset from expectedOffset to newOffset in one transaction:
// two separate writes would under- or double-count after a crash or outage.
// The offset write is guarded on expectedOffset/expectedFound (what
// GetHarvestOffset returned), so a concurrent committer of the same bytes cannot
// sum them twice: the loser gets applied=false, err=nil and applies nothing.
// Empty deltas still advance the offset. A nil patch is ErrNilMetricsPatch.
func (s *Store) CommitHarvestBatch(ctx context.Context, transcriptPath string, expectedOffset int64, expectedFound bool, newOffset int64, deltas map[int64]json.RawMessage) (applied bool, err error) {
	for stageRunID, patch := range deltas {
		if patch == nil {
			return false, fmt.Errorf("store: commit harvest batch for %s, stage run %d: %w", transcriptPath, stageRunID, ErrNilMetricsPatch)
		}
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("store: commit harvest batch for %s: begin: %w", transcriptPath, err)
	}
	// The deferred rollback also discards a guard mismatch's tentative writes, since
	// that path never calls Commit; after Commit it is a no-op.
	defer func() { _ = tx.Rollback(ctx) }()

	// The guard runs first, before any metrics write: a caller that has
	// already lost the race should do as little work as possible before
	// finding that out, and must not have touched stage_runs at all by
	// the time it does.
	var guardTag pgconn.CommandTag
	if expectedFound {
		guardTag, err = tx.Exec(ctx, `
			UPDATE harvest_offsets SET byte_offset = $2, updated_at = now()
			WHERE transcript_path = $1 AND byte_offset = $3
		`, transcriptPath, newOffset, expectedOffset)
	} else {
		guardTag, err = tx.Exec(ctx, `
			INSERT INTO harvest_offsets (transcript_path, byte_offset, updated_at)
			VALUES ($1, $2, now())
			ON CONFLICT (transcript_path) DO NOTHING
		`, transcriptPath, newOffset)
	}
	if err != nil {
		return false, fmt.Errorf("store: commit harvest batch for %s: advance offset: %w", transcriptPath, err)
	}
	if guardTag.RowsAffected() == 0 {
		// Lost the race: transcriptPath's row no longer matches what the
		// caller read (or, for a first-ever commit, someone else created
		// it first). Not an error -- see this method's own doc comment.
		return false, nil
	}

	for stageRunID, patch := range deltas {
		tag, err := tx.Exec(ctx, `
			UPDATE stage_runs SET metrics = jsonb_deep_add(metrics, $2::jsonb) WHERE id = $1
		`, stageRunID, patch)
		if err != nil {
			return false, fmt.Errorf("store: commit harvest batch for %s: add token metrics for stage run %d: %w", transcriptPath, stageRunID, err)
		}
		if tag.RowsAffected() == 0 {
			return false, fmt.Errorf("store: commit harvest batch for %s: %w: %d", transcriptPath, ErrStageRunNotFound, stageRunID)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("store: commit harvest batch for %s: commit: %w", transcriptPath, err)
	}
	return true, nil
}
