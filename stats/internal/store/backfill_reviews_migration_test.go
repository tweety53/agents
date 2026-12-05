package store_test

import (
	"context"
	"os"
	"strings"
	"testing"
)

// TestMigration0138BackfillsUnrecordedReviews pins 0138: a review-panel
// agent no row of its change names gets a row from its stage-run buckets --
// panel-rerun for a re-review, panel-reviewer for a review, and, since keys
// were numbered per request, round 1 as panel-reviewer and a later round as
// panel-rerun -- on its bucket's model, its type's effort (else its one
// served effort), the request its description names as "request N" or "(rN)" (else none),
// at zero length with a JSON-null time split, with a -backfilled-<seq> key where its request's key is
// taken. A bare key from before per-request numbering, an agent with no
// effort, a mutation or merger slot, a non-panel agent, an agent a row of
// any change already names and one with a run still open get none, and a second run adds nothing.
func TestMigration0138BackfillsUnrecordedReviews(t *testing.T) {
	t.Parallel()
	_, pool := newRecordStore(t)
	ctx := context.Background()
	exec := func(sql string) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql); err != nil {
			t.Fatalf("exec %q: %v", sql, err)
		}
	}
	exec(`INSERT INTO projects (project_key, main_checkout_path) VALUES ('p', '/tmp/p')`)
	exec(`INSERT INTO changes (id, project_key, name, state, updated_at, updated_by) VALUES (900, 'p', 'kan-1', 'IMPLEMENTING', now(), 't')`)
	exec(`INSERT INTO stage_runs (id, change_id, harness, session_id, session_token, command, stage, attempt, started_at, ended_at, request_n, metrics) VALUES
		(801, 900, 'claude-code', 's1', 'cc-s1-main', '/flow-interactive', 'flow.verify', 1, '2026-12-04 10:00Z', '2026-12-04 10:30Z', 3, '{"dispatches": {
			"a01": {"description": "panel-1-primary request 2", "agent_type": "flow-medium", "model": "sonnet", "cost_usd": 0.5},
			"a02": {"description": "panel-2-primary re-review", "agent_type": "flow-low", "model": "opus"},
			"a03": {"description": "panel-1-primary review request 9", "agent_type": "general-purpose", "model": "opus", "signals": {"served_efforts": {"high": 4}}},
			"a04": {"description": "panel-1-primary review request 9", "agent_type": "flow-low", "model": "sonnet"},
			"a05": {"description": "panel-1-failure-modes", "agent_type": "general-purpose", "model": "opus"},
			"a06": {"description": "panel-1-mutation review", "agent_type": "flow-low", "model": "opus"},
			"a07": {"description": "operator-4 fix it", "agent_type": "flow-low", "model": "opus"},
			"a08": {"description": "panel-1-primary review", "agent_type": "flow-low", "model": "opus"},
			"a10": {"description": "panel-1-merger review", "agent_type": "flow-low", "model": "opus"},
			"a11": {"description": "panel-1-primary review", "agent_type": "flow-low", "model": "opus"},
			"a12": {"description": "panel-3-primary (r7)", "agent_type": "flow-low", "model": "opus"},
			"a13": {"description": "panel-2-failure-modes (r7)", "agent_type": "flow-high", "model": "opus"}}}'),
		(802, 900, 'claude-code', 's1', 'cc-s1-main', '/flow-interactive', 'flow.land', 1, '2026-12-04 11:00Z', '2026-12-04 11:20Z', 4, '{"dispatches": {
			"a01": {"description": "panel-1-primary request 2", "agent_type": "flow-medium", "model": "sonnet", "cost_usd": 0.25}}}'),
		(803, 900, 'claude-code', 's1', 'cc-s1-main', '/flow-interactive', 'flow.verify', 2, '2026-12-01 10:00Z', '2026-12-01 10:30Z', 1, '{"dispatches": {
			"a09": {"description": "panel-12-primary", "agent_type": "flow-low", "model": "opus"}}}'),
		(804, 900, 'claude-code', 's1', 'cc-s1-main', '/flow-interactive', 'flow.verify', 3, '2026-12-04 13:00Z', NULL, 5, '{"dispatches": {
			"a11": {"description": "panel-1-primary review", "agent_type": "flow-low", "model": "opus"}}}')`)
	exec(`INSERT INTO changes (id, project_key, name, state, updated_at, updated_by) VALUES (901, 'p', 'kan-2', 'IMPLEMENTING', now(), 't')`)
	exec(`INSERT INTO dispatches (change_id, seq, role, model, agent_id, dispatch_key, started_at, outcome) VALUES (901, 1, 'panel-rerun', 'opus', 'a12', 'panel-3-primary', '2026-12-04 10:00Z', 'completed')`)
	exec(`INSERT INTO dispatches (change_id, seq, role, model, agent_id, dispatch_key, session_token, request, started_at, ended_at, outcome, policy_role) VALUES
		(900, 1, 'panel-reviewer', 'opus', 'a08', 'panel-1-primary', 'cc-s1-main', 3, '2026-12-04 10:00Z', '2026-12-04 10:10Z', 'completed', 'panel-reviewer'),
		(900, 2, 'panel-reviewer', 'opus', 'a99', 'panel-1-primary', 'cc-s1-main', 9, '2026-12-04 12:00Z', '2026-12-04 12:10Z', 'completed', 'panel-reviewer')`)
	b, err := os.ReadFile("migrations/0138_backfill_unrecorded_reviews.sql")
	if err != nil {
		t.Fatal(err)
	}
	exec(string(b))
	exec(string(b))

	rows, err := pool.Query(ctx, `SELECT agent_id, role || ' ' || policy_role || ' ' || slot || ' ' || model || ' ' || effort || ' ' ||
		COALESCE(request::text, '-') || ' ' || dispatch_key || ' ' || session_token || ' ' || stage_run_id || ' ' ||
		to_char(started_at AT TIME ZONE 'UTC', 'HH24:MI') || '-' || to_char(ended_at AT TIME ZONE 'UTC', 'HH24:MI') || ' ' || outcome || ' ' || time_split::text
		FROM dispatches WHERE notes LIKE 'backfilled by 0138%' ORDER BY agent_id`)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for rows.Next() {
		var a, row string
		if err := rows.Scan(&a, &row); err != nil {
			t.Fatal(err)
		}
		got[a] = row
	}
	want := map[string]string{
		"a01": "panel-reviewer panel-reviewer primary sonnet medium 2 panel-1-primary cc-s1-main 801 10:00-10:00 completed null",
		"a02": "panel-rerun panel-rerun primary opus low - panel-2-primary cc-s1-main 801 10:00-10:00 completed null",
		"a03": "panel-reviewer panel-reviewer primary opus high 9 panel-1-primary-backfilled-",
		"a13": "panel-rerun panel-rerun failure-modes opus high 7 panel-2-failure-modes cc-s1-main 801 10:00-10:00 completed null",
		"a04": "panel-reviewer panel-reviewer primary sonnet low 9 panel-1-primary-backfilled-",
	}
	if len(got) != len(want) {
		t.Errorf("backfilled agents %v, want %d rows (a01..a04, a13)", got, len(want))
	}
	for a, w := range want {
		if !strings.HasPrefix(got[a], w) {
			t.Errorf("%s = %q, want prefix %q", a, got[a], w)
		}
	}
}
