package store_test

import (
	"context"
	"os"
	"testing"
)

// TestMigration0135RestoresWorkspaceGuardRuns: a run 0134 archived returns to
// guard_runs once over two runs of 0135.
func TestMigration0135RestoresWorkspaceGuardRuns(t *testing.T) {
	t.Parallel()
	_, pool := newRecordStore(t)
	ctx := context.Background()
	exec := func(sql string) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql); err != nil {
			t.Fatalf("exec %q: %v", sql, err)
		}
	}
	migration := func(name string) {
		t.Helper()
		b, err := os.ReadFile("migrations/" + name)
		if err != nil {
			t.Fatal(err)
		}
		exec(string(b))
	}
	exec(`INSERT INTO projects (project_key, main_checkout_path) VALUES ('p', '/tmp/p')`)
	exec(`INSERT INTO guard_runs (project_key, guard, worktree, exit_code, outcome, duration_ms, recorded_at)
		VALUES ('p', 'workspace', '/w', 0, 'clear', 7, now())`)
	migration("0134_drop_retired_workspace_guard_runs.sql")
	migration("0135_restore_workspace_guard_runs.sql")
	migration("0135_restore_workspace_guard_runs.sql")

	var live, archived int
	if err := pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM guard_runs WHERE guard = 'workspace'),
		(SELECT count(*) FROM archive_guard_runs WHERE guard = 'workspace')`).Scan(&live, &archived); err != nil {
		t.Fatal(err)
	}
	if live != 1 || archived != 0 {
		t.Errorf("guard_runs holds %d workspace rows and the archive %d, want 1 and 0", live, archived)
	}
}
