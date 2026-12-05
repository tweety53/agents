package store_test

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/tweety53/agents/stats/internal/store"
)

// TestMigration0139ReplacesInlineRunnerRows pins 0139: an inline runner row
// that overlapped run-verify-list runs of its change's worktree names its
// change on them; one that overlapped none is copied into guard_runs with an
// empty worktree (skipped counts as clear, blocked as fired); an open one is
// dropped. A finding pointing at a deleted row loses the link. A real
// agent's runner row stays, and a second run changes nothing. Guard health
// leaves the copied runs out: they carry timing, not a guard's record.
func TestMigration0139ReplacesInlineRunnerRows(t *testing.T) {
	t.Parallel()
	st, pool := newRecordStore(t)
	ctx := context.Background()
	exec := func(sql string) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql); err != nil {
			t.Fatalf("exec %q: %v", sql, err)
		}
	}
	exec(`INSERT INTO projects (project_key, main_checkout_path) VALUES ('p', '/tmp/p'), ('peer', '/tmp/peer')`)
	exec(`INSERT INTO changes (id, project_key, name, state, updated_at, updated_by) VALUES (900, 'p', 'kan-1', 'IMPLEMENTING', now(), 't')`)
	exec(`INSERT INTO dispatches (id, change_id, seq, role, model, agent_id, dispatch_key, started_at, ended_at, outcome) VALUES
		(9001, 900, 1, 'runner', 'haiku', 'inline', 'verify',   '2026-01-01 10:00Z', '2026-01-01 10:10Z', 'completed'),
		(9002, 900, 2, 'runner', 'haiku', 'inline', 'verify-2', '2026-01-01 11:00Z', '2026-01-01 11:05Z', 'blocked'),
		(9003, 900, 3, 'runner', 'haiku', 'inline', 'verify-3', '2026-01-01 12:00Z', NULL, NULL),
		(9004, 900, 4, 'runner', 'haiku', 'inline', 'verify-4', '2026-01-01 15:00Z', '2026-01-01 15:02Z', 'skipped'),
		(9005, 900, 5, 'runner', 'haiku', 'a1', 'runner-1', '2026-01-01 13:00Z', '2026-01-01 13:05Z', 'completed')`)
	exec(`INSERT INTO findings (change_id, dispatch_id, ref, round, slot, severity, note, status) VALUES (900, 9002, 'F1', 1, 'primary', 'Minor', 'x', 'open')`)
	exec(`INSERT INTO guard_runs (project_key, guard, worktree, exit_code, outcome, duration_ms, recorded_at) VALUES
		('p',    'run-verify-list', '/x/gymie-worktrees/kan-1',            0, 'clear', 540000, '2026-01-01 10:09:30Z'),
		('peer', 'run-verify-list', '/x/gymie-frontend-worktrees/kan-1/a', 0, 'clear', 540000, '2026-01-01 10:09:40Z'),
		('p',    'run-verify-list', '/x/gymie-worktrees/kan-1-b',          0, 'clear', 540000, '2026-01-01 10:09:30Z'),
		('p',    'run-verify-list', '/x/gymie-worktrees/kan-2',            0, 'clear', 540000, '2026-01-01 10:09:30Z')`)
	b, err := os.ReadFile("migrations/0139_drop_inline_runner_rows.sql")
	if err != nil {
		t.Fatal(err)
	}
	exec(string(b))
	exec(string(b))

	assertInlineRunnerConverted(ctx, t, pool)

	period := store.Period{From: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), To: time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)}
	health, err := st.GuardHealth(ctx, period, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(health) != 1 || health[0].Runs != 4 || health[0].Fired != 0 {
		t.Errorf("GuardHealth = %+v, want one run-verify-list row of 4 runs, none fired", health)
	}
}

func assertInlineRunnerConverted(ctx context.Context, t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	var matched, fired, skipped, unnamed, total, inline, agent, unlinked int
	if err := pool.QueryRow(ctx, `SELECT
		(SELECT count(*) FROM guard_runs WHERE change = 'kan-1' AND worktree LIKE '%-worktrees/kan-1%'),
		(SELECT count(*) FROM guard_runs WHERE change = 'kan-1' AND project_key = 'p' AND worktree = '' AND exit_code = 1 AND outcome = 'fired' AND duration_ms = 300000 AND recorded_at = '2026-01-01 11:05Z'),
		(SELECT count(*) FROM guard_runs WHERE change = 'kan-1' AND worktree = '' AND exit_code = 0 AND outcome = 'clear' AND duration_ms = 120000),
		(SELECT count(*) FROM guard_runs WHERE change IS NULL),
		(SELECT count(*) FROM guard_runs),
		(SELECT count(*) FROM dispatches WHERE role = 'runner' AND agent_id = 'inline'),
		(SELECT count(*) FROM dispatches WHERE role = 'runner' AND dispatch_key = 'runner-1'),
		(SELECT count(*) FROM findings WHERE change_id = 900 AND dispatch_id IS NULL)`).
		Scan(&matched, &fired, &skipped, &unnamed, &total, &inline, &agent, &unlinked); err != nil {
		t.Fatal(err)
	}
	if matched != 2 || fired != 1 || skipped != 1 || unnamed != 2 || total != 6 || inline != 0 || agent != 1 || unlinked != 1 {
		t.Errorf("matched %d, fired %d, skipped %d, unnamed %d, total %d, inline rows %d, agent rows %d, unlinked findings %d; want 2 1 1 2 6 0 1 1",
			matched, fired, skipped, unnamed, total, inline, agent, unlinked)
	}
}
