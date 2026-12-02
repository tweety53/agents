package store_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/tweety53/agents/stats/internal/store"
)

// silentStage begins one stage run started two hours before now, the silence cutoff
// these tests sweep with being one hour before now.
func silentStage(t *testing.T, st *store.Store, projectKey, stage string, now time.Time) store.StageRun {
	t.Helper()
	in := baseBeginInput(projectKey, "kan-1", "/flow", stage)
	in.StartedAt = now.Add(-2 * time.Hour)
	run, err := st.BeginStage(context.Background(), in)
	if err != nil {
		t.Fatalf("BeginStage %s: %v", stage, err)
	}
	return run
}

// TestSweepIsIdempotent asserts that sweeping twice closes a silent stage run once: the
// second pass neither re-closes the row (bumping its EndedAt) nor reports a phantom
// second closure. Dropping `ended_at IS NULL` from SweepAbandoned's WHERE clause fails it.
func TestSweepIsIdempotent(t *testing.T) {
	t.Parallel()
	st := newTestStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-sweep-idempotent-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")
	now := time.Date(2026, 8, 13, 15, 0, 0, 0, time.UTC)
	run := silentStage(t, st, projectKey, "SDD + TDD per task", now)

	first, err := st.SweepAbandoned(ctx, now.Add(-time.Hour))
	if err != nil || first != 1 {
		t.Fatalf("first sweep = %d, %v; want 1, nil", first, err)
	}
	afterFirst, err := st.GetStageRun(ctx, run.ID)
	if err != nil {
		t.Fatalf("GetStageRun after first sweep: %v", err)
	}

	second, err := st.SweepAbandoned(ctx, now.Add(10*time.Minute-time.Hour))
	if err != nil || second != 0 {
		t.Fatalf("second sweep = %d, %v; want 0, nil (already closed)", second, err)
	}
	afterSecond, err := st.GetStageRun(ctx, run.ID)
	if err != nil {
		t.Fatalf("GetStageRun after second sweep: %v", err)
	}
	if !afterSecond.EndedAt.Equal(*afterFirst.EndedAt) {
		t.Errorf("EndedAt changed on the second sweep: %v -> %v", afterFirst.EndedAt, afterSecond.EndedAt)
	}
	if *afterSecond.Outcome != "abandoned" {
		t.Errorf("Outcome = %v, want \"abandoned\" (unchanged)", afterSecond.Outcome)
	}
}

// TestConcurrentSweepersDoNotDoubleCloseOrCollide: five sweeps at once (two flowd
// processes, or one racing itself) close each silent row exactly once in total and never
// error — SweepAbandoned relies on Postgres's per-row locking and read-committed re-check,
// with no client-side check-then-act.
// smoke: core — a data-race test of concurrent sweepers
func TestConcurrentSweepersDoNotDoubleCloseOrCollide(t *testing.T) {
	t.Parallel()
	st := newTestStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-sweep-concurrent-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")
	now := time.Date(2026, 8, 13, 15, 0, 0, 0, time.UTC)
	const rows = 20
	for i := range rows {
		silentStage(t, st, projectKey, fmt.Sprintf("stage-%d", i), now)
	}

	var (
		wg    sync.WaitGroup
		mu    sync.Mutex
		total int64
		errs  []error
	)
	for range 5 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			n, err := st.SweepAbandoned(ctx, now.Add(-time.Hour))
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				errs = append(errs, err)
				return
			}
			total += n
		}()
	}
	wg.Wait()

	for _, err := range errs {
		t.Errorf("concurrent sweep error: %v", err)
	}
	if total != rows {
		t.Errorf("concurrent sweeps closed %d rows in total, want exactly %d (no double-count, none missed)", total, rows)
	}
}

// TestSweepRacingLiveEndDoesNotCorruptOutcome: a sweep racing a live `stage end` on the
// same row leaves one coherent outcome — the live end's when it won, or "abandoned" with
// the live end refused store.ErrStageRunAlreadyClosed when the sweep won — never a torn
// row (an outcome with no end instant, or the reverse).
func TestSweepRacingLiveEndDoesNotCorruptOutcome(t *testing.T) {
	t.Parallel()
	st := newTestStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-sweep-race-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")
	now := time.Date(2026, 8, 13, 15, 0, 0, 0, time.UTC)
	run := silentStage(t, st, projectKey, "SDD + TDD per task", now)

	var wg sync.WaitGroup
	var sweepErr, endErr error
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, sweepErr = st.SweepAbandoned(ctx, now.Add(-time.Hour))
	}()
	go func() {
		defer wg.Done()
		endErr = st.EndStage(ctx, run.ID, now.Add(-time.Minute), "completed")
	}()
	wg.Wait()

	if sweepErr != nil {
		t.Fatalf("sweep: %v", sweepErr)
	}
	if endErr != nil && !errors.Is(endErr, store.ErrStageRunAlreadyClosed) {
		t.Fatalf("live EndStage: %v", endErr)
	}
	got, err := st.GetStageRun(ctx, run.ID)
	if err != nil {
		t.Fatalf("GetStageRun: %v", err)
	}
	if got.EndedAt == nil || got.Outcome == nil {
		t.Fatalf("stage run left inconsistent: EndedAt=%v, Outcome=%v", got.EndedAt, got.Outcome)
	}
	want := "completed"
	if endErr != nil {
		want = "abandoned"
	}
	if *got.Outcome != want {
		t.Fatalf("Outcome = %q, want %q (whichever of sweep/live-end reported winning)", *got.Outcome, want)
	}
}
