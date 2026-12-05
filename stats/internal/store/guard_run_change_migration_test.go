package store_test

import (
	"context"
	"os"
	"testing"
)

// TestMigration0136ReplacesVerifierRows pins 0136: an inline verifier row
// that overlapped run-verify-list runs of its change's worktree -- in any
// project, a peer repository's included, never a change whose name only
// starts with it -- names its change on them; one that overlapped none is
// copied into guard_runs (skipped counts as clear, blocked as fired); an
// open one is dropped. A finding pointing at a deleted row loses the link.
// Every inline row is deleted, a real agent's verifier row becomes
// visual-verifier (a live check) or explorer, and a second run changes
// nothing.
func TestMigration0136ReplacesVerifierRows(t *testing.T) {
	t.Parallel()
	_, pool := newRecordStore(t)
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
		(9001, 900, 1, 'verifier', 'opus', 'inline', 'verify',   '2026-01-01 10:00Z', '2026-01-01 10:10Z', 'completed'),
		(9002, 900, 2, 'verifier', 'opus', 'inline', 'verify-2', '2026-01-01 11:00Z', '2026-01-01 11:05Z', 'blocked'),
		(9003, 900, 3, 'verifier', 'opus', 'inline', 'verify-3', '2026-01-01 12:00Z', NULL, NULL),
		(9004, 900, 4, 'verifier', 'opus', 'inline', 'verify-4', '2026-01-01 15:00Z', '2026-01-01 15:02Z', 'skipped'),
		(9005, 900, 5, 'verifier', 'opus', 'a1', 'operator-1-live-check', '2026-01-01 13:00Z', '2026-01-01 13:05Z', 'completed'),
		(9006, 900, 6, 'verifier', 'opus', 'a2', 'tooling-analysis-1', '2026-01-01 14:00Z', '2026-01-01 14:05Z', 'completed')`)
	exec(`INSERT INTO findings (change_id, dispatch_id, ref, round, slot, severity, note, status) VALUES (900, 9002, 'F1', 1, 'primary', 'Minor', 'x', 'open')`)
	exec(`INSERT INTO guard_runs (project_key, guard, worktree, exit_code, outcome, duration_ms, recorded_at) VALUES
		('p',    'run-verify-list', '/x/gymie-worktrees/kan-1',            0, 'clear', 540000, '2026-01-01 10:09:30Z'),
		('peer', 'run-verify-list', '/x/gymie-frontend-worktrees/kan-1/a', 0, 'clear', 540000, '2026-01-01 10:09:40Z'),
		('p',    'run-verify-list', '/x/gymie-worktrees/kan-1-b',          0, 'clear', 540000, '2026-01-01 10:09:30Z'),
		('p',    'run-verify-list', '/x/gymie-worktrees/kan-2',            0, 'clear', 540000, '2026-01-01 10:09:30Z')`)
	b, err := os.ReadFile("migrations/0136_guard_run_change_and_drop_verifier.sql")
	if err != nil {
		t.Fatal(err)
	}
	exec(string(b))
	exec(string(b))

	var matched, fired, skipped, unnamed, total, verifierRows, live, explorer, linked int
	if err := pool.QueryRow(ctx, `SELECT
		(SELECT count(*) FROM guard_runs WHERE change = 'kan-1' AND worktree LIKE '%-worktrees/kan-1%'),
		(SELECT count(*) FROM guard_runs WHERE change = 'kan-1' AND project_key = 'p' AND worktree = '' AND exit_code = 1 AND outcome = 'fired' AND duration_ms = 300000 AND recorded_at = '2026-01-01 11:05Z'),
		(SELECT count(*) FROM guard_runs WHERE change = 'kan-1' AND worktree = '' AND exit_code = 0 AND outcome = 'clear' AND duration_ms = 120000),
		(SELECT count(*) FROM guard_runs WHERE change IS NULL),
		(SELECT count(*) FROM guard_runs),
		(SELECT count(*) FROM dispatches WHERE role = 'verifier'),
		(SELECT count(*) FROM dispatches WHERE role = 'visual-verifier' AND dispatch_key = 'operator-1-live-check'),
		(SELECT count(*) FROM dispatches WHERE role = 'explorer' AND dispatch_key = 'tooling-analysis-1'),
		(SELECT count(*) FROM findings WHERE change_id = 900 AND dispatch_id IS NULL)`).
		Scan(&matched, &fired, &skipped, &unnamed, &total, &verifierRows, &live, &explorer, &linked); err != nil {
		t.Fatal(err)
	}
	if matched != 2 || fired != 1 || skipped != 1 || unnamed != 2 || total != 6 || verifierRows != 0 || live != 1 || explorer != 1 || linked != 1 {
		t.Errorf("matched %d, fired %d, skipped %d, unnamed %d, total %d, verifier rows %d, live %d, explorer %d, unlinked findings %d; want 2 1 1 2 6 0 1 1 1",
			matched, fired, skipped, unnamed, total, verifierRows, live, explorer, linked)
	}
	var class string
	if err := pool.QueryRow(ctx, `SELECT dispatch_class('runner') || ',' || dispatch_class('visual-verifier')`).Scan(&class); err != nil || class != "runner,visual-verifier" {
		t.Errorf("dispatch_class = %q (err %v), want each its own class", class, err)
	}
}
