package store_test

import (
	"context"
	"os"
	"testing"
)

// TestMigration0142GivesBackfilledReviewsTheirSpans pins 0142: a listed
// agent's zero-length backfilled row takes its transcript's span; a retimed
// row, an unlisted agent and a row not backfilled keep theirs. An open stage
// run of an ended request closes as superseded at the request's end; one of
// an open request stays open. A second run changes nothing.
func TestMigration0142GivesBackfilledReviewsTheirSpans(t *testing.T) {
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
	exec(`INSERT INTO requests (change_id, n, title, received_at, ended_at, outcome) VALUES
		(900, 21, 'a', '2026-12-05 14:57Z', '2026-12-05 15:11:52Z', 'answered'),
		(900, 22, 'b', '2026-12-05 14:58Z', NULL, NULL)`)
	exec(`INSERT INTO stage_runs (id, change_id, harness, session_token, command, stage, attempt, started_at, request_n) VALUES
		(801, 900, 'claude-code', 'cc-s-main', '/flow-interactive', 'flow.plan', 1, '2026-12-05 14:57:20Z', 21),
		(802, 900, 'claude-code', 'cc-s-main', '/flow-interactive', 'flow.plan', 2, '2026-12-05 14:58Z', 22)`)
	exec(`INSERT INTO dispatches (change_id, seq, role, model, agent_id, dispatch_key, started_at, ended_at, outcome, policy_role, notes) VALUES
		(900, 1, 'panel-reviewer', 'opus', 'a3b9c1b05100c6136', 'k1', '2026-12-05 14:57:20Z', '2026-12-05 14:57:20Z', 'completed', 'panel-reviewer', 'backfilled by 0140 from stage run metrics.dispatches: k1'),
		(900, 2, 'panel-reviewer', 'opus', 'a99f67201f9b43361', 'k2', '2026-12-05 14:00Z', '2026-12-05 14:10Z', 'completed', 'panel-reviewer', 'backfilled by 0140 from stage run metrics.dispatches: k2'),
		(900, 3, 'panel-reviewer', 'opus', 'zzz', 'k3', '2026-12-05 14:57:20Z', '2026-12-05 14:57:20Z', 'completed', 'panel-reviewer', 'backfilled by 0140 from stage run metrics.dispatches: k3'),
		(900, 4, 'panel-reviewer', 'opus', 'aa89b25ef7a6763e8', 'k4', '2026-12-05 14:57:20Z', '2026-12-05 14:57:20Z', 'completed', 'panel-reviewer', 'recorded')`)
	b, err := os.ReadFile("migrations/0142_backfilled_review_spans.sql")
	if err != nil {
		t.Fatal(err)
	}
	exec(string(b))
	exec(string(b))

	const ts = `'YYYY-MM-DD HH24:MI:SS.MS'`
	check := func(q string, want map[string]string) {
		t.Helper()
		rows, err := pool.Query(ctx, q)
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]string{}
		for rows.Next() {
			var k, v string
			if err := rows.Scan(&k, &v); err != nil {
				t.Fatal(err)
			}
			got[k] = v
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		for k, w := range want {
			if got[k] != w {
				t.Errorf("%s = %q, want %q", k, got[k], w)
			}
		}
	}
	check(`SELECT agent_id, to_char(started_at AT TIME ZONE 'UTC', `+ts+`) || '-' || to_char(ended_at AT TIME ZONE 'UTC', `+ts+`)
		FROM dispatches WHERE change_id = 900`, map[string]string{
		"a3b9c1b05100c6136": "2026-12-05 15:24:15.772-2026-12-05 15:30:19.223",
		"a99f67201f9b43361": "2026-12-05 14:00:00.000-2026-12-05 14:10:00.000",
		"zzz":               "2026-12-05 14:57:20.000-2026-12-05 14:57:20.000",
		"aa89b25ef7a6763e8": "2026-12-05 14:57:20.000-2026-12-05 14:57:20.000",
	})
	check(`SELECT id::text, COALESCE(to_char(ended_at AT TIME ZONE 'UTC', `+ts+`), 'open') || ' ' || COALESCE(outcome, '')
		FROM stage_runs WHERE change_id = 900`, map[string]string{
		"801": "2026-12-05 15:11:52.000 superseded",
		"802": "open ",
	})
}
