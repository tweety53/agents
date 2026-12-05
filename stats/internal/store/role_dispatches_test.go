package store_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/tweety53/agents/stats/internal/records"
	"github.com/tweety53/agents/stats/internal/store"
)

// TestRoleDispatchesReadsThePeriodsRows: every dispatch started in the
// period, of the asked project only, with its key, pair, span, cost and
// outcome -- a row with no cost carries none, never a 0.
func TestRoleDispatchesReadsThePeriodsRows(t *testing.T) {
	t.Parallel()
	st, _ := newRecordStore(t)
	ctx := context.Background()
	seedChange(t, st, "p", "kan-1")
	seedChange(t, st, "q", "kan-2")
	at := time.Date(2026, 8, 22, 9, 0, 0, 0, time.UTC)
	end := at.Add(10 * time.Minute)
	in := baseDispatch("implementer", "opus")
	in.Key, in.Effort, in.StartedAt, in.EndedAt, in.Outcome = "task-3-implementer", "low", at, &end, "completed"
	in.Metrics = json.RawMessage(`{"cost_usd": 1.5}`)
	if _, err := st.RecordDispatch(ctx, "p", "kan-1", in); err != nil {
		t.Fatal(err)
	}
	unpriced := baseDispatch("reviewer", "sonnet")
	unpriced.Key, unpriced.StartedAt = "panel-2-primary", at.Add(time.Hour)
	if _, err := st.RecordDispatch(ctx, "p", "kan-1", unpriced); err != nil {
		t.Fatal(err)
	}
	early := baseDispatch("planner", "opus")
	early.Key, early.StartedAt = "plan-1", at.Add(-30*24*time.Hour)
	if _, err := st.RecordDispatch(ctx, "p", "kan-1", early); err != nil {
		t.Fatal(err)
	}
	other := baseDispatch("explorer", "opus")
	other.Key = "explore-1"
	if _, err := st.RecordDispatch(ctx, "q", "kan-2", other); err != nil {
		t.Fatal(err)
	}
	p := "p"
	rows, err := st.RoleDispatches(ctx, store.Period{From: at.Add(-time.Hour), To: at.Add(2 * time.Hour)}, &p)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("rows = %+v, want the two in-period rows of p", rows)
	}
	r := rows[0]
	if r.Role != "implementer" || r.Key != "task-3-implementer" || r.Model != "opus" || r.Effort != "low" ||
		r.EndedAt == nil || !r.EndedAt.Equal(end) || r.CostUSD == nil || *r.CostUSD != 1.5 || r.Outcome != "completed" {
		t.Errorf("row 0 = %+v", r)
	}
	if rows[1].Key != "panel-2-primary" || rows[1].CostUSD != nil || rows[1].EndedAt != nil {
		t.Errorf("row 1 = %+v, want no cost and no end", rows[1])
	}
	all, err := st.RoleDispatches(ctx, store.Period{From: at.Add(-time.Hour), To: at.Add(2 * time.Hour)}, nil)
	if err != nil || len(all) != 3 {
		t.Fatalf("every project = %d rows, %v; want 3", len(all), err)
	}
}

