package store_test

import (
	"context"
	"os"
	"slices"
	"testing"

	"github.com/tweety53/agents/stats/internal/records"
)

// TestMigration0128ArchivesRetiredGuardRuns pins 0128: a guard_runs row of
// every records.RetiredGuards name moves to archive_guard_runs, column for
// column, and leaves guard_runs; a live guard's row stays where it is; a
// second run moves nothing more. Seeding every RetiredGuards name makes the
// test fail when that list names a guard the migration's literal lacks.
func TestMigration0128ArchivesRetiredGuardRuns(t *testing.T) {
	t.Parallel()
	_, pool := newRecordStore(t)
	ctx := context.Background()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("exec %q: %v", sql, err)
		}
	}
	count := func(q string, args ...any) int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, q, args...).Scan(&n); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		return n
	}

	exec(`INSERT INTO projects (project_key, main_checkout_path) VALUES ('p', '/tmp/p')`)
	for _, g := range []string{"check-ui-task-measured", "check-frame-constants", "check-verify-env", "design-repo", "load-sets", "plan-triage"} {
		if !slices.Contains(records.RetiredGuards, g) {
			t.Errorf("%s is not in records.RetiredGuards", g)
		}
	}
	live := []string{"check-visual-trigger", "run-verify-list"}
	exec(`INSERT INTO guard_runs (project_key, guard, worktree, exit_code, outcome, duration_ms, recorded_at, reasons, wait_ms, bootstrap_ms)
		SELECT 'p', g, '/w', 1, 'fired', 7, now(), ARRAY['r'], 3, 5 FROM unnest($1::text[] || $2::text[]) AS g`,
		records.RetiredGuards, live)
	before := count(`SELECT count(*) FROM archive_guard_runs`)

	sql, err := os.ReadFile("migrations/0128_drop_retired_guard_runs.sql")
	if err != nil {
		t.Fatal(err)
	}
	exec(string(sql))
	exec(string(sql))

	if n := count(`SELECT count(*) FROM guard_runs WHERE guard = ANY($1::text[])`, records.RetiredGuards); n != 0 {
		t.Errorf("guard_runs still holds %d retired-guard rows", n)
	}
	if n := count(`SELECT count(*) FROM guard_runs WHERE guard = ANY($1::text[])`, live); n != len(live) {
		t.Errorf("guard_runs holds %d live-guard rows, want %d", n, len(live))
	}
	if n := count(`SELECT count(*) FROM archive_guard_runs
		WHERE guard = ANY($1::text[]) AND reasons = ARRAY['r'] AND wait_ms = 3 AND bootstrap_ms = 5`,
		records.RetiredGuards); n != len(records.RetiredGuards) {
		t.Errorf("archive_guard_runs holds %d archived rows, want %d", n, len(records.RetiredGuards))
	}
	if n := count(`SELECT count(*) FROM archive_guard_runs`) - before; n != len(records.RetiredGuards) {
		t.Errorf("archive_guard_runs gained %d rows over two runs, want %d", n, len(records.RetiredGuards))
	}
}
