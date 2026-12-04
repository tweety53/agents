package store_test

import (
	"context"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/tweety53/agents/stats/internal/records"
	"github.com/tweety53/agents/stats/internal/store"
)

// TestMigration0128ArchivesRetiredGuardRuns pins 0128: a guard_runs row of
// every records.RetiredGuards name moves to archive_guard_runs, column for
// column, and leaves guard_runs; a live guard's row stays where it is, and
// so does a retired guard's row carrying a headless model call, whose spend
// the role-costs view reads from guard_runs; a second run moves nothing more. Seeding every RetiredGuards name makes the
// test fail when that list names a guard the migration's literal lacks.
func TestMigration0128ArchivesRetiredGuardRuns(t *testing.T) {
	t.Parallel()
	st, pool := newRecordStore(t)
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
	exec(`INSERT INTO guard_runs (project_key, guard, worktree, exit_code, outcome, duration_ms, recorded_at,
		headless_role, headless_model, headless_effort, headless_cost_usd, headless_ms)
		VALUES ('p', 'plan-triage', '/w', 0, 'clear', 9, now(), 'plan-triage', 'opus', 'low', 0.5, 8)`)
	before := count(`SELECT count(*) FROM archive_guard_runs`)

	// 0129, 0130, 0132, 0133 and 0134 archive the names RetiredGuards gained after 0128 ran.
	var sql []byte
	for _, f := range []string{"0128_drop_retired_guard_runs.sql", "0129_drop_retired_visual_capture_runs.sql", "0130_drop_retired_wrapper_guard_runs.sql", "0132_drop_retired_reap_guard_runs.sql", "0133_drop_retired_break_and_prove_guard_runs.sql", "0134_drop_retired_workspace_guard_runs.sql"} {
		b, err := os.ReadFile("migrations/" + f)
		if err != nil {
			t.Fatal(err)
		}
		sql = append(append(sql, b...), '\n')
	}
	exec(string(sql))
	exec(string(sql))

	if n := count(`SELECT count(*) FROM guard_runs WHERE guard = ANY($1::text[]) AND headless_role IS NULL`, records.RetiredGuards); n != 0 {
		t.Errorf("guard_runs still holds %d retired-guard rows without a headless call", n)
	}
	if n := count(`SELECT count(*) FROM guard_runs WHERE guard = 'plan-triage' AND headless_role = 'plan-triage'`); n != 1 {
		t.Errorf("guard_runs holds %d plan-triage rows with a headless call, want 1", n)
	}
	roles, err := st.RoleDispatches(ctx, store.Period{From: time.Now().Add(-time.Hour), To: time.Now().Add(time.Hour)}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(roles) != 1 || roles[0].Key != "plan-triage" || roles[0].CostUSD == nil || *roles[0].CostUSD != 0.5 {
		t.Errorf("RoleDispatches = %+v, want the plan-triage headless call at $0.50", roles)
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

// TestMigration0129ArchivesVisualCaptureRuns pins 0129: a visual-capture
// guard_runs row moves to archive_guard_runs once over two runs, and a live
// guard's row stays in guard_runs.
func TestMigration0129ArchivesVisualCaptureRuns(t *testing.T) {
	t.Parallel()
	_, pool := newRecordStore(t)
	ctx := context.Background()
	exec := func(sql string) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql); err != nil {
			t.Fatalf("exec %q: %v", sql, err)
		}
	}
	count := func(q string) int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, q).Scan(&n); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		return n
	}
	exec(`INSERT INTO projects (project_key, main_checkout_path) VALUES ('p', '/tmp/p')`)
	exec(`INSERT INTO guard_runs (project_key, guard, worktree, exit_code, outcome, duration_ms, recorded_at)
		VALUES ('p', 'visual-capture', '/w', 1, 'fired', 7, now()), ('p', 'run-verify-list', '/w', 0, 'clear', 7, now())`)
	before := count(`SELECT count(*) FROM archive_guard_runs`)
	sql, err := os.ReadFile("migrations/0129_drop_retired_visual_capture_runs.sql")
	if err != nil {
		t.Fatal(err)
	}
	exec(string(sql))
	exec(string(sql))
	if n := count(`SELECT count(*) FROM guard_runs WHERE guard = 'visual-capture'`); n != 0 {
		t.Errorf("guard_runs still holds %d visual-capture rows", n)
	}
	if n := count(`SELECT count(*) FROM archive_guard_runs WHERE guard = 'visual-capture'`); n != 1 || count(`SELECT count(*) FROM archive_guard_runs`)-before != 1 {
		t.Errorf("archive_guard_runs holds %d visual-capture rows, want 1 archived once", n)
	}
	if n := count(`SELECT count(*) FROM guard_runs WHERE guard = 'run-verify-list'`); n != 1 {
		t.Errorf("guard_runs holds %d live-guard rows, want 1", n)
	}
}

// TestMigration0130ArchivesWrapperGuardRuns pins 0130: a run of each guard it
// names moves to archive_guard_runs once over two runs, a headless row of one
// stays, and a live guard's row stays in guard_runs.
func TestMigration0130ArchivesWrapperGuardRuns(t *testing.T) {
	t.Parallel()
	_, pool := newRecordStore(t)
	ctx := context.Background()
	exec := func(sql string) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql); err != nil {
			t.Fatalf("exec %q: %v", sql, err)
		}
	}
	count := func(q string) int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, q).Scan(&n); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		return n
	}
	retired := "('pre-existing-failure', 'implement-change', 'verify-change', 'close-task', 'write-panel-diff')"
	exec(`INSERT INTO projects (project_key, main_checkout_path) VALUES ('p', '/tmp/p')`)
	exec(`INSERT INTO guard_runs (project_key, guard, worktree, exit_code, outcome, duration_ms, recorded_at)
		SELECT 'p', g, '/w', 1, 'fired', 7, now() FROM unnest(ARRAY['pre-existing-failure', 'implement-change', 'verify-change', 'close-task', 'write-panel-diff', 'run-verify-list']) AS g`)
	exec(`INSERT INTO guard_runs (project_key, guard, worktree, exit_code, outcome, duration_ms, recorded_at,
		headless_role, headless_model, headless_effort, headless_cost_usd, headless_ms)
		VALUES ('p', 'verify-change', '/w', 0, 'clear', 9, now(), 'r', 'opus', 'low', 0.5, 8)`)
	before := count(`SELECT count(*) FROM archive_guard_runs`)
	sql, err := os.ReadFile("migrations/0130_drop_retired_wrapper_guard_runs.sql")
	if err != nil {
		t.Fatal(err)
	}
	exec(string(sql))
	exec(string(sql))
	if n := count(`SELECT count(*) FROM guard_runs WHERE guard IN ` + retired + ` AND headless_role IS NULL`); n != 0 {
		t.Errorf("guard_runs still holds %d retired rows", n)
	}
	if n := count(`SELECT count(*) FROM guard_runs WHERE guard = 'verify-change'`); n != 1 {
		t.Errorf("guard_runs holds %d headless verify-change rows, want 1", n)
	}
	if n := count(`SELECT count(*) FROM archive_guard_runs`) - before; n != 5 {
		t.Errorf("archive_guard_runs gained %d rows over two runs, want 5", n)
	}
	if n := count(`SELECT count(*) FROM guard_runs WHERE guard = 'run-verify-list'`); n != 1 {
		t.Errorf("guard_runs holds %d live-guard rows, want 1", n)
	}
}