// TestRoleDispatchesCountsHeadlessCalls: a guard run's headless model call
// reads back as one row of stored role "headless", its key the role it ran
// as, ending when the run was recorded; a run with none adds no row.
func TestRoleDispatchesCountsHeadlessCalls(t *testing.T) {
	t.Parallel()
	st, _ := newRecordStore(t)
	ctx := context.Background()
	seedChange(t, st, "p", "kan-1")
	at := time.Date(2026, 8, 22, 9, 0, 0, 0, time.UTC)
	usd := 0.05
	in := records.GuardRun{Guard: "plan-check", Worktree: "/w", Outcome: "clear", DurationMS: 4000, RecordedAt: at,
		Headless: &records.HeadlessCall{Role: "decider", Model: "opus", Effort: "low", CostUSD: &usd, DurationMS: 3000}}
	if _, err := st.RecordGuardRun(ctx, "p", in); err != nil {
		t.Fatal(err)
	}
	if _, err := st.RecordGuardRun(ctx, "p", records.GuardRun{Guard: "check-references", Worktree: "/w", Outcome: "clear", RecordedAt: at}); err != nil {
		t.Fatal(err)
	}
	p := "p"
	rows, err := st.RoleDispatches(ctx, store.Period{From: at.Add(-time.Hour), To: at.Add(time.Hour)}, &p)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatalf("rows = %+v, want the one headless call", rows)
	}
	r := rows[0]
	if r.Role != "headless" || r.Key != "decider" || r.Model != "opus" || r.Effort != "low" || r.CostUSD == nil || *r.CostUSD != usd ||
		r.EndedAt == nil || !r.EndedAt.Equal(at) || !r.StartedAt.Equal(at.Add(-3*time.Second)) || r.Outcome != "completed" {
		t.Errorf("row = %+v", r)
	}
}

// TestRoleDispatchesHidesABackfilledSpan: a row 0138, 0140 or 0141 backfilled
// at zero length has no known span, so it reads with no end and never weighs
// on a role's median; one 0142 gave its transcript's span reads its end.
func TestRoleDispatchesHidesABackfilledSpan(t *testing.T) {
	t.Parallel()
	st, pool := newRecordStore(t)
	ctx := context.Background()
	seedChange(t, st, "p", "kan-1")
	at := time.Date(2026, 8, 22, 9, 0, 0, 0, time.UTC)
	if _, err := pool.Exec(ctx, `INSERT INTO dispatches (change_id, seq, role, model, effort, agent_id, dispatch_key, started_at, ended_at, outcome, policy_role, time_split, notes)
		SELECT id, 1, 'panel-reviewer', 'opus', 'low', 'a1', 'panel-1-primary', $1::timestamptz, $1::timestamptz, 'completed', 'panel-reviewer', 'null'::jsonb,
			'backfilled by 0138 from stage run metrics.dispatches: panel-1-primary'
		FROM changes WHERE project_key = 'p' AND name = 'kan-1'
		UNION ALL
		SELECT id, 2, 'panel-rerun', 'opus', 'low', 'a2', 'panel-2-primary', $1::timestamptz, $1::timestamptz, 'completed', 'panel-rerun', 'null'::jsonb,
			'backfilled by 0140 from stage run metrics.dispatches: panel-2-primary re-review'
		FROM changes WHERE project_key = 'p' AND name = 'kan-1'
		UNION ALL
		SELECT id, 3, 'panel-rerun', 'opus', 'low', 'a3', 'panel-3-primary', $1::timestamptz, $1::timestamptz, 'completed', 'panel-rerun', 'null'::jsonb,
			'backfilled by 0141 from session transcripts: panel-3-primary'
		FROM changes WHERE project_key = 'p' AND name = 'kan-1'
		UNION ALL
		SELECT id, 4, 'panel-rerun', 'opus', 'low', 'a4', 'panel-4-primary', $1::timestamptz - interval '3 minutes', $1::timestamptz, 'completed', 'panel-rerun', 'null'::jsonb,
			'backfilled by 0141 from session transcripts: panel-4-primary'
		FROM changes WHERE project_key = 'p' AND name = 'kan-1'`, at); err != nil {
		t.Fatal(err)
	}
	p := "p"
	rows, err := st.RoleDispatches(ctx, store.Period{From: at.Add(-time.Hour), To: at.Add(time.Hour)}, &p)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 4 {
		t.Fatalf("rows = %+v, want all backfilled rows", rows)
	}
	for _, r := range rows {
		if r.Key == "panel-4-primary" {
			if r.EndedAt == nil || !r.EndedAt.Equal(at) {
				t.Errorf("%s row = %+v, want its end", r.Key, r)
			}
			continue
		}
		if r.EndedAt != nil || r.Outcome != "completed" {
			t.Errorf("%s row = %+v, want no end", r.Key, r)
		}
	}
}
