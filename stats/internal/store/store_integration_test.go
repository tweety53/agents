//go:build integration

package store_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/tweety53/agents/stats/internal/modelpolicy"
	"github.com/tweety53/agents/stats/internal/records"
	"github.com/tweety53/agents/stats/internal/store"
)

// seedChange puts a minimal, valid change under projectKey/name.
func seedChange(t *testing.T, st *store.Store, projectKey, name string) {
	t.Helper()
	if err := st.PutChange(context.Background(), baseChange(projectKey, name)); err != nil {
		t.Fatalf("seed change %s/%s: %v", projectKey, name, err)
	}
}

// baseBeginInput is a minimal valid BeginStage input with a fixed start.
func baseBeginInput(projectKey, name, command, stage string) store.BeginStageInput {
	return store.BeginStageInput{
		ProjectKey: projectKey,
		ChangeName: name,
		Harness:    "claude-code",
		SessionID:  ptr("session-1"),
		Command:    command,
		Stage:      stage,
		StartedAt:  time.Date(2026, 8, 13, 10, 0, 0, 0, time.UTC),
	}
}

// openStage opens the stage run a change's dispatches need.
func openStage(t *testing.T, st *store.Store, projectKey, name string) {
	t.Helper()
	if _, err := st.BeginStage(context.Background(), baseBeginInput(projectKey, name, "/flow", "flow.implement")); err != nil {
		t.Fatalf("open stage for %s/%s: %v", projectKey, name, err)
	}
}

// runStage begins, merges metrics into, and ends a stage run in one call.
func runStage(t *testing.T, st *store.Store, in store.BeginStageInput, metrics json.RawMessage, endedAt time.Time, outcome string) store.StageRun {
	t.Helper()
	ctx := context.Background()

	run, err := st.BeginStage(ctx, in)
	if err != nil {
		t.Fatalf("BeginStage: %v", err)
	}
	if metrics != nil {
		if err := st.MergeMetrics(ctx, run.ID, metrics); err != nil {
			t.Fatalf("MergeMetrics: %v", err)
		}
	}
	if err := st.EndStage(ctx, run.ID, endedAt, outcome); err != nil {
		t.Fatalf("EndStage: %v", err)
	}
	got, err := st.GetStageRun(ctx, run.ID)
	if err != nil {
		t.Fatalf("GetStageRun: %v", err)
	}
	return got
}

// newRecordStore returns a freshly-migrated store together with a raw pool
// onto the same database, for the facts the typed API does not expose (a
// constraint name, a column the wire type reports differently).
func newRecordStore(t *testing.T) (*store.Store, *pgxpool.Pool) {
	t.Helper()

	dsn := newTestDatabase(t)
	ctx := context.Background()

	st, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(st.Close)
	if err := st.RunMigrations(ctx); err != nil {
		t.Fatalf("run migrations: %v", err)
	}

	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("connect raw pool: %v", err)
	}
	t.Cleanup(pool.Close)

	return st, pool
}

// baseDispatch is the minimal valid dispatch, of kind task: the NOT NULL columns and
// nothing else. Seq is left zero; RecordDispatch allocates it.
func baseDispatch(role, model string) records.Dispatch {
	return records.Dispatch{
		Kind:      "task",
		Role:      role,
		Model:     model,
		StartedAt: time.Date(2026, 8, 22, 9, 0, 0, 0, time.UTC),
	}
}

// baseFinding is the minimal valid finding: every NOT NULL column of the
// findings table.
func baseFinding(ref string, round int) records.Finding {
	return records.Finding{
		Ref:      ref,
		Round:    round,
		Slot:     "principles",
		Severity: "important",
		Note:     "the handler swallows the decode error",
		Status:   "open",
	}
}

// TestMigrationsAreIdempotent asserts that running the migration runner a
// second time against an already-migrated database is a no-op: no error,
// and the schema_migrations bookkeeping is not duplicated.
func TestMigrationsAreIdempotent(t *testing.T) {
	t.Parallel()
	st, pool := newRecordStore(t)

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	if err := st.RunMigrations(ctx); err != nil {
		t.Fatalf("second RunMigrations call: %v", err)
	}

	count, err := st.MigrationCount(ctx)
	if err != nil {
		t.Fatalf("count schema_migrations rows: %v", err)
	}
	want, err := store.EmbeddedMigrationCount()
	if err != nil {
		t.Fatalf("count embedded migration files: %v", err)
	}
	if count != want {
		t.Fatalf("schema_migrations has %d rows after two runs, want %d (one per embedded migration file)", count, want)
	}
	var unused bool
	if err := pool.QueryRow(ctx, `SELECT to_regclass('harvest_offsets_agent_id') IS NOT NULL`).Scan(&unused); err != nil || unused {
		t.Errorf("index harvest_offsets_agent_id exists = %v, err = %v, want it dropped", unused, err)
	}
}

// TestRecordsInsertAndQuery covers the records family's critical insert and
// query paths: per-change dispatch seq, key-idempotent replay, finding
// upsert, the deferred-Minor refusal, and RunRecord ordering. A new or
// changed records query adds a case here.
func TestRecordsInsertAndQuery(t *testing.T) {
	t.Parallel()
	st, pool := newRecordStore(t)
	ctx := context.Background()

	cases := []struct {
		name string
		run  func(t *testing.T, projectKey string)
	}{
		{"dispatch seq is allocated per change and fields round-trip", func(t *testing.T, projectKey string) {
			seedChange(t, st, projectKey, "kan-1")
			seedChange(t, st, projectKey, "kan-2")
			openStage(t, st, projectKey, "kan-1")
			openStage(t, st, projectKey, "kan-2")
			for i, role := range []string{"implementer", "reviewer"} {
				in := baseDispatch(role, "opus")
				in.Key = role // keyless rows share one NULL key
				got, err := st.RecordDispatch(ctx, projectKey, "kan-1", in)
				if err != nil || got.Seq != i+1 {
					t.Fatalf("dispatch %d: seq = %d, err = %v, want seq %d", i, got.Seq, err, i+1)
				}
			}
			other, err := st.RecordDispatch(ctx, projectKey, "kan-2", baseDispatch("implementer", "opus"))
			if err != nil || other.Seq != 1 {
				t.Fatalf("second change: seq = %d, err = %v, want 1 (seq is per change)", other.Seq, err)
			}

			in := baseDispatch("panel-fix", "unknown (agent-defined)")
			in.TaskID, in.Slot, in.CommitSHA, in.Outcome = "3.1", "principles", "abc1234", "completed"
			in.SessionToken = "mf-round-trip"
			round := 3
			in.Kind, in.Round, in.Part = "panel-fix", &round, "2"
			got, err := st.RecordDispatch(ctx, projectKey, "kan-1", in)
			if err != nil {
				t.Fatalf("RecordDispatch: %v", err)
			}
			if got.Seq != 3 || got.TaskID != in.TaskID || got.Slot != in.Slot || got.CommitSHA != in.CommitSHA ||
				got.Outcome != in.Outcome || got.SessionToken != in.SessionToken ||
				got.Model != in.Model || !got.StartedAt.Equal(in.StartedAt) ||
				got.Kind != in.Kind || got.Round == nil || *got.Round != round || got.Part != in.Part || got.Attempt != 1 {
				t.Errorf("RecordDispatch returned %+v, want every field of %+v round-tripped", got, in)
			}
		}},
		{"an agent's rows end, extend and reopen by its agent id", func(t *testing.T, projectKey string) {
			seedChange(t, st, projectKey, "kan-1")
			openStage(t, st, projectKey, "kan-1")
			n := time.Now().UnixNano()
			agentID := fmt.Sprintf("%08x-1111-4111-8111-%012x", uint32(n), uint64(n)&0xffffffffffff)
			claudeID := fmt.Sprintf("a%016x", uint64(n))
			for i, key := range []string{"explore-1", "explore-1-blocked", "explore-1-resume", "claude-1"} {
				in := baseDispatch("explorer", "gemini-4-neon")
				in.Key, in.SessionToken, in.AgentID = key, "ag-session", agentID
				if key == "claude-1" {
					in.AgentID = claudeID
				}
				in.StartedAt = in.StartedAt.Add(time.Duration(i) * 30 * time.Second)
				if _, err := st.RecordDispatch(ctx, projectKey, "kan-1", in); err != nil {
					t.Fatalf("RecordDispatch %s: %v", key, err)
				}
			}
			start := baseDispatch("", "").StartedAt
			if _, err := st.EndDispatch(ctx, projectKey, "kan-1", records.DispatchEnd{
				SessionToken: "ag-session", Key: "explore-1-blocked", Outcome: "blocked", CommitSHA: "abc1234", EndedAt: start.Add(2 * time.Minute),
			}); err != nil {
				t.Fatalf("hand end: %v", err)
			}
			ids, err := st.OpenAgentDispatchIDs(ctx, "", 1000)
			if err != nil || !slices.Contains(ids, agentID) || slices.Contains(ids, claudeID) {
				t.Fatalf("OpenAgentDispatchIDs = %v, %v, want %s and never the Claude id %s", ids, err, agentID, claudeID)
			}
			if ids, err := st.OpenAgentDispatchIDs(ctx, agentID, 1000); err != nil || slices.Contains(ids, agentID) {
				t.Fatalf("OpenAgentDispatchIDs after %s = %v, %v, want only later ids", agentID, ids, err)
			}
			if ended, err := st.EndAgentDispatch(ctx, agentID, start.Add(-time.Hour)); err != nil || ended {
				t.Fatalf("end before any start: ended = %v, err = %v, want false, nil", ended, err)
			}
			ends := func() []string {
				rows, err := pool.Query(ctx, `SELECT COALESCE(to_char(ended_at AT TIME ZONE 'UTC', 'HH24:MI:SS'), 'open') || ' ' || COALESCE(outcome, '-') || ' ' || COALESCE(commit_sha, '-') FROM dispatches WHERE agent_id = $1 ORDER BY started_at`, agentID)
				if err != nil {
					t.Fatalf("read rows: %v", err)
				}
				out, err := pgx.CollectRows(rows, pgx.RowTo[string])
				if err != nil {
					t.Fatalf("read rows: %v", err)
				}
				return out
			}
			blocked := "09:02:00 blocked abc1234"
			for _, step := range []struct {
				name string
				do   func() (bool, error)
				want []string
			}{
				// The resume row began 1 s before this end: no minimum window applies.
				{"end closes every open row", func() (bool, error) { return st.EndAgentDispatch(ctx, agentID, start.Add(61*time.Second)) }, []string{"09:01:01 completed -", blocked, "09:01:01 completed -"}},
				{"activity reopens the harvester's ends only", func() (bool, error) { return st.ReopenAgentDispatch(ctx, agentID, start.Add(10*time.Minute)) }, []string{"open - -", blocked, "open - -"}},
				{"a later end closes them again", func() (bool, error) { return st.EndAgentDispatch(ctx, agentID, start.Add(20*time.Minute)) }, []string{"09:20:00 completed -", blocked, "09:20:00 completed -"}},
				{"an earlier end never shortens them", func() (bool, error) { return st.EndAgentDispatch(ctx, agentID, start.Add(15*time.Minute)) }, []string{"09:20:00 completed -", blocked, "09:20:00 completed -"}},
				{"a later end extends them", func() (bool, error) { return st.EndAgentDispatch(ctx, agentID, start.Add(25*time.Minute)) }, []string{"09:25:00 completed -", blocked, "09:25:00 completed -"}},
			} {
				if _, err := step.do(); err != nil {
					t.Fatalf("%s: %v", step.name, err)
				}
				if got := ends(); !slices.Equal(got, step.want) {
					t.Fatalf("%s: rows = %v, want %v", step.name, got, step.want)
				}
			}
		}},
		{"a replayed dispatch key is one row", func(t *testing.T, projectKey string) {
			seedChange(t, st, projectKey, "kan-1")
			openStage(t, st, projectKey, "kan-1")
			in := baseDispatch("implementer", "opus")
			in.SessionToken, in.Key = "mf-replay", "task-6-implementer"
			first, err := st.RecordDispatch(ctx, projectKey, "kan-1", in)
			if err != nil {
				t.Fatalf("first RecordDispatch: %v", err)
			}
			replayed, err := st.RecordDispatch(ctx, projectKey, "kan-1", in)
			if err != nil {
				t.Fatalf("replayed RecordDispatch: %v", err)
			}
			if replayed.ID != first.ID || replayed.Seq != first.Seq {
				t.Errorf("replay produced %d/seq %d, want the original %d/seq %d", replayed.ID, replayed.Seq, first.ID, first.Seq)
			}
			if err := st.EndStage(ctx, *first.StageRunID, in.StartedAt.Add(time.Minute), "completed"); err != nil {
				t.Fatalf("EndStage: %v", err)
			}
			late, err := st.RecordDispatch(ctx, projectKey, "kan-1", in)
			if err != nil || late.ID != first.ID || late.StageRunID == nil || *late.StageRunID != *first.StageRunID {
				t.Fatalf("replay after its stage ended = %+v, err = %v, want the original row and link", late, err)
			}
			openStage(t, st, projectKey, "kan-1")
			requested := in
			requested.Key, requested.Request = "fix-1", ptr(2)
			own, err := st.RecordDispatch(ctx, projectKey, "kan-1", requested)
			if err != nil {
				t.Fatalf("begin of request 2: %v", err)
			}
			stop := in.StartedAt.Add(time.Minute)
			if _, err := st.EndDispatch(ctx, projectKey, "kan-1", records.DispatchEnd{SessionToken: in.SessionToken, Key: "fix-1", Outcome: "completed", EndedAt: stop}); err != nil {
				t.Fatalf("EndDispatch: %v", err)
			}
			requested.Request = nil
			if d, err := st.RecordDispatch(ctx, projectKey, "kan-1", requested); err != nil || d.ID != own.ID {
				t.Errorf("begin naming no request before the end = %+v, err = %v, want request 2's row", d, err)
			}
			requested.StartedAt = stop
			if d, err := st.RecordDispatch(ctx, projectKey, "kan-1", requested); err != nil || d.ID == own.ID || d.Request != nil || d.Attempt != 1 {
				t.Errorf("begin naming no request at the end = %+v, err = %v, want a new row of no request", d, err)
			}
			second := in
			second.Key = "task-7-implementer"
			if _, err := st.RecordDispatch(ctx, projectKey, "kan-1", second); err != nil {
				t.Fatalf("a different key: %v", err)
			}
			rec, err := st.RunRecord(ctx, projectKey, "kan-1")
			if err != nil || len(rec.Dispatches) != 4 {
				t.Fatalf("RunRecord: %d dispatches, err = %v, want 4", len(rec.Dispatches), err)
			}
		}},
		{"a begin at or after its key's end is the next attempt", func(t *testing.T, projectKey string) {
			seedChange(t, st, projectKey, "kan-1")
			openStage(t, st, projectKey, "kan-1")
			token := "t-" + projectKey // the stamps look rows up across changes
			start := baseDispatch("", "").StartedAt
			begin := func(key, agent string, at time.Time) (records.Dispatch, error) {
				in := baseDispatch("implementer", "opus")
				in.Key, in.SessionToken, in.SessionID, in.AgentID, in.StartedAt = key, token, "s-"+projectKey, agent, at
				return st.RecordDispatch(ctx, projectKey, "kan-1", in)
			}
			mustBegin := func(key, agent string, at time.Time, attempt int) records.Dispatch {
				t.Helper()
				d, err := begin(key, agent, at)
				if err != nil || d.Attempt != attempt {
					t.Fatalf("begin %s at %s = attempt %d, err = %v, want attempt %d", key, at, d.Attempt, err, attempt)
				}
				return d
			}
			end := func(key, agent, outcome string, at time.Time) records.Dispatch {
				t.Helper()
				d, err := st.EndDispatch(ctx, projectKey, "kan-1", records.DispatchEnd{SessionToken: token, Key: key, AgentID: agent, Outcome: outcome, EndedAt: at})
				if err != nil {
					t.Fatalf("end %s: %v", key, err)
				}
				return d
			}

			first := mustBegin("task-1", "a-one", start, 1)
			if d := mustBegin("task-1", "a-other", start.Add(time.Hour), 1); d.ID != first.ID || d.AgentID != "a-one" || !d.StartedAt.Equal(start) {
				t.Errorf("begin while open = %+v, want %+v unchanged", d, first)
			}
			if _, err := pool.Exec(ctx, `UPDATE dispatches SET metrics = '{"cost_usd": 1.5}' WHERE id = $1`, first.ID); err != nil {
				t.Fatalf("set the first attempt's cost: %v", err)
			}
			stop := start.Add(time.Minute)
			end("task-1", "a-one", "aborted", stop)
			if d := mustBegin("task-1", "", stop.Add(-time.Second), 1); d.ID != first.ID || d.EndedAt == nil || d.Outcome != "aborted" {
				t.Errorf("begin before the end = %+v, want the ended first attempt unchanged", d)
			}
			second := mustBegin("task-1", "", stop, 2)
			rec, err := st.RunRecord(ctx, projectKey, "kan-1")
			if err != nil || len(rec.Dispatches) != 2 {
				t.Fatalf("RunRecord: %d dispatches, err = %v, want 2", len(rec.Dispatches), err)
			}
			if got := rec.Dispatches[0]; got.ID != first.ID || got.AgentID != "a-one" || got.EndedAt == nil || !strings.Contains(string(got.Metrics), "1.5") {
				t.Errorf("first attempt after the restart = %+v, want its agent, end and cost kept", got)
			}

			if d := end("task-1", "a-one", "aborted", stop); d.ID != first.ID {
				t.Errorf("end naming the older agent closed attempt %d, want 1", d.Attempt)
			}
			if d := end("task-1", "", "completed", stop.Add(time.Minute)); d.ID != second.ID {
				t.Errorf("end naming no agent closed attempt %d, want 2", d.Attempt)
			}

			agentOf := func(id int64) string {
				t.Helper()
				var agent string
				if err := pool.QueryRow(ctx, `SELECT COALESCE(agent_id, '') FROM dispatches WHERE id = $1`, id).Scan(&agent); err != nil {
					t.Fatalf("read agent of %d: %v", id, err)
				}
				return agent
			}
			for name, stamp := range map[string]func(key, agent string) (bool, error){
				"session": func(key, agent string) (bool, error) {
					return st.StampSessionDispatchAgent(ctx, "s-"+projectKey, key, agent)
				},
				"loop": func(key, agent string) (bool, error) { return st.StampLoopDispatchAgent(ctx, key, agent) },
			} {
				key := name + "-" + projectKey
				one := mustBegin(key, "", start, 1)
				end(key, "", "aborted", stop)
				two := mustBegin(key, "", stop, 2)
				if ok, err := stamp(key, "a-"+name); err != nil || !ok || agentOf(two.ID) != "a-"+name {
					t.Errorf("%s stamp = %v, err = %v, agent of attempt 2 = %q, want it stamped", name, ok, err, agentOf(two.ID))
				}
				if ok, err := stamp(key, "a-late-"+name); err != nil || ok || agentOf(one.ID) != "" {
					t.Errorf("%s stamp with attempt 2 stamped = %v, err = %v, agent of attempt 1 = %q, want none", name, ok, err, agentOf(one.ID))
				}
			}

			for _, key := range []string{"fresh", "restarted"} {
				at, want := start, 1
				if key == "restarted" {
					mustBegin(key, "", start, 1)
					end(key, "", "completed", stop)
					at, want = stop, 2
				}
				var wg sync.WaitGroup
				got, errs := make([]records.Dispatch, 8), make([]error, 8)
				for i := range got {
					wg.Go(func() { got[i], errs[i] = begin(key, "", at) })
				}
				wg.Wait()
				for i, d := range got {
					if errs[i] != nil || d.ID != got[0].ID || d.Attempt != want {
						t.Errorf("%s: concurrent begin %d = row %d attempt %d, err = %v, want row %d attempt %d", key, i, d.ID, d.Attempt, errs[i], got[0].ID, want)
					}
				}
			}
		}},
		{"a dispatch links to an open stage run it may use, or is refused", func(t *testing.T, projectKey string) {
			type stage struct {
				name, token string
				request     *int
				ended       bool
			}
			for i, tc := range []struct {
				name    string
				stages  []stage // each starts a minute after the one before
				request *int
				want    string // "": refused
			}{
				{"its request's run over a later request-less one of its token", []stage{{name: "own", token: "t-a", request: ptr(2)}, {name: "none", token: "me"}}, ptr(2), "own"},
				{"a request-less run when its request has none", []stage{{name: "none", token: "t-a"}, {name: "other", token: "me", request: ptr(3)}}, ptr(2), "none"},
				{"refused when only another request's run is open", []stage{{name: "other", token: "me", request: ptr(3)}}, ptr(2), ""},
				{"any run without a request", []stage{{name: "other", token: "t-a", request: ptr(3)}}, nil, "other"},
				{"its token's run over a later one", []stage{{name: "mine", token: "me"}, {name: "later", token: "t-a"}}, nil, "mine"},
				{"the latest run of other tokens", []stage{{name: "earlier", token: "t-a"}, {name: "later", token: "t-b"}}, nil, "later"},
				{"refused when every run has ended", []stage{{name: "done", token: "me", ended: true}}, nil, ""},
				{"refused with no run", nil, nil, ""},
			} {
				change := fmt.Sprintf("kan-%d", i)
				seedChange(t, st, projectKey, change)
				begun := map[string]int64{}
				for j, sr := range tc.stages {
					in := baseBeginInput(projectKey, change, "/flow-interactive", sr.name)
					in.SessionToken, in.RequestN, in.StartedAt = &sr.token, sr.request, in.StartedAt.Add(time.Duration(j)*time.Minute)
					run, err := st.BeginStage(ctx, in)
					if err != nil {
						t.Fatalf("%s: BeginStage %s: %v", tc.name, sr.name, err)
					}
					if sr.ended {
						if err := st.EndStage(ctx, run.ID, in.StartedAt.Add(time.Hour*24*365), "completed"); err != nil {
							t.Fatalf("%s: EndStage: %v", tc.name, err)
						}
					}
					begun[sr.name] = run.ID
				}
				in := baseDispatch("panel-reviewer", "opus")
				in.Key, in.SessionToken, in.Request = "panel-1-primary", "me", tc.request
				got, err := st.RecordDispatch(ctx, projectKey, change, in)
				if tc.want == "" {
					if !errors.Is(err, store.ErrNoOpenStage) || !strings.Contains(err.Error(), "flow stage begin") || !strings.Contains(err.Error(), "-stage flow.review") {
						t.Errorf("%s: err = %v, want ErrNoOpenStage naming the stage begin of flow.review", tc.name, err)
					}
					if tc.request != nil && !strings.Contains(err.Error(), fmt.Sprintf("-command '/flow-interactive' -stage flow.review -request %d ", *tc.request)) {
						t.Errorf("%s: err = %v, want the /flow-interactive stage begin of request %d", tc.name, err, *tc.request)
					}
					continue
				}
				if err != nil || got.StageRunID == nil || *got.StageRunID != begun[tc.want] {
					t.Errorf("%s: linked to %v, err = %v, want %s of %v", tc.name, got.StageRunID, err, tc.want, begun)
				}
			}
			if _, err := st.RecordDispatch(ctx, projectKey, "kan-missing", baseDispatch("implementer", "opus")); !errors.Is(err, store.ErrChangeNotFound) {
				t.Errorf("unknown change: err = %v, want ErrChangeNotFound", err)
			}
		}},
		{"a finding ref upserts in place", func(t *testing.T, projectKey string) {
			seedChange(t, st, projectKey, "kan-1")
			_, created, err := st.UpsertFinding(ctx, projectKey, "kan-1", baseFinding("F1", 0))
			if err != nil || !created {
				t.Fatalf("first UpsertFinding: created = %v, err = %v, want created", created, err)
			}
			second := baseFinding("F1", 1)
			second.Note, second.Severity = "restated after the fix round", "minor"
			got, created, err := st.UpsertFinding(ctx, projectKey, "kan-1", second)
			if err != nil || created {
				t.Fatalf("second UpsertFinding: created = %v, err = %v, want updated", created, err)
			}
			if got.Note != second.Note || got.Severity != second.Severity || got.Round != second.Round {
				t.Errorf("UpsertFinding returned %+v, want %+v", got, second)
			}
			rec, err := st.RunRecord(ctx, projectKey, "kan-1")
			if err != nil || len(rec.Findings) != 1 || rec.Findings[0].Note != second.Note {
				t.Fatalf("RunRecord findings = %+v, err = %v, want one row with the second note", rec.Findings, err)
			}
		}},
		{"a finding with no dispatch seq links to the latest panel dispatch of its round and slot", func(t *testing.T, projectKey string) {
			seedChange(t, st, projectKey, "kan-1")
			openStage(t, st, projectKey, "kan-1")
			for _, d := range []struct {
				role, kind, slot, key, token string
				round                        int
				after                        time.Duration
			}{
				{"panel-reviewer", "panel", "primary+principles", "panel-2-primary+principles", "s1", 2, 0},
				{"panel-rerun", "panel", "principles", "panel-3-principles", "s1", 3, 0},
				{"panel-reviewer", "panel", "principles", "panel-4-principles", "s1", 4, time.Hour},
				{"panel-reviewer", "panel", "principles", "panel-4-principles", "s2", 4, 0},
				{"fixer", "panel-fix", "principles", "panel-fix-5", "s1", 5, 0},
			} {
				in := baseDispatch(d.role, "opus")
				in.Kind, in.Round, in.Slot, in.Key, in.SessionToken = d.kind, &d.round, d.slot, d.key, d.token
				in.StartedAt = in.StartedAt.Add(d.after)
				if _, err := st.RecordDispatch(ctx, projectKey, "kan-1", in); err != nil {
					t.Fatalf("RecordDispatch %s: %v", d.key, err)
				}
			}
			for _, tc := range []struct {
				ref   string
				round int
				want  string
			}{{"F1", 2, "1"}, {"F2", 3, "2"}, {"F3", 4, "3"}, {"F4", 5, "<nil>"}} {
				got, _, err := st.UpsertFinding(ctx, projectKey, "kan-1", baseFinding(tc.ref, tc.round))
				if err != nil {
					t.Fatalf("UpsertFinding %s: %v", tc.ref, err)
				}
				seq := "<nil>"
				if got.DispatchSeq != nil {
					seq = fmt.Sprint(*got.DispatchSeq)
				}
				if seq != tc.want {
					t.Errorf("%s round %d: dispatch seq = %s, want %s", tc.ref, tc.round, seq, tc.want)
				}
			}
			restated := baseFinding("F1", 9)
			restated.Status = "fixed"
			if got, _, err := st.UpsertFinding(ctx, projectKey, "kan-1", restated); err != nil || got.DispatchSeq == nil || *got.DispatchSeq != 1 {
				t.Errorf("restated F1 with no match: seq = %v, err = %v, want the link kept at 1", got.DispatchSeq, err)
			}
		}},
		{"a deferral beside a non-Minor severity is refused and leaves no row", func(t *testing.T, projectKey string) {
			seedChange(t, st, projectKey, "kan-1")
			bad := baseFinding("F1", 0)
			bad.Status = "deferred cosmetic dead-code removal only"
			if _, _, err := st.UpsertFinding(ctx, projectKey, "kan-1", bad); !errors.Is(err, store.ErrDeferredNotMinor) {
				t.Fatalf("deferred beside important: err = %v, want ErrDeferredNotMinor", err)
			}
			var landed int
			if err := pool.QueryRow(ctx,
				"SELECT count(*) FROM findings f JOIN changes c ON c.id = f.change_id WHERE c.project_key = $1",
				projectKey,
			).Scan(&landed); err != nil || landed != 0 {
				t.Fatalf("findings rows after the refusal = %d, err = %v, want 0", landed, err)
			}
			for i, sev := range []string{"Minor", "minor"} {
				ok := baseFinding(fmt.Sprintf("F%d", i+2), 0)
				ok.Severity, ok.Status = sev, "deferred cosmetic dead-code removal only"
				if _, _, err := st.UpsertFinding(ctx, projectKey, "kan-1", ok); err != nil {
					t.Fatalf("deferred beside %q: %v", sev, err)
				}
			}
		}},
		{"RunRecord orders by seq and natural ref, and tells unknown from empty", func(t *testing.T, projectKey string) {
			seedChange(t, st, projectKey, "kan-1")
			openStage(t, st, projectKey, "kan-1")
			for i, role := range []string{"implementer", "reviewer", "panel-fix"} {
				in := baseDispatch(role, "opus")
				in.Key = role
				in.StartedAt = in.StartedAt.Add(time.Duration(-i) * time.Hour)
				if _, err := st.RecordDispatch(ctx, projectKey, "kan-1", in); err != nil {
					t.Fatalf("RecordDispatch %s: %v", role, err)
				}
			}
			for _, ref := range []string{"F10", "F2", "F1"} {
				if _, _, err := st.UpsertFinding(ctx, projectKey, "kan-1", baseFinding(ref, 0)); err != nil {
					t.Fatalf("UpsertFinding %s: %v", ref, err)
				}
			}
			rec, err := st.RunRecord(ctx, projectKey, "kan-1")
			if err != nil {
				t.Fatalf("RunRecord: %v", err)
			}
			var seqs []int
			for _, d := range rec.Dispatches {
				seqs = append(seqs, d.Seq)
			}
			var refs []string
			for _, f := range rec.Findings {
				refs = append(refs, f.Ref)
			}
			if fmt.Sprint(seqs) != "[1 2 3]" || fmt.Sprint(refs) != "[F1 F2 F10]" {
				t.Errorf("seqs = %v, refs = %v, want [1 2 3] and [F1 F2 F10]", seqs, refs)
			}
			if _, err := st.RunRecord(ctx, projectKey, "kan-missing"); !errors.Is(err, store.ErrChangeNotFound) {
				t.Errorf("unknown change: err = %v, want ErrChangeNotFound", err)
			}
			seedChange(t, st, projectKey, "kan-empty")
			empty, err := st.RunRecord(ctx, projectKey, "kan-empty")
			if err != nil || len(empty.Dispatches) != 0 || len(empty.Findings) != 0 {
				t.Errorf("empty change: %+v, err = %v, want an empty record", empty, err)
			}
		}},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tc.run(t, fmt.Sprintf("proj-records-%d", i))
		})
	}
}

// TestStageRunLifecycle covers the stage-run family's critical paths: attempt
// allocation, session-token binding and supersede, metrics merge, end and
// re-end refusal, the repo-root foreign key, StageCompleted
// and request_n. Every instant is explicit. A new or changed stage-run write
// adds a case here.
func TestStageRunLifecycle(t *testing.T) {
	t.Parallel()
	st := newTestStore(t)
	ctx := context.Background()

	cases := []struct {
		name string
		run  func(t *testing.T, projectKey string)
	}{
		{"attempts count up per stage and an unknown change is not found", func(t *testing.T, projectKey string) {
			seedChange(t, st, projectKey, "kan-1")
			in := baseBeginInput(projectKey, "kan-1", "/flow", "SDD + TDD per task")
			first, err := st.BeginStage(ctx, in)
			if err != nil || first.Attempt != 1 {
				t.Fatalf("first BeginStage: attempt = %d, err = %v, want 1", first.Attempt, err)
			}
			second, err := st.BeginStage(ctx, in)
			if err != nil || second.Attempt != 2 || second.ID == first.ID {
				t.Fatalf("second BeginStage: %+v, err = %v, want attempt 2 on a new row", second, err)
			}
			other := in
			other.Stage = "review panel"
			third, err := st.BeginStage(ctx, other)
			if err != nil || third.Attempt != 1 {
				t.Fatalf("other stage: attempt = %d, err = %v, want its own series", third.Attempt, err)
			}
			_, err = st.BeginStage(ctx, baseBeginInput("no-such-project", "no-such-change", "/flow", "x"))
			if !errors.Is(err, store.ErrChangeNotFound) {
				t.Fatalf("unknown change: err = %v, want ErrChangeNotFound", err)
			}
		}},
		{"QueryStageRuns filters by each field, orders by start and pages", func(t *testing.T, projectKey string) {
			seedChange(t, st, projectKey, "kan-1")
			seedChange(t, st, projectKey, "kan-2")
			in1 := baseBeginInput(projectKey, "kan-1", "/flow", "a")
			in1.SessionID, in1.SessionToken, in1.RequestN = ptr("s1"), ptr("tok1"), ptr(3)
			in2 := baseBeginInput(projectKey, "kan-1", "/flow-fast", "b")
			in2.SessionID, in2.StartedAt = ptr("s2"), in1.StartedAt.Add(time.Hour)
			in3 := baseBeginInput(projectKey, "kan-2", "/flow", "a")
			in3.SessionID, in3.StartedAt = ptr("s1"), in1.StartedAt.Add(2*time.Hour)
			var ids []int64
			for _, in := range []store.BeginStageInput{in3, in1, in2} {
				run, err := st.BeginStage(ctx, in)
				if err != nil {
					t.Fatalf("BeginStage %s/%s: %v", in.ChangeName, in.Stage, err)
				}
				ids = append(ids, run.ID)
			}
			id3, id1, id2 := ids[0], ids[1], ids[2]
			if err := st.EndStage(ctx, id2, in2.StartedAt.Add(time.Minute), "completed"); err != nil {
				t.Fatalf("EndStage: %v", err)
			}

			for _, tc := range []struct {
				name string
				f    store.StageRunFilter
				want []int64
			}{
				{"no filter orders by start", store.StageRunFilter{ProjectKey: projectKey}, []int64{id1, id2, id3}},
				{"project", store.StageRunFilter{ProjectKey: "other-project"}, nil},
				{"change name", store.StageRunFilter{ProjectKey: projectKey, ChangeName: "kan-1"}, []int64{id1, id2}},
				{"command", store.StageRunFilter{ProjectKey: projectKey, Command: "/flow"}, []int64{id1, id3}},
				{"stage", store.StageRunFilter{ProjectKey: projectKey, Stage: "b"}, []int64{id2}},
				{"session id", store.StageRunFilter{ProjectKey: projectKey, SessionID: "s1"}, []int64{id1, id3}},
				{"session token", store.StageRunFilter{ProjectKey: projectKey, SessionToken: "tok1"}, []int64{id1}},
				{"request", store.StageRunFilter{ProjectKey: projectKey, RequestN: ptr(3)}, []int64{id1}},
				{"open only", store.StageRunFilter{ProjectKey: projectKey, OpenOnly: true}, []int64{id1, id3}},
				{"newest first", store.StageRunFilter{ProjectKey: projectKey, Newest: true}, []int64{id3, id2, id1}},
			} {
				got, total, err := st.QueryStageRuns(ctx, tc.f)
				if err != nil {
					t.Fatalf("%s: QueryStageRuns: %v", tc.name, err)
				}
				var gotIDs []int64
				for _, r := range got {
					gotIDs = append(gotIDs, r.ID)
				}
				if !slices.Equal(gotIDs, tc.want) || total != len(tc.want) {
					t.Errorf("%s: ids = %v total = %d, want %v", tc.name, gotIDs, total, tc.want)
				}
			}

			page, total, err := st.QueryStageRuns(ctx, store.StageRunFilter{ProjectKey: projectKey, Limit: 1, Offset: 1})
			if err != nil || total != 3 || len(page) != 1 || page[0].ID != id2 {
				t.Errorf("page = %v total = %d err = %v, want the second run and total 3", page, total, err)
			}
		}},
		{"QueryStageRuns with Limit 0 returns every row past a page", func(t *testing.T, projectKey string) {
			seedChange(t, st, projectKey, "kan-1")
			const rows = 201
			for i := range rows {
				if _, err := st.BeginStage(ctx, baseBeginInput(projectKey, "kan-1", "/flow", fmt.Sprintf("stage-%d", i))); err != nil {
					t.Fatalf("BeginStage %d: %v", i, err)
				}
			}
			got, total, err := st.QueryStageRuns(ctx, store.StageRunFilter{ProjectKey: projectKey, ChangeName: "kan-1", Limit: 0})
			if err != nil || total != rows || len(got) != rows {
				t.Fatalf("len = %d total = %d err = %v, want %d", len(got), total, err, rows)
			}
		}},
		{"RunFiles reads one change's tasks.md only", func(t *testing.T, projectKey string) {
			seedChange(t, st, projectKey, "kan-1")
			seedChange(t, st, projectKey, "kan-2")
			for _, f := range []struct{ change, path string }{{"kan-1", "tasks.md"}, {"kan-1", "reports.gymie.r.md"}, {"kan-1", "plan.md"}, {"kan-2", "tasks.md"}} {
				if err := st.SaveChangeFile(ctx, projectKey, f.change, f.path, f.change+" "+f.path); err != nil {
					t.Fatalf("SaveChangeFile %s %s: %v", f.change, f.path, err)
				}
			}
			got, err := st.RunFiles(ctx, projectKey, "kan-1")
			want := map[string]string{"tasks.md": "kan-1 tasks.md"}
			if err != nil || !maps.Equal(got, want) {
				t.Errorf("RunFiles = %v, %v, want %v", got, err, want)
			}
			if _, err := st.RunFiles(ctx, projectKey, "kan-404"); !errors.Is(err, store.ErrChangeNotFound) {
				t.Errorf("unknown change: err = %v, want ErrChangeNotFound", err)
			}
		}},
		{"a begin supersedes only an earlier open run of its own session and request", func(t *testing.T, projectKey string) {
			seedChange(t, st, projectKey, "kan-1")
			seedChange(t, st, projectKey, "kan-2")
			a := baseBeginInput(projectKey, "kan-1", "/flow-fast", "finish")
			a.SessionToken = ptr("mf-supersede")
			runA, err := st.BeginStage(ctx, a)
			if err != nil {
				t.Fatalf("BeginStage A: %v", err)
			}
			noToken := baseBeginInput(projectKey, "kan-1", "/flow", "unrelated")
			noToken.SessionID = ptr("session-unrelated")
			runN, err := st.BeginStage(ctx, noToken)
			if err != nil {
				t.Fatalf("BeginStage no token: %v", err)
			}
			b := baseBeginInput(projectKey, "kan-2", "/flow", "SDD + TDD per task")
			b.SessionToken = ptr("mf-supersede")
			b.StartedAt = a.StartedAt.Add(2 * time.Hour)
			runB, err := st.BeginStage(ctx, b)
			if err != nil {
				t.Fatalf("BeginStage B: %v", err)
			}
			gotA, err := st.GetStageRun(ctx, runA.ID)
			if err != nil || gotA.Outcome == nil || *gotA.Outcome != "superseded" || gotA.EndedAt == nil || !gotA.EndedAt.Equal(b.StartedAt) {
				t.Errorf("run A = %+v, err = %v, want superseded at B's start", gotA, err)
			}
			for _, id := range []int64{runB.ID, runN.ID} {
				got, err := st.GetStageRun(ctx, id)
				if err != nil || got.EndedAt != nil || got.Outcome != nil {
					t.Errorf("run %d = %+v, err = %v, want still open", id, got, err)
				}
			}
			earlier := baseBeginInput(projectKey, "kan-2", "/flow", "earlier")
			earlier.SessionToken = ptr("mf-supersede")
			earlier.StartedAt = a.StartedAt.Add(-time.Hour)
			if _, err := st.BeginStage(ctx, earlier); err != nil {
				t.Fatalf("BeginStage earlier: %v", err)
			}
			if got, err := st.GetStageRun(ctx, runB.ID); err != nil || got.Outcome != nil {
				t.Errorf("a begin that started earlier closed run B: %+v, err = %v", got, err)
			}
		}},
		{"concurrent begins keep attempts gapless and leave one open run per session", func(t *testing.T, projectKey string) {
			seedChange(t, st, projectKey, "kan-1")
			const writers = 8
			startedAt := time.Date(2026, 8, 16, 12, 0, 0, 0, time.UTC)
			attempts := make([]int, writers)
			ids := make([]int64, writers)
			errs := make([]error, writers)
			var wg, ready sync.WaitGroup
			ready.Add(writers)
			start := make(chan struct{})
			for i := range writers {
				wg.Add(1)
				go func() {
					defer wg.Done()
					ready.Done()
					<-start
					callCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
					defer cancel()
					in := baseBeginInput(projectKey, "kan-1", "/flow", "same-stage")
					in.SessionID, in.SessionToken = ptr(fmt.Sprintf("s-%d", i)), ptr("mf-concurrent")
					in.StartedAt = startedAt
					run, err := st.BeginStage(callCtx, in)
					errs[i], attempts[i], ids[i] = err, run.Attempt, run.ID
				}()
			}
			ready.Wait()
			close(start)
			wg.Wait()
			seen := map[int]bool{}
			open := 0
			for i := range writers {
				if errs[i] != nil {
					t.Fatalf("writer %d: %v", i, errs[i])
				}
				seen[attempts[i]] = true
				got, err := st.GetStageRun(ctx, ids[i])
				if err != nil {
					t.Fatalf("GetStageRun %d: %v", ids[i], err)
				}
				if got.EndedAt == nil {
					open++
				}
			}
			for n := 1; n <= writers; n++ {
				if !seen[n] {
					t.Errorf("attempts = %v, want exactly 1..%d with no gap or duplicate", attempts, writers)
					break
				}
			}
			if open != 1 {
				t.Errorf("open runs = %d, want 1 (one shared session token and start instant)", open)
			}
		}},
		{"metrics deep-merge, end records the outcome once, and unknown runs are not found", func(t *testing.T, projectKey string) {
			seedChange(t, st, projectKey, "kan-1")
			run, err := st.BeginStage(ctx, baseBeginInput(projectKey, "kan-1", "/flow", "SDD + TDD per task"))
			if err != nil {
				t.Fatalf("BeginStage: %v", err)
			}
			for _, patch := range []string{
				`{"tokens":{"main":{"input":100,"output":50}}}`,
				`{"duration_ms":4200}`,
				`{"tokens":{"sidechain":{"input":7},"main":{"input":150}}}`,
			} {
				if err := st.MergeMetrics(ctx, run.ID, json.RawMessage(patch)); err != nil {
					t.Fatalf("MergeMetrics %s: %v", patch, err)
				}
			}
			got, err := st.GetStageRun(ctx, run.ID)
			if err != nil {
				t.Fatalf("GetStageRun: %v", err)
			}
			var bag struct {
				DurationMs float64 `json:"duration_ms"`
				Tokens     struct {
					Main      struct{ Input, Output float64 } `json:"main"`
					Sidechain struct{ Input float64 }         `json:"sidechain"`
				} `json:"tokens"`
			}
			if err := json.Unmarshal(got.Metrics, &bag); err != nil {
				t.Fatalf("unmarshal metrics %s: %v", got.Metrics, err)
			}
			if bag.DurationMs != 4200 || bag.Tokens.Main.Input != 150 || bag.Tokens.Main.Output != 50 || bag.Tokens.Sidechain.Input != 7 {
				t.Errorf("metrics = %s, want a deep merge keeping every sibling, last write winning a shared key", got.Metrics)
			}
			if err := st.MergeMetrics(ctx, run.ID, nil); err == nil {
				t.Errorf("MergeMetrics(nil) succeeded, want a refusal")
			}
			if err := st.MergeMetrics(ctx, run.ID+1_000_000, json.RawMessage(`{}`)); !errors.Is(err, store.ErrStageRunNotFound) {
				t.Errorf("MergeMetrics(unknown): err = %v, want ErrStageRunNotFound", err)
			}

			firstEnd := run.StartedAt.Add(5 * time.Minute)
			if err := st.EndStage(ctx, run.ID, firstEnd, "completed"); err != nil {
				t.Fatalf("EndStage: %v", err)
			}
			err = st.EndStage(ctx, run.ID, run.StartedAt.Add(10*time.Minute), "superseded")
			if !errors.Is(err, store.ErrStageRunAlreadyClosed) {
				t.Fatalf("second EndStage: err = %v, want ErrStageRunAlreadyClosed", err)
			}
			got, err = st.GetStageRun(ctx, run.ID)
			if err != nil || got.EndedAt == nil || !got.EndedAt.Equal(firstEnd) || got.Outcome == nil || *got.Outcome != "completed" {
				t.Errorf("after the refused re-end: %+v, err = %v, want the first close untouched", got, err)
			}
			if err := st.EndStage(ctx, run.ID+1_000_000, firstEnd, "completed"); !errors.Is(err, store.ErrStageRunNotFound) {
				t.Errorf("EndStage(unknown): err = %v, want ErrStageRunNotFound", err)
			}
			done, err := st.StageCompleted(ctx, projectKey, "kan-1", "SDD + TDD per task")
			if err != nil || !done {
				t.Errorf("StageCompleted = %v, err = %v, want true", done, err)
			}
			if done, err := st.StageCompleted(ctx, projectKey, "kan-1", "other stage"); err != nil || done {
				t.Errorf("StageCompleted(other stage) = %v, err = %v, want false", done, err)
			}
		}},
		{"the board derives a change's repo roots from its worktrees keys", func(t *testing.T, projectKey string) {
			for name, worktrees := range map[string]json.RawMessage{
				"kan-two":   json.RawMessage(`{"/wt/b":null,"/wt/a":"` + strings.Repeat("a", 40) + `"}`),
				"kan-null":  json.RawMessage(`null`),
				"kan-empty": json.RawMessage(`{}`),
			} {
				c := baseChange(projectKey, name)
				c.Worktrees = worktrees
				if err := st.PutChange(ctx, c); err != nil {
					t.Fatalf("PutChange %s: %v", name, err)
				}
			}
			period := store.Period{From: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), To: time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)}
			rows, err := st.LiveStateBoard(ctx, period, &projectKey, nil)
			if err != nil {
				t.Fatalf("LiveStateBoard: %v", err)
			}
			main := "/Users/tweety53/Projects/" + projectKey
			want := map[string][]string{"kan-two": {"/wt/a", "/wt/b", main}, "kan-null": {main}, "kan-empty": {main}}
			if len(rows) != len(want) {
				t.Fatalf("LiveStateBoard = %d rows, want %d", len(rows), len(want))
			}
			for _, r := range rows {
				if !slices.Equal(r.RepoRoots, want[r.Name]) {
					t.Errorf("%s RepoRoots = %v, want %v", r.Name, r.RepoRoots, want[r.Name])
				}
			}
		}},
		{"a finished change serves no running subagent even when a dispatch row was never ended", func(t *testing.T, projectKey string) {
			c := baseChange(projectKey, "kan-done")
			c.State = store.StateFinished
			if err := st.PutChange(ctx, c); err != nil {
				t.Fatalf("PutChange: %v", err)
			}
			openStage(t, st, projectKey, "kan-done")
			d := baseDispatch("implementer", "sonnet")
			d.AgentID, d.Key = "a1", "task-33"
			if _, err := st.RecordDispatch(ctx, projectKey, "kan-done", d); err != nil {
				t.Fatalf("RecordDispatch: %v", err)
			}
			period := store.Period{From: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), To: time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)}
			rows, err := st.LiveStateBoard(ctx, period, &projectKey, nil)
			if err != nil || len(rows) != 1 {
				t.Fatalf("LiveStateBoard = %d rows, err = %v, want 1", len(rows), err)
			}
			if got := rows[0].Subagents; len(got) != 0 {
				t.Errorf("Subagents = %+v, want none for a FINISHED change", got)
			}
		}},
		{"the board lists a begun dispatch and drops an ended one even when its transcript has a record past the end", func(t *testing.T, projectKey string) {
			seedChange(t, st, projectKey, "kan-live")
			openStage(t, st, projectKey, "kan-live")
			start := time.Date(2026, 8, 22, 9, 0, 0, 0, time.UTC)
			ended := start.Add(5 * time.Minute)
			for _, d := range []records.Dispatch{
				{Kind: "task", Role: "implementer", Model: "sonnet", StartedAt: start, AgentID: "a1", Key: "task-1", EndedAt: &ended},
				{Kind: "task", Role: "implementer", Model: "sonnet", StartedAt: start, AgentID: "a2", Key: "task-2"},
			} {
				if _, err := st.RecordDispatch(ctx, projectKey, "kan-live", d); err != nil {
					t.Fatalf("RecordDispatch %s: %v", d.Key, err)
				}
			}
			// The ended agent's last transcript lines are read after its end mark.
			if _, err := st.CommitHarvestBatch(ctx, "/t/"+projectKey+"/subagents/agent-a1.jsonl", 0, false, 10, nil); err != nil {
				t.Fatalf("CommitHarvestBatch: %v", err)
			}
			period := store.Period{From: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), To: time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)}
			rows, err := st.LiveStateBoard(ctx, period, &projectKey, nil)
			if err != nil || len(rows) != 1 {
				t.Fatalf("LiveStateBoard = %d rows, err = %v, want 1", len(rows), err)
			}
			subs := rows[0].Subagents
			if len(subs) != 1 || subs[0].Key == nil || *subs[0].Key != "task-2" {
				t.Errorf("Subagents = %+v, want only the open task-2", subs)
			}
		}},
		{"request_n round-trips and stays null when absent", func(t *testing.T, projectKey string) {
			seedChange(t, st, projectKey, "kan-1")
			tagged := baseBeginInput(projectKey, "kan-1", "/flow-interactive", "flow.sdd-tdd")
			tagged.RequestN = ptr(4)
			run, err := st.BeginStage(ctx, tagged)
			if err != nil || run.RequestN == nil || *run.RequestN != 4 {
				t.Fatalf("BeginStage tagged: RequestN = %v, err = %v, want 4", run.RequestN, err)
			}
			got, err := st.GetStageRun(ctx, run.ID)
			if err != nil || got.RequestN == nil || *got.RequestN != 4 {
				t.Errorf("GetStageRun RequestN = %v, err = %v, want 4", got.RequestN, err)
			}
			plain, err := st.BeginStage(ctx, baseBeginInput(projectKey, "kan-1", "/flow-interactive", "flow.verify"))
			if err != nil || plain.RequestN != nil {
				t.Errorf("untagged RequestN = %v, err = %v, want nil", plain.RequestN, err)
			}
		}},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tc.run(t, fmt.Sprintf("proj-stageruns-%d", i))
		})
	}
}

// TestStatsAggregates covers the aggregate SQL: the half-open [from, to)
// period applied identically by every stage-run view, a change spanning two
// repositories counting as one row with summed cost, the change filter, and
// the arithmetic (token averages over measured runs, main/sidechain split,
// mean/median/p90). A new or changed aggregate adds a case here.
func TestStatsAggregates(t *testing.T) {
	t.Parallel()
	st := newTestStore(t)
	ctx := context.Background()
	june := store.Period{
		From: time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC),
		To:   time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC),
	}
	costed := func(t *testing.T, projectKey, change, stage string, startedAt time.Time, metrics string) {
		t.Helper()
		in := baseBeginInput(projectKey, change, "/flow", stage)
		in.SessionID = ptr(fmt.Sprintf("s-%s-%s-%d", change, stage, startedAt.UnixNano()))
		in.StartedAt = startedAt
		runStage(t, st, in, json.RawMessage(metrics), startedAt.Add(time.Minute), "completed")
	}

	cases := []struct {
		name string
		run  func(t *testing.T, projectKey string)
	}{
		{"the board serves a running subagent's typed columns and label", func(t *testing.T, projectKey string) {
			seedChange(t, st, projectKey, "kan-1")
			openStage(t, st, projectKey, "kan-1")
			start := time.Date(2026, 6, 5, 9, 0, 0, 0, time.UTC)
			ended := start.Add(time.Minute)
			for _, d := range []records.Dispatch{
				{Key: "panel-fix-2-1", Kind: "panel-fix", Round: ptr(2), Part: "1", Role: "fixer", Model: "opus", StartedAt: start, EndedAt: &ended},
				{Key: "panel-fix-2-1", Kind: "panel-fix", Round: ptr(2), Part: "1", Role: "fixer", Model: "opus", StartedAt: start.Add(2 * time.Minute)},
				{Key: "panel-2-primary", Kind: "panel", Round: ptr(2), Slot: "primary", Role: "panel-reviewer", Model: "opus", StartedAt: start.Add(3 * time.Minute)},
			} {
				if _, err := st.RecordDispatch(ctx, projectKey, "kan-1", d); err != nil {
					t.Fatalf("RecordDispatch %s: %v", d.Key, err)
				}
			}
			rows, err := st.LiveStateBoard(ctx, june, &projectKey, nil)
			if err != nil || len(rows) != 1 || len(rows[0].Subagents) != 2 {
				t.Fatalf("LiveStateBoard = %+v, err = %v, want one row with two subagents", rows, err)
			}
			fix, panel := rows[0].Subagents[0], rows[0].Subagents[1]
			if fix.Label != "Fixing code review findings, round 2 · 1, attempt 2" || fix.Kind != "panel-fix" || fix.Round == nil || *fix.Round != 2 || fix.Part != "1" || fix.Attempt != 2 || fix.Slot != "" {
				t.Errorf("fix subagent = %+v", fix)
			}
			if panel.Label != "Code review round 2: primary" || panel.Kind != "panel" || panel.Slot != "primary" || panel.Attempt != 1 {
				t.Errorf("panel subagent = %+v", panel)
			}
		}},
		{"the board gives each of several changes its own figures", func(t *testing.T, projectKey string) {
			at := time.Date(2026, 6, 10, 10, 0, 0, 0, time.UTC)
			for _, name := range []string{"kan-busy", "kan-panel", "kan-recent", "kan-bare"} {
				seedChange(t, st, projectKey, name)
			}
			costed(t, projectKey, "kan-busy", "flow.plan", at, `{"cost_usd":2}`)
			costed(t, projectKey, "kan-busy", "flow.implement", at.Add(time.Hour), `{"cost_usd":1.5}`)
			costed(t, projectKey, "kan-panel", "flow.review", at, `{"cost_usd":4}`)
			openStage(t, st, projectKey, "kan-busy")
			openStage(t, st, projectKey, "kan-panel")
			now := time.Now()
			for cost, age := range map[string]time.Duration{"1": 12 * time.Hour, "2": 3 * 24 * time.Hour, "4": 20 * 24 * time.Hour, "8": 40 * 24 * time.Hour} {
				costed(t, projectKey, "kan-recent", "flow.implement", now.Add(-age), `{"cost_usd":`+cost+`}`)
			}
			open := baseBeginInput(projectKey, "kan-recent", "/flow", "flow.review")
			open.StartedAt = now.Add(-time.Hour)
			if _, err := st.BeginStage(ctx, open); err != nil {
				t.Fatalf("BeginStage: %v", err)
			}
			record := func(change string, d records.Dispatch) {
				t.Helper()
				d.Model = "opus"
				if d.StartedAt.IsZero() {
					d.StartedAt = at
				}
				if ended := d.StartedAt.Add(time.Minute); d.Key != "task-2" {
					d.EndedAt = &ended
				}
				if _, err := st.RecordDispatch(ctx, projectKey, change, d); err != nil {
					t.Fatalf("RecordDispatch %s: %v", d.Key, err)
				}
			}
			record("kan-busy", records.Dispatch{Key: "task-1", Kind: "task", TaskID: "1", Role: "implementer", CommitSHA: strings.Repeat("a", 40)})
			record("kan-busy", records.Dispatch{Key: "task-2", Kind: "task", TaskID: "2", Role: "implementer"})
			record("kan-busy", records.Dispatch{Key: "recommit-1-1", Kind: "recommit", TaskID: "1", Round: ptr(1), Role: "fixer"})
			record("kan-busy", records.Dispatch{Key: "test-fix-1", Kind: "test-fix", Round: ptr(1), Role: "fixer"})
			record("kan-busy", records.Dispatch{Key: "visual-verify-2", Kind: "visual-verify", Round: ptr(2), Role: "visual-verifier"})
			record("kan-panel", records.Dispatch{Key: "panel-1-primary", Kind: "panel", Round: ptr(1), Slot: "primary", Role: "panel-reviewer"})
			record("kan-panel", records.Dispatch{Key: "panel-1-test-proof", Kind: "panel", Round: ptr(1), Slot: "test-proof", Role: "panel-reviewer"})
			record("kan-panel", records.Dispatch{Key: "panel-fix-1-1", Kind: "panel-fix", Round: ptr(1), Part: "1", Role: "fixer"})
			record("kan-panel", records.Dispatch{Key: "minor-fix-1", Kind: "minor-fix", Round: ptr(1), Role: "fixer"})
			record("kan-panel", records.Dispatch{Key: "panel-2-primary", Kind: "panel", Round: ptr(2), Slot: "primary", Role: "panel-rerun"})
			record("kan-panel", records.Dispatch{Key: "self-review-kan-panel-pass", Kind: "self-review", Role: "self-review-pass"})
			// Dispatches without a key, one begun before the open stage, count as no fix or review.
			record("kan-recent", records.Dispatch{Kind: "fix", Role: "fixer", SessionToken: "t-1", StartedAt: now.Add(-2 * time.Hour)})
			record("kan-recent", records.Dispatch{Kind: "fix", Role: "fixer", SessionToken: "t-2", StartedAt: now.Add(-30 * time.Minute)})
			record("kan-recent", records.Dispatch{Kind: "fix-review", Role: "panel-reviewer", SessionToken: "t-3", StartedAt: now.Add(-20 * time.Minute)})
			for ref, severity := range map[string]string{"F1": "critical", "F2": "minor", "F3": "minor"} {
				f := baseFinding(ref, 1)
				f.Severity = severity
				if _, _, err := st.UpsertFinding(ctx, projectKey, "kan-panel", f); err != nil {
					t.Fatalf("UpsertFinding: %v", err)
				}
			}

			rows, err := st.LiveStateBoard(ctx, june, &projectKey, nil)
			if err != nil {
				t.Fatalf("LiveStateBoard: %v", err)
			}
			got := map[string]string{}
			for _, r := range rows {
				done := "-"
				if r.DoneTasks != nil {
					done = fmt.Sprint(*r.DoneTasks)
				}
				got[r.Name] = fmt.Sprintf("runs %d cost %v %v/%v/%v open %v begun %d running %d done %s %v fixes %d reviewers %d self-review %d/%d panels %d/%d findings %d/%d/%d",
					r.RunCount, r.CostUsd, r.Cost24h, r.Cost7d, r.Cost30d, r.CurrentStage != nil, r.OpenStageDispatches, len(r.Subagents), done, r.CommittedTasks, r.FixRounds, r.ReviewerRuns,
					r.SelfReviewFixRounds, r.SelfReviewReviewerRuns, r.FullPanelRuns, r.PanelRuns, r.Critical, r.Important, r.Minor)
			}
			for name, want := range map[string]string{
				"kan-busy":   "runs 3 cost 3.5 0/0/0 open true begun 0 running 1 done 1 [1] fixes 2 reviewers 0 self-review 0/0 panels 0/0 findings 0/0/0",
				"kan-panel":  "runs 2 cost 4 0/0/0 open true begun 0 running 0 done - [] fixes 3 reviewers 3 self-review 0/0 panels 1/2 findings 1/0/2",
				"kan-recent": "runs 5 cost 15 1/3/7 open true begun 2 running 0 done - [] fixes 0 reviewers 0 self-review 0/0 panels 0/0 findings 0/0/0",
				"kan-bare":   "runs 0 cost 0 0/0/0 open false begun 0 running 0 done - [] fixes 0 reviewers 0 self-review 0/0 panels 0/0 findings 0/0/0",
			} {
				if got[name] != want {
					t.Errorf("%s = %s, want %s", name, got[name], want)
				}
			}
		}},
		{"a change named self-review-<name> adds nothing to <name>'s board row or trend cost", func(t *testing.T, projectKey string) {
			at := time.Date(2026, 6, 10, 10, 0, 0, 0, time.UTC)
			name := "kan-" + projectKey
			for change, cost := range map[string]string{name: "2", "self-review-" + name: "3"} {
				seedChange(t, st, projectKey, change)
				costed(t, projectKey, change, "flow.self-review", at, `{"cost_usd":`+cost+`}`)
				openStage(t, st, projectKey, change)
				d := records.Dispatch{Key: "self-review-" + change + "-review-1", Kind: "self-review", Part: "review", Role: "panel-reviewer", Model: "opus", StartedAt: at}
				if _, err := st.RecordDispatch(ctx, projectKey, change, d); err != nil {
					t.Fatalf("RecordDispatch: %v", err)
				}
				c := baseChange(projectKey, change)
				c.State = store.StateFinished
				if err := st.PutChange(ctx, c); err != nil {
					t.Fatalf("PutChange: %v", err)
				}
			}
			all := store.Period{From: time.Unix(0, 0), To: time.Now().Add(24 * time.Hour)}
			rows, err := st.LiveStateBoard(ctx, all, &projectKey, &name)
			if err != nil || len(rows) != 1 || rows[0].SelfReviewReviewerRuns != 1 {
				t.Errorf("LiveStateBoard = %+v, err = %v, want one row with its own reviewer run only", rows, err)
			}
			trend, err := st.TrendFinishedChanges(ctx, all)
			if err != nil {
				t.Fatalf("TrendFinishedChanges: %v", err)
			}
			var costs []float64
			for _, r := range trend {
				if r.ProjectKey == projectKey {
					costs = append(costs, r.CostUSD)
				}
			}
			slices.Sort(costs)
			if !slices.Equal(costs, []float64{2, 3}) {
				t.Errorf("trend costs = %v, want each change's own: 2 and 3", costs)
			}
		}},
		{"the period is half-open and the same in every stage-run view", func(t *testing.T, projectKey string) {
			seedChange(t, st, projectKey, "kan-1")
			boundary := june.To
			costed(t, projectKey, "kan-1", "SDD + TDD per task", boundary, `{"cost_usd":1.0}`)
			before := store.Period{From: boundary.Add(-time.Hour), To: boundary}
			at := store.Period{From: boundary, To: boundary.Add(time.Hour)}
			views := map[string]func(p store.Period) (int, error){
				"cost-per-change": func(p store.Period) (int, error) {
					rows, err := st.CostPerChange(ctx, p, &projectKey, nil)
					return len(rows), err
				},
				"stage-leaderboard": func(p store.Period) (int, error) {
					rows, err := st.StageLeaderboard(ctx, p, &projectKey)
					return len(rows), err
				},
				"weekly-costs": func(p store.Period) (int, error) {
					rows, err := st.WeeklyCosts(ctx, p, &projectKey)
					n := 0
					for _, r := range rows {
						if r.OverallUSD != nil && *r.OverallUSD > 0 {
							n++
						}
					}
					return n, err
				},
			}
			for name, count := range views {
				if n, err := count(before); err != nil || n != 0 {
					t.Errorf("%s over [T-1h, T): %d rows, err = %v, want 0 (a run starting at T is not < T)", name, n, err)
				}
				if n, err := count(at); err != nil || n == 0 {
					t.Errorf("%s over [T, T+1h): %d rows, err = %v, want the run starting at T", name, n, err)
				}
			}
			empty := store.Period{From: time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC), To: time.Date(2020, 2, 1, 0, 0, 0, 0, time.UTC)}
			if rows, err := st.CostPerChange(ctx, empty, &projectKey, nil); err != nil || len(rows) != 0 {
				t.Errorf("CostPerChange(empty period) = %d rows, err = %v, want none and no error", len(rows), err)
			}
		}},
		{"a two-repo change is one row with summed cost, and change alone filters", func(t *testing.T, projectKey string) {
			two := baseChange(projectKey, "kan-1")
			if err := st.PutChange(ctx, two); err != nil {
				t.Fatalf("PutChange: %v", err)
			}
			seedChange(t, st, projectKey, "kan-2")
			at := time.Date(2026, 6, 10, 10, 0, 0, 0, time.UTC)
			for i, repo := range []string{"/repos/a", "/repos/b"} {
				in := baseBeginInput(projectKey, "kan-1", "/flow", "SDD + TDD per task")
				in.RepoRoot = ptr(repo)
				in.SessionID = ptr(fmt.Sprintf("s-repo-%d", i))
				in.StartedAt = at.Add(time.Duration(i) * 2 * time.Minute)
				runStage(t, st, in, json.RawMessage(fmt.Sprintf(`{"cost_usd":%d.0}`, i+2)), in.StartedAt.Add(time.Minute), "completed")
			}
			costed(t, projectKey, "kan-2", "SDD + TDD per task", at, `{"cost_usd":9}`)

			rows, err := st.CostPerChange(ctx, june, &projectKey, nil)
			if err != nil || len(rows) != 2 {
				t.Fatalf("CostPerChange = %d rows, err = %v, want one per change", len(rows), err)
			}
			rows, err = st.CostPerChange(ctx, june, &projectKey, ptr("kan-1"))
			if err != nil || len(rows) != 1 {
				t.Fatalf("CostPerChange(change=kan-1) = %d rows, err = %v, want 1 (two repos are one row)", len(rows), err)
			}
			if rows[0].ChangeName != "kan-1" || rows[0].RunCount != 2 || rows[0].TotalCostUSD == nil || *rows[0].TotalCostUSD != 5.0 {
				t.Errorf("row = %+v, want kan-1 with RunCount 2 and TotalCostUSD 5.0 (2.0 + 3.0)", rows[0])
			}
		}},
		{"token averages skip unmeasured runs and main stays apart from sidechain", func(t *testing.T, projectKey string) {
			seedChange(t, st, projectKey, "kan-1")
			at := time.Date(2026, 6, 10, 0, 0, 0, 0, time.UTC)
			costed(t, projectKey, "kan-1", "measured-a", at, `{"tokens":{"main":{"input":100}}}`)
			costed(t, projectKey, "kan-1", "measured-a", at.Add(time.Hour), `{"tokens":{"main":{"input":300}}}`)
			costed(t, projectKey, "kan-1", "measured-a", at.Add(2*time.Hour), `{"tokens_available":false}`)
			costed(t, projectKey, "kan-1", "split", at, `{"tokens":{"main":{"input":1000},"sidechain":{"input":4000}}}`)
			rows, err := st.CostPerChange(ctx, june, &projectKey, nil)
			if err != nil || len(rows) != 2 {
				t.Fatalf("CostPerChange = %d rows, err = %v, want 2 stages", len(rows), err)
			}
			row, split := rows[0], rows[1]
			if row.Stage != "measured-a" {
				row, split = split, row
			}
			if row.RunCount != 3 || row.MeasuredRuns != 2 {
				t.Errorf("RunCount/MeasuredRuns = %d/%d, want 3/2", row.RunCount, row.MeasuredRuns)
			}
			if row.MeanTokensInput == nil || *row.MeanTokensInput != 200 {
				t.Errorf("MeanTokensInput = %v, want 200 (over the two measured runs only)", row.MeanTokensInput)
			}
			if row.TotalTokensInput == nil || *row.TotalTokensInput != 400 {
				t.Errorf("TotalTokensInput = %v, want 400", row.TotalTokensInput)
			}
			if split.MainTokens == nil || *split.MainTokens != 1000 || split.SidechainTokens == nil || *split.SidechainTokens != 4000 {
				t.Errorf("Main/Sidechain = %v/%v, want 1000/4000", split.MainTokens, split.SidechainTokens)
			}
		}},
		{"the leaderboard computes mean, median and p90 over the costed runs", func(t *testing.T, projectKey string) {
			seedChange(t, st, projectKey, "kan-1")
			for i, cost := range []int{10, 20, 30, 40, 50} {
				costed(t, projectKey, "kan-1", "SDD + TDD per task", time.Date(2026, 6, 10, i, 0, 0, 0, time.UTC), fmt.Sprintf(`{"cost_usd":%d}`, cost))
			}
			rows, err := st.StageLeaderboard(ctx, june, &projectKey)
			if err != nil || len(rows) != 1 {
				t.Fatalf("StageLeaderboard = %d rows, err = %v, want 1", len(rows), err)
			}
			got := rows[0]
			const eps = 1e-9
			for name, pair := range map[string][2]float64{
				"mean": {got.MeanCostUSD, 30}, "median": {got.MedianCostUSD, 30},
				"p90": {got.P90CostUSD, 46}, "total": {got.TotalCostUSD, 150},
			} {
				if d := pair[0] - pair[1]; d > eps || d < -eps {
					t.Errorf("%s = %v, want %v", name, pair[0], pair[1])
				}
			}
			if got.RunCount != 5 {
				t.Errorf("RunCount = %d, want 5", got.RunCount)
			}
		}},
		{"visual fix rounds are a change's distinct visual checks after the first", func(t *testing.T, projectKey string) {
			at := time.Date(2026, 6, 10, 0, 0, 0, 0, time.UTC)
			for change, keys := range map[string][]records.Dispatch{
				"kan-unchecked": {{Key: "task-1", Kind: "task", TaskID: "1", Role: "implementer"}},
				"kan-once":      {{Key: "visual-verify-1", Kind: "visual-verify", Round: ptr(1), Role: "visual-verifier"}},
				"kan-batched": {
					{Key: "visual-verify-1-1of2", Kind: "visual-verify", Round: ptr(1), Part: "1of2", Role: "visual-verifier"},
					{Key: "visual-verify-1-2of2", Kind: "visual-verify", Round: ptr(1), Part: "2of2", Role: "visual-verifier"},
				},
				"kan-twice": {
					{Key: "visual-verify-1", Kind: "visual-verify", Round: ptr(1), Role: "visual-verifier"},
					{Key: "visual-verify-2", Kind: "visual-verify", Round: ptr(2), Role: "visual-verifier"},
				},
			} {
				seedChange(t, st, projectKey, change)
				openStage(t, st, projectKey, change)
				for _, d := range keys {
					d.Model, d.StartedAt = "opus", at
					if _, err := st.RecordDispatch(ctx, projectKey, change, d); err != nil {
						t.Fatalf("RecordDispatch %s %s: %v", change, d.Key, err)
					}
				}
			}
			got, err := st.ReviewDynamics(ctx, june, &projectKey, "")
			if err != nil {
				t.Fatalf("ReviewDynamics: %v", err)
			}
			var vv []string
			for _, p := range got.Series {
				if strings.HasPrefix(p.Metric, "vv-") {
					vv = append(vv, fmt.Sprintf("%s %s %.2f of %d", p.Metric, p.Series, p.Value, p.Basis))
				}
			}
			want := []string{"vv-first-pass first-pass 0.67 of 3", "vv-rounds max 1.00 of 3", "vv-rounds mean 0.33 of 3"}
			if !slices.Equal(vv, want) {
				t.Errorf("visual series = %q, want %q", vv, want)
			}
			if share := got.Summary.VVFirstPassShare; share == nil || *share != 2.0/3 {
				t.Errorf("VVFirstPassShare = %v, want 2/3", share)
			}
		}},
		{"reviewers rows a current and a retired slot no decision names, with cost and findings, never an invented slot", func(t *testing.T, projectKey string) {
			seedChange(t, st, projectKey, "kan-1")
			openStage(t, st, projectKey, "kan-1")
			at := time.Date(2026, 6, 10, 0, 0, 0, 0, time.UTC)
			agent := map[string]string{"primary": "a0000000000000001", "test-proof": "a0000000000000002", "mutation": "a0000000000000003", "invented": "a0000000000000004"}
			for slot, id := range agent {
				in := baseDispatch("panel-reviewer", "opus")
				in.Kind, in.Round = "panel", new(int)
				in.Slot, in.Key, in.SessionToken, in.AgentID, in.StartedAt = slot, "panel-0-"+slot, "mf-reviewers", id, at
				if _, err := st.RecordDispatch(ctx, projectKey, "kan-1", in); err != nil {
					t.Fatalf("RecordDispatch %s: %v", slot, err)
				}
			}
			f := baseFinding("F1", 0)
			f.Slot = "test-proof"
			if _, _, err := st.UpsertFinding(ctx, projectKey, "kan-1", f); err != nil {
				t.Fatalf("UpsertFinding: %v", err)
			}
			costed(t, projectKey, "kan-1", "flow.review", at, fmt.Sprintf(`{"dispatches":{%q:{"cost_usd":3},%q:{"cost_usd":2},%q:{"cost_usd":1}}}`,
				agent["primary"], agent["test-proof"], agent["mutation"]))
			rows, err := st.Reviewers(ctx, june, &projectKey, store.KindInitial)
			if err != nil {
				t.Fatalf("Reviewers: %v", err)
			}
			var got []string
			for _, r := range rows {
				if r.Description == "" {
					t.Errorf("%s has no description", r.Slot)
				}
				got = append(got, fmt.Sprintf("%s $%.0f %d/%d priced, %d important", r.Slot, r.CostUSD, r.PricedDispatches, r.Dispatches, r.Important))
			}
			want := []string{"mutation $1 1/1 priced, 0 important", "primary $3 1/1 priced, 0 important", "test-proof $2 1/1 priced, 1 important"}
			if !slices.Equal(got, want) {
				t.Errorf("Reviewers = %q, want %q", got, want)
			}
			projects, err := st.ReviewerProjects(ctx, june)
			if err != nil || !slices.Contains(projects, store.ProjectDispatches{ProjectKey: projectKey, Dispatches: 3}) {
				t.Errorf("ReviewerProjects = %+v, err = %v, want %s with 3", projects, err, projectKey)
			}
		}},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tc.run(t, fmt.Sprintf("proj-aggregates-%d", i))
		})
	}
}

// ptr returns a pointer to v.
func ptr[T any](v T) *T { return &v }

// baseChange returns a fully-populated Change for a fresh project/name pair,
// so every test starts from a record with every field set.
func baseChange(projectKey, name string) store.Change {
	return store.Change{
		ProjectKey:       projectKey,
		MainCheckoutPath: "/Users/tweety53/Projects/" + projectKey,
		Name:             name,
		State:            store.StateStarted,
		Branch:           ptr("kan-16-flow-stats-app"),
		Worktrees:        json.RawMessage(`{"do":"/tmp/wt-do"}`),
		JiraIssue:        ptr("KAN-16"),
		PRURL:            ptr("https://github.com/example/agents/pull/1"),
		UpdatedAt:        time.Date(2026, 8, 13, 12, 0, 0, 0, time.UTC),
		UpdatedBy:        "flow-do",
	}
}

// TestChangeStateUpsert covers PutChange's state rules: withdrawn only when
// finished, no state regression, no out-of-order or identical same-state
// rewrite, a later write applies, and a withdrawn change restarts. A new
// PutChange refusal adds a case here.
func TestChangeStateUpsert(t *testing.T) {
	t.Parallel()
	st := newTestStore(t)
	ctx := context.Background()

	t.Run("ListChanges and FindChangesByName order by project then name", func(t *testing.T) {
		for _, c := range [][2]string{{"proj-b", "shared-list"}, {"proj-a", "shared-list"}, {"proj-a", "only-list"}} {
			seedChange(t, st, c[0], c[1])
		}
		all, err := st.ListChanges(ctx)
		if err != nil {
			t.Fatalf("ListChanges: %v", err)
		}
		var keys []string
		for _, c := range all {
			if strings.HasSuffix(c.Name, "-list") {
				keys = append(keys, c.ProjectKey+"/"+c.Name)
			}
		}
		if want := []string{"proj-a/only-list", "proj-a/shared-list", "proj-b/shared-list"}; !slices.Equal(keys, want) {
			t.Errorf("ListChanges = %v, want %v", keys, want)
		}
		named, err := st.FindChangesByName(ctx, "shared-list")
		if err != nil || len(named) != 2 || named[0].ProjectKey != "proj-a" || named[1].ProjectKey != "proj-b" {
			t.Errorf("FindChangesByName = %+v, err = %v, want proj-a then proj-b", named, err)
		}
	})

	t.Run("withdrawn outside finished is refused and writes nothing", func(t *testing.T) {
		c := baseChange("agents", "withdraw-refused")
		c.Withdrawn = true
		err := st.PutChange(ctx, c)
		if !errors.Is(err, store.ErrInvalidState) {
			t.Fatalf("err = %v, want ErrInvalidState", err)
		}
		if !strings.Contains(err.Error(), "STARTED") {
			t.Errorf("refusal %q does not name the actual state", err)
		}
		if _, getErr := st.GetChange(ctx, c.ProjectKey, c.Name); !errors.Is(getErr, store.ErrChangeNotFound) {
			t.Fatalf("GetChange after refusal err = %v, want ErrChangeNotFound", getErr)
		}
	})

	t.Run("a state regression is refused whatever the timestamp", func(t *testing.T) {
		c := baseChange("agents", "monotonic")
		c.State = store.StateFinished
		if err := st.PutChange(ctx, c); err != nil {
			t.Fatalf("PutChange(FINISHED): %v", err)
		}
		regressed := c
		regressed.State = store.StateInProgress
		regressed.UpdatedAt = c.UpdatedAt.Add(time.Hour)
		if err := st.PutChange(ctx, regressed); !errors.Is(err, store.ErrMonotonicViolation) {
			t.Fatalf("err = %v, want ErrMonotonicViolation", err)
		}
		got, err := st.GetChange(ctx, c.ProjectKey, c.Name)
		if err != nil || got.State != store.StateFinished {
			t.Fatalf("stored = %+v, %v, want FINISHED unchanged", got, err)
		}
	})

	t.Run("same-state writes apply only when strictly later", func(t *testing.T) {
		c := baseChange("agents", "same-state")
		c.State = store.StateInProgress
		c.UpdatedBy = "newer-writer"
		if err := st.PutChange(ctx, c); err != nil {
			t.Fatalf("PutChange(first): %v", err)
		}

		older := c
		older.UpdatedAt = c.UpdatedAt.Add(-time.Hour)
		older.UpdatedBy = "older-writer"
		if err := st.PutChange(ctx, older); !errors.Is(err, store.ErrMonotonicViolation) {
			t.Fatalf("older write err = %v, want ErrMonotonicViolation", err)
		}
		if err := st.PutChange(ctx, c); !errors.Is(err, store.ErrMonotonicViolation) {
			t.Fatalf("identical retry err = %v, want ErrMonotonicViolation", err)
		}
		got, err := st.GetChange(ctx, c.ProjectKey, c.Name)
		if err != nil || got.UpdatedBy != "newer-writer" || !got.UpdatedAt.Equal(c.UpdatedAt) {
			t.Fatalf("stored = %+v, %v, want the first write unchanged", got, err)
		}

		later := c
		later.UpdatedAt = c.UpdatedAt.Add(time.Hour)
		later.UpdatedBy = "later-writer"
		if err := st.PutChange(ctx, later); err != nil {
			t.Fatalf("later write: %v", err)
		}
		got, err = st.GetChange(ctx, c.ProjectKey, c.Name)
		if err != nil || got.UpdatedBy != "later-writer" {
			t.Fatalf("stored = %+v, %v, want the later write", got, err)
		}
	})

	t.Run("a withdrawn change restarts on a later STARTED write", func(t *testing.T) {
		c := baseChange("agents", "restart")
		c.State = store.StateFinished
		c.Withdrawn = true
		if err := st.PutChange(ctx, c); err != nil {
			t.Fatalf("PutChange(withdrawn): %v", err)
		}
		got, err := st.GetChange(ctx, c.ProjectKey, c.Name)
		if err != nil || !got.Withdrawn {
			t.Fatalf("stored = %+v, %v, want withdrawn", got, err)
		}

		restart := baseChange("agents", "restart")
		restart.UpdatedAt = c.UpdatedAt.Add(time.Hour)
		if err := st.PutChange(ctx, restart); err != nil {
			t.Fatalf("restart write: %v", err)
		}
		got, err = st.GetChange(ctx, c.ProjectKey, c.Name)
		if err != nil || got.Withdrawn || got.State != store.StateStarted {
			t.Fatalf("stored = %+v, %v, want STARTED and not withdrawn", got, err)
		}
	})
}

// TestRequestLifecycle covers BeginRequest, EndRequest and the repair
// writes: the upsert keeps what an omitted field omits, an end carries the
// shas its outcome needs, an ended request refuses changes, and the list
// derives state. A new request refusal adds a case here.
func TestRequestLifecycle(t *testing.T) {
	t.Parallel()
	st, pool := newRecordStore(t)
	ctx := context.Background()
	const project, change = "proj-requests", "kan-1061"
	seedChange(t, st, project, change)

	begin := func(n int, title, reason string) (records.Request, error) {
		return st.BeginRequest(ctx, project, change, records.RequestBegin{N: n, Title: title, BrainstormReason: reason})
	}

	t.Run("begin upserts and keeps omitted fields", func(t *testing.T) {
		first, err := begin(1, "a", "")
		if err != nil || first.ReceivedAt.IsZero() || first.State != "queued" {
			t.Fatalf("first begin = %+v, %v, want a stamped queued row", first, err)
		}
		second, err := begin(1, "", "r")
		if err != nil || second.Title != "a" || second.BrainstormReason != "r" || !second.ReceivedAt.Equal(first.ReceivedAt) {
			t.Fatalf("reason-only begin = %+v, %v, want title a, reason r, first receipt", second, err)
		}
		third, err := begin(1, "b", "")
		if err != nil || third.Title != "b" || third.BrainstormReason != "r" {
			t.Fatalf("retitle begin = %+v, %v, want title b, reason r kept", third, err)
		}
	})

	t.Run("begin refusals", func(t *testing.T) {
		for name, tc := range map[string]struct {
			change string
			in     records.RequestBegin
			want   error
		}{
			"n zero":         {change, records.RequestBegin{N: 0, Title: "x"}, store.ErrInvalidRequest},
			"n negative":     {change, records.RequestBegin{N: -1, Title: "x"}, store.ErrInvalidRequest},
			"untitled first": {change, records.RequestBegin{N: 40, BrainstormReason: "r"}, store.ErrInvalidRequest},
			"unknown change": {"no-such-change", records.RequestBegin{N: 1, Title: "x"}, store.ErrChangeNotFound},
		} {
			if _, err := st.BeginRequest(ctx, project, tc.change, tc.in); !errors.Is(err, tc.want) {
				t.Errorf("%s: err = %v, want %v", name, err, tc.want)
			}
		}
		list, err := st.ListRequests(ctx, project, change)
		if err != nil || len(list) != 1 {
			t.Fatalf("ListRequests = %+v, %v, want only request 1 (refusals write no row)", list, err)
		}
	})

	t.Run("end records the outcome", func(t *testing.T) {
		landed, err := st.EndRequest(ctx, project, change, records.RequestEnd{N: 1, Outcome: "landed", CommitSHA: "c1", BaseSHA: "b1"})
		if err != nil {
			t.Fatalf("EndRequest landed: %v", err)
		}
		if landed.EndedAt == nil || landed.CommitSHA != "c1" || landed.BaseSHA != "b1" ||
			landed.State != "landed" || landed.Title != "b" {
			t.Errorf("landed = %+v, want ended, shas c1/b1, title kept", landed)
		}
		for n, outcome := range map[int]string{2: "answered", 3: "dropped"} {
			if _, err := begin(n, outcome, ""); err != nil {
				t.Fatalf("begin %d: %v", n, err)
			}
			in := records.RequestEnd{N: n, Outcome: outcome}
			if outcome == "dropped" {
				in.Reason = "superseded"
			}
			got, err := st.EndRequest(ctx, project, change, in)
			if err != nil || got.State != outcome || got.Reason != in.Reason {
				t.Errorf("EndRequest %s = %+v, %v", outcome, got, err)
			}
		}
	})

	t.Run("handed-off keeps its shas and any PR url", func(t *testing.T) {
		const handed = "kan-1061-handed-off"
		seedChange(t, st, project, handed)
		const pr = "https://example.com/pull/7"
		for n, url := range map[int]string{1: pr, 2: ""} {
			if _, err := st.BeginRequest(ctx, project, handed, records.RequestBegin{N: n, Title: "t"}); err != nil {
				t.Fatalf("begin %d: %v", n, err)
			}
			in := records.RequestEnd{N: n, Outcome: "handed-off", CommitSHA: "c", BaseSHA: "b", PRURL: url}
			for _, attempt := range []string{"end", "identical replay"} {
				if _, err := st.EndRequest(ctx, project, handed, in); err != nil {
					t.Fatalf("%s %d: %v", attempt, n, err)
				}
			}
			in.PRURL = "https://example.com/pull/8"
			if _, err := st.EndRequest(ctx, project, handed, in); !errors.Is(err, store.ErrRequestEnded) {
				t.Errorf("end %d with another PR url: err = %v, want ErrRequestEnded", n, err)
			}
		}
		list, err := st.ListRequests(ctx, project, handed)
		if err != nil || len(list) != 2 {
			t.Fatalf("ListRequests = %+v, %v, want 2 rows", list, err)
		}
		for i, url := range []string{pr, ""} {
			if r := list[i]; r.State != "handed-off" || r.CommitSHA != "c" || r.BaseSHA != "b" || r.PRURL != url {
				t.Errorf("request %d = %+v, want handed-off c on b with PR url %q", r.N, r, url)
			}
		}
	})

	t.Run("end refusals", func(t *testing.T) {
		if _, err := begin(6, "six", ""); err != nil {
			t.Fatalf("begin 6: %v", err)
		}
		for _, in := range []records.RequestEnd{
			{N: 6, Outcome: "landed", CommitSHA: "c"},
			{N: 6, Outcome: "landed", BaseSHA: "b"},
			{N: 6, Outcome: "answered", CommitSHA: "c"},
			{N: 6, Outcome: "dropped", BaseSHA: "b", Reason: "r"},
			{N: 6, Outcome: "dropped"},
			{N: 6, Outcome: "answered", Reason: "r"},
			{N: 6, Outcome: "shipped"},
			{N: 6, Outcome: "handed-off", CommitSHA: "c"},
			{N: 6, Outcome: "handed-off", CommitSHA: "c", BaseSHA: "b", PRURL: "ftp://example.com/7"},
			{N: 6, Outcome: "landed", CommitSHA: "c", BaseSHA: "b", PRURL: "https://example.com/pull/7"},
			{N: 0, Outcome: "answered"},
			{N: 99, Outcome: "answered"}, // never begun
		} {
			if _, err := st.EndRequest(ctx, project, change, in); !errors.Is(err, store.ErrInvalidRequest) {
				t.Errorf("EndRequest %+v: err = %v, want ErrInvalidRequest", in, err)
			}
		}
		if _, err := st.EndRequest(ctx, project, "no-such-change", records.RequestEnd{N: 1, Outcome: "answered"}); !errors.Is(err, store.ErrChangeNotFound) {
			t.Errorf("EndRequest unknown change: err = %v, want ErrChangeNotFound", err)
		}
	})

	t.Run("an ended request refuses changes but accepts an identical replay", func(t *testing.T) {
		_, err := begin(1, "other", "")
		if !errors.Is(err, store.ErrRequestEnded) || !strings.Contains(err.Error(), "highest recorded") {
			t.Errorf("begin with a new title: err = %v, want ErrRequestEnded naming the highest request", err)
		}
		for _, in := range []records.RequestEnd{
			{N: 1, Outcome: "answered"},
			{N: 1, Outcome: "landed", CommitSHA: "c2", BaseSHA: "b1"},
		} {
			if _, err := st.EndRequest(ctx, project, change, in); !errors.Is(err, store.ErrRequestEnded) {
				t.Errorf("end %+v: err = %v, want ErrRequestEnded", in, err)
			}
		}
		if _, err := begin(1, "b", ""); err != nil {
			t.Errorf("identical begin: %v", err)
		}
		if _, err := st.EndRequest(ctx, project, change, records.RequestEnd{N: 1, Outcome: "landed", CommitSHA: "c1", BaseSHA: "b1"}); err != nil {
			t.Errorf("identical end: %v", err)
		}
	})

	t.Run("a blank title on an ended request is filled once", func(t *testing.T) {
		if _, err := pool.Exec(ctx, `UPDATE requests SET title = '' WHERE n = 1`); err != nil {
			t.Fatalf("blank the title: %v", err)
		}
		got, err := begin(1, "t", "")
		if err != nil || got.Title != "t" || got.Outcome != "landed" || got.CommitSHA != "c1" {
			t.Fatalf("fill = %+v, %v, want title t, outcome landed unchanged", got, err)
		}
		if _, err := begin(1, "u", ""); !errors.Is(err, store.ErrRequestEnded) {
			t.Errorf("change a stored title: err = %v, want ErrRequestEnded", err)
		}
	})

	t.Run("list derives state in n order", func(t *testing.T) {
		in := baseBeginInput(project, change, "/flow-interactive", "flow.sdd-tdd")
		in.RequestN = ptr(6)
		if _, err := st.BeginStage(ctx, in); err != nil {
			t.Fatalf("BeginStage: %v", err)
		}
		list, err := st.ListRequests(ctx, project, change)
		if err != nil {
			t.Fatalf("ListRequests: %v", err)
		}
		got := map[int]string{}
		for i, r := range list {
			got[r.N] = r.State
			if i > 0 && list[i-1].N >= r.N {
				t.Errorf("list not in n order: %d before %d", list[i-1].N, r.N)
			}
		}
		for n, want := range map[int]string{1: "landed", 2: "answered", 3: "dropped", 6: "in progress"} {
			if got[n] != want {
				t.Errorf("request %d state = %q, want %q", n, got[n], want)
			}
		}
	})
}

// silentStage begins a stage run started two hours before now, which the
// sweeps below (cutoff one hour before now) find silent.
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

// TestSweep covers SweepAbandoned: idempotence, which activity spares a
// silent stage, and concurrent sweepers and a racing live end. A new sweep
// rule adds a case here.
func TestSweep(t *testing.T) {
	t.Parallel()
	st := newTestStore(t)
	ctx := context.Background()
	now := time.Date(2026, 8, 13, 15, 0, 0, 0, time.UTC)
	cutoff := now.Add(-time.Hour)
	sweeps := func(t *testing.T, run store.StageRun) bool {
		t.Helper()
		if _, err := st.SweepAbandoned(ctx, cutoff); err != nil {
			t.Fatalf("SweepAbandoned: %v", err)
		}
		got, err := st.GetStageRun(ctx, run.ID)
		if err != nil {
			t.Fatalf("GetStageRun: %v", err)
		}
		return got.EndedAt != nil
	}
	// project seeds a change "kan-1" under its own project key, so each
	// subtest sweeps only its own stage runs.
	project := func(name string) string {
		key := "proj-sweep-" + name
		seedChange(t, st, key, "kan-1")
		return key
	}

	t.Run("idempotent", func(t *testing.T) {
		key := project("idempotent")
		run := silentStage(t, st, key, "SDD + TDD per task", now)
		if n, err := st.SweepAbandoned(ctx, cutoff); err != nil || n != 1 {
			t.Fatalf("first sweep = %d, %v; want 1, nil", n, err)
		}
		first, err := st.GetStageRun(ctx, run.ID)
		if err != nil {
			t.Fatalf("GetStageRun: %v", err)
		}
		if n, err := st.SweepAbandoned(ctx, cutoff.Add(10*time.Minute)); err != nil || n != 0 {
			t.Fatalf("second sweep = %d, %v; want 0, nil", n, err)
		}
		second, err := st.GetStageRun(ctx, run.ID)
		if err != nil || !second.EndedAt.Equal(*first.EndedAt) || *second.Outcome != "abandoned" {
			t.Errorf("after second sweep = %+v, %v, want unchanged and abandoned", second, err)
		}
	})

	t.Run("a dispatch after the cutoff spares the stage, an older one does not", func(t *testing.T) {
		for _, tc := range []struct {
			name  string
			age   time.Duration
			swept bool
		}{{"recent", 30 * time.Minute, false}, {"old", 90 * time.Minute, true}} {
			key := project("dispatch-" + tc.name)
			run := silentStage(t, st, key, "SDD + TDD per task", now)
			d := baseDispatch("implementer", "sonnet")
			d.StartedAt = now.Add(-tc.age)
			if _, err := st.RecordDispatch(ctx, key, "kan-1", d); err != nil {
				t.Fatalf("RecordDispatch: %v", err)
			}
			if got := sweeps(t, run); got != tc.swept {
				t.Errorf("%s dispatch: swept = %v, want %v", tc.name, got, tc.swept)
			}
		}
	})

	t.Run("a sibling stage after the cutoff spares the stage", func(t *testing.T) {
		key := project("sibling")
		run := silentStage(t, st, key, "SDD + TDD per task", now)
		in := baseBeginInput(key, "kan-1", "/flow", "review panel")
		in.StartedAt = now.Add(-30 * time.Minute)
		if _, err := st.BeginStage(ctx, in); err != nil {
			t.Fatalf("BeginStage sibling: %v", err)
		}
		if sweeps(t, run) {
			t.Error("stage with a recent sibling was swept, want it left open")
		}
	})

	t.Run("concurrent sweepers close each row once", func(t *testing.T) {
		key := project("concurrent")
		const rows = 20
		for i := range rows {
			silentStage(t, st, key, fmt.Sprintf("stage-%d", i), now)
		}
		var (
			wg    sync.WaitGroup
			mu    sync.Mutex
			total int64
		)
		for range 5 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				n, err := st.SweepAbandoned(ctx, cutoff)
				mu.Lock()
				defer mu.Unlock()
				if err != nil {
					t.Errorf("concurrent sweep: %v", err)
				}
				total += n
			}()
		}
		wg.Wait()
		if total != rows {
			t.Errorf("closed %d rows in total, want %d", total, rows)
		}
	})

	t.Run("a sweep racing a live end leaves one coherent outcome", func(t *testing.T) {
		key := project("race")
		run := silentStage(t, st, key, "SDD + TDD per task", now)
		var (
			wg               sync.WaitGroup
			sweepErr, endErr error
		)
		wg.Add(2)
		go func() { defer wg.Done(); _, sweepErr = st.SweepAbandoned(ctx, cutoff) }()
		go func() { defer wg.Done(); endErr = st.EndStage(ctx, run.ID, now.Add(-time.Minute), "completed") }()
		wg.Wait()
		if sweepErr != nil {
			t.Fatalf("sweep: %v", sweepErr)
		}
		if endErr != nil && !errors.Is(endErr, store.ErrStageRunAlreadyClosed) {
			t.Fatalf("live EndStage: %v", endErr)
		}
		got, err := st.GetStageRun(ctx, run.ID)
		if err != nil || got.EndedAt == nil || got.Outcome == nil {
			t.Fatalf("stage run = %+v, %v, want a closed row", got, err)
		}
		want := "completed"
		if endErr != nil {
			want = "abandoned"
		}
		if *got.Outcome != want {
			t.Errorf("Outcome = %q, want %q", *got.Outcome, want)
		}
	})
}

// One million output tokens: 10 USD at the first rate, 20 at the second.
const dispatchTokens = `{"tokens":{"main":{"output":600000},"sidechain":{"output":400000}}}`

var (
	firstRateFrom  = time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	secondRateFrom = time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
)

// TestPricingAndCostApportioning covers a dispatch row priced from its own
// metrics: at its served model's rate in effect at its start, set and never
// added, unpriced without a rate, and repriced by every path that changes its
// tokens or model. A new pricing path adds a case here.
func TestPricingAndCostApportioning(t *testing.T) {
	t.Parallel()
	st, pool := newRecordStore(t)
	ctx := context.Background()
	const project = "proj-dispatch-cost"
	seedChange(t, st, project, "kan-1")
	openStage(t, st, project, "kan-1")
	for _, r := range []store.PricingRate{
		{Model: "claude-opus-5-5", EffectiveFrom: firstRateFrom, OutputPerMTok: 10},
		{Model: "claude-opus-5-5", EffectiveFrom: secondRateFrom, OutputPerMTok: 20},
	} {
		if err := st.PutPricing(ctx, r); err != nil {
			t.Fatalf("PutPricing: %v", err)
		}
	}
	const opus = `{"modelVersion":"claude-opus-5-5",`
	record := func(key, metrics string) int64 {
		t.Helper()
		d := baseDispatch("implementer", "opus")
		d.Key = key
		if metrics != "" {
			d.Metrics = json.RawMessage(metrics)
		}
		out, err := st.RecordDispatch(ctx, project, "kan-1", d)
		if err != nil {
			t.Fatalf("RecordDispatch(%s): %v", key, err)
		}
		return out.ID
	}
	cost := func(id int64) *float64 {
		t.Helper()
		var c *float64
		if err := pool.QueryRow(ctx, `SELECT (metrics->>'cost_usd')::float8 FROM dispatches WHERE id = $1`, id).Scan(&c); err != nil {
			t.Fatalf("read cost of dispatch %d: %v", id, err)
		}
		return c
	}
	wantCost := func(t *testing.T, id int64, want float64) {
		t.Helper()
		if got := cost(id); got == nil || math.Abs(*got-want) > 1e-9 {
			t.Errorf("cost_usd = %v, want %v", got, want)
		}
	}
	price := func(t *testing.T, id int64) {
		t.Helper()
		if err := st.PriceDispatch(ctx, id); err != nil {
			t.Fatalf("PriceDispatch: %v", err)
		}
	}

	t.Run("priced at the served model and set, never added", func(t *testing.T) {
		id := record("priced", opus+dispatchTokens[1:])
		price(t, id)
		price(t, id)
		wantCost(t, id, 10)
	})

	t.Run("unpriceable rows stay unpriced and drop a stale cost", func(t *testing.T) {
		for name, metrics := range map[string]string{
			"no rate":    `{"modelVersion":"claude-unrated",` + dispatchTokens[1:],
			"no tokens":  `{"modelVersion":"claude-opus-5-5"}`,
			"no metrics": "",
			"stale cost": `{"modelVersion":"claude-unrated","cost_usd":3,` + dispatchTokens[1:],
		} {
			id := record("unpriced-"+name, metrics)
			price(t, id)
			if got := cost(id); got != nil {
				t.Errorf("%s: cost_usd = %v, want none", name, *got)
			}
		}
	})

	t.Run("a metrics merge prices the row", func(t *testing.T) {
		id := record("merge", `{"modelVersion":"claude-opus-5-5"}`)
		if err := st.MergeDispatchMetrics(ctx, id, json.RawMessage(dispatchTokens)); err != nil {
			t.Fatalf("MergeDispatchMetrics: %v", err)
		}
		wantCost(t, id, 10)
	})
}

// newProjectStore returns a migrated store, a raw pool and a seeded project.
func newProjectStore(t *testing.T) (*store.Store, *pgxpool.Pool, string) {
	t.Helper()
	st, pool := newRecordStore(t)
	projectKey := fmt.Sprintf("proj-p-%d", time.Now().UnixNano())
	if _, err := pool.Exec(context.Background(),
		`INSERT INTO projects (project_key, main_checkout_path) VALUES ($1, $2)
		 ON CONFLICT (project_key) DO NOTHING`,
		projectKey, t.TempDir(),
	); err != nil {
		t.Fatalf("seed project %s: %v", projectKey, err)
	}
	return st, pool, projectKey
}

// TestSelfReviewFindings covers RecordSelfReviewFinding and its reads: every
// writable disposition round-trips, a bad shape is refused and writes nothing, and a
// repeat of the same finding answers with its first row. A new finding rule
// adds a case here.
func TestSelfReviewFindings(t *testing.T) {
	t.Parallel()
	st, pool, projectKey := newProjectStore(t)
	ctx := context.Background()

	t.Run("every disposition round-trips in order", func(t *testing.T) {
		in := []records.SelfReviewFinding{
			{Change: "kan-1", Angle: "myflow-fix", Note: "guard misses a case", Disposition: "fixed", Ref: "abc1234"},
			{Change: "kan-1", Angle: "myflow-cost", Note: "needs a redesign", Disposition: "filed", Ref: "KAN-9"},
			{Change: "kan-1", Angle: "myflow-improvement", Note: "not worth it", Disposition: "declined"},
		}
		for _, f := range in {
			if _, err := st.RecordSelfReviewFinding(ctx, projectKey, f); err != nil {
				t.Fatalf("RecordSelfReviewFinding(%+v): %v", f, err)
			}
		}
		if _, err := st.RecordSelfReviewFinding(ctx, projectKey, records.SelfReviewFinding{
			Change: "kan-2", Angle: "myflow-fix", Note: "other change", Disposition: "declined",
		}); err != nil {
			t.Fatalf("other change: %v", err)
		}
		if _, err := pool.Exec(ctx, `INSERT INTO self_review_findings (project_key, change, angle, note, disposition)
			VALUES ($1, 'kan-1', 'myflow-improvement', 'the panel caught it early', 'noted')`, projectKey); err != nil {
			t.Fatalf("seed a stored noted row: %v", err)
		}
		in = append(in, records.SelfReviewFinding{Angle: "myflow-improvement", Note: "the panel caught it early", Disposition: "noted"})
		got, err := st.ListSelfReviewFindings(ctx, projectKey, "kan-1")
		if err != nil || len(got) != len(in) {
			t.Fatalf("ListSelfReviewFindings = %+v, %v, want %d rows", got, err, len(in))
		}
		for i, want := range in {
			g := got[i]
			if g.ID == 0 || g.RecordedAt.IsZero() || g.Angle != want.Angle || g.Note != want.Note ||
				g.Disposition != want.Disposition || g.Ref != want.Ref {
				t.Errorf("row %d = %+v, want %+v", i, g, want)
			}
		}
	})

	t.Run("a bad shape is refused and writes nothing", func(t *testing.T) {
		const a, n = "myflow-fix", "a finding"
		for name, f := range map[string]records.SelfReviewFinding{
			"unknown disposition": {Change: "kan-3", Angle: a, Note: n, Disposition: "bogus"},
			"fixed with a key":    {Change: "kan-3", Angle: a, Note: n, Disposition: "fixed", Ref: "KAN-9"},
			"fixed with no ref":   {Change: "kan-3", Angle: a, Note: n, Disposition: "fixed"},
			"filed with a sha":    {Change: "kan-3", Angle: a, Note: n, Disposition: "filed", Ref: "abc1234"},
			"declined with a ref": {Change: "kan-3", Angle: a, Note: n, Disposition: "declined", Ref: "KAN-9"},
			"noted":               {Change: "kan-3", Angle: a, Note: n, Disposition: "noted"},
			"empty angle":         {Change: "kan-3", Note: n, Disposition: "declined"},
			"empty note":          {Change: "kan-3", Angle: a, Disposition: "declined"},
			"empty change":        {Angle: a, Note: n, Disposition: "declined"},
		} {
			if _, err := st.RecordSelfReviewFinding(ctx, projectKey, f); !errors.Is(err, store.ErrSelfReviewFindingInvalid) {
				t.Errorf("%s: err = %v, want ErrSelfReviewFindingInvalid", name, err)
			}
		}
		if got, err := st.ListSelfReviewFindings(ctx, projectKey, "kan-3"); err != nil || len(got) != 0 {
			t.Errorf("refused writes stored %+v, %v", got, err)
		}
	})

	t.Run("a repeat answers with the first row", func(t *testing.T) {
		writes := []records.SelfReviewFinding{
			{Change: "kan-4", Angle: "flow-fix", Note: "the landing's own row", Disposition: "fixed", Ref: "14a900ef"},
			{Change: "kan-4", Angle: "flow-fix", Note: "the landing's own row", Disposition: "fixed", Ref: "14a900ef"},
			{Change: "kan-4", Angle: "flow-fix", Note: "the landing's own row", Disposition: "fixed", Ref: "b0d0cdd5"},
			{Change: "kan-4", Angle: "flow-cost", Note: "an observation", Disposition: "declined"},
			{Change: "kan-4", Angle: "flow-cost", Note: "an observation", Disposition: "declined"},
		}
		var ids []int64
		for _, f := range writes {
			got, err := st.RecordSelfReviewFinding(ctx, projectKey, f)
			if err != nil {
				t.Fatalf("RecordSelfReviewFinding(%+v): %v", f, err)
			}
			ids = append(ids, got.ID)
		}
		if ids[1] != ids[0] || ids[4] != ids[3] || ids[2] == ids[0] {
			t.Errorf("ids = %v, want repeats to reuse the first row and a new ref to add one", ids)
		}
		got, err := st.ListSelfReviewFindings(ctx, projectKey, "kan-4")
		if err != nil || len(got) != 3 {
			t.Fatalf("ListSelfReviewFindings = %+v, %v, want 3 rows", got, err)
		}
	})

	t.Run("theme counts cover the project's whole corpus, not the page", func(t *testing.T) {
		st, pool, projectKey := newProjectStore(t)
		other := projectKey + "-other"
		if _, err := pool.Exec(ctx, `INSERT INTO projects (project_key, main_checkout_path) VALUES ($1, $2)`, other, t.TempDir()); err != nil {
			t.Fatalf("seed project %s: %v", other, err)
		}
		for project, f := range map[string][]records.SelfReviewFinding{
			projectKey: {
				{Change: "kan-1", Angle: "flow-fix", Note: "[theme: guard-gap] one", Disposition: "fixed", Ref: "a1abcde1"},
				{Change: "kan-2", Angle: "flow-fix", Note: "[theme: guard-gap] two", Disposition: "fixed", Ref: "a2abcde1"},
				{Change: "kan-3", Angle: "flow-fix", Note: "detail-tagged only", Disposition: "suggested", Detail: "[theme: guard-gap] older body"},
				{Change: "kan-4", Angle: "flow-fix", Note: "[theme: slow-run] four", Disposition: "fixed", Ref: "a4abcde1"},
				{Change: "kan-5", Angle: "flow-fix", Note: "no theme", Disposition: "fixed", Ref: "a5abcde1"},
			},
			other: {{Change: "kan-9", Angle: "flow-fix", Note: "[theme: guard-gap] elsewhere", Disposition: "fixed", Ref: "b1abcde1"}},
		} {
			for _, in := range f {
				if _, err := st.RecordSelfReviewFinding(ctx, project, in); err != nil {
					t.Fatalf("RecordSelfReviewFinding(%s, %+v): %v", project, in, err)
				}
			}
		}
		period := store.Period{From: time.Now().Add(-time.Hour), To: time.Now().Add(time.Hour)}
		page, err := st.SelfReviewFindingsPage(ctx, period, &projectKey, "fixed", "", 1, 0)
		if err != nil {
			t.Fatalf("SelfReviewFindingsPage: %v", err)
		}
		if want := map[string]int{"guard-gap": 2, "slow-run": 1}; !maps.Equal(page.ThemeCounts, want) || len(page.Rows) != 1 || page.Fixed != 4 {
			t.Errorf("themeCounts = %v, rows %d, fixed %d, want %v over 1 row and 4 fixed", page.ThemeCounts, len(page.Rows), page.Fixed, want)
		}
	})
}

// execSQL runs sql on a connection of its own.
func execSQL(t *testing.T, dsn, sql string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	if _, err := conn.Exec(ctx, sql); err != nil {
		t.Fatalf("exec: %v", err)
	}
}

// queryLines returns sql's single text column, in the order sql gives.
func queryLines(t *testing.T, dsn, sql string) []string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	rows, err := conn.Query(ctx, sql)
	if err != nil {
		t.Fatalf("query %q: %v", sql, err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("collect %q: %v", sql, err)
	}
	return out
}

// TestRoleCatalogueMatchesRolePairs: modelpolicy.Roles names exactly the
// roles the migrated baseline seeds into role_pairs.
func TestRoleCatalogueMatchesRolePairs(t *testing.T) {
	t.Parallel()
	var want []string
	for _, e := range modelpolicy.Roles {
		want = append(want, e.Role)
	}
	slices.Sort(want)
	got := queryLines(t, newMigratedDatabase(t), `SELECT DISTINCT role FROM role_pairs ORDER BY role`)
	if !slices.Equal(got, want) {
		t.Errorf("role_pairs roles = %v, modelpolicy.Roles = %v", got, want)
	}
}

// TestAntigravityBasePairs: every judged role gets the four agy/* base pairs
// after its own, over rows the operator may have edited, and no existing row
// changes.
func TestAntigravityBasePairs(t *testing.T) {
	t.Parallel()
	const migration = "0007_agy_base_pairs.sql"
	dsn := newTestDatabase(t)
	st, err := store.Open(context.Background(), dsn)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(st.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := st.RunMigrations(ctx); err != nil {
		t.Fatalf("RunMigrations: %v", err)
	}
	const agy = `pair LIKE 'agy/%'`
	excluded := queryLines(t, dsn, `SELECT DISTINCT role FROM role_pairs EXCEPT SELECT role FROM role_pairs WHERE `+agy+` ORDER BY 1`)
	if want := []string{"decider", "pair-judge"}; !slices.Equal(excluded, want) {
		t.Errorf("roles without agy pairs = %v, want %v", excluded, want)
	}

	// Back to the state before the migration, with operator edits.
	execSQL(t, dsn, `
		DELETE FROM schema_migrations WHERE filename = '`+migration+`';
		DELETE FROM role_pairs WHERE `+agy+` OR role IN ('implementer', 'fixer', 'general');
		INSERT INTO role_pairs (role, tier, pair, position) VALUES
			('implementer', 'base', 'opus/flow-high', 9),
			('implementer', 'base', 'sonnet/flow-low', 4),
			('fixer', 'base', 'agy/pro', 0),
			('fixer', 'base', 'opus/flow-low', 1),
			('general', 'base', 'sonnet/flow-low', 0),
			('general', 'optin', 'agy/flash', 0);
	`)
	const existing = `SELECT concat_ws(' ', role, tier, pair, position) FROM role_pairs ORDER BY 1`
	before := queryLines(t, dsn, existing)
	if err := st.RunMigrations(ctx); err != nil {
		t.Fatalf("RunMigrations over edited rows: %v", err)
	}
	after := queryLines(t, dsn, existing)
	for _, row := range before {
		if !slices.Contains(after, row) {
			t.Errorf("existing row %q changed", row)
		}
	}
	policy, err := st.RolePairs(ctx)
	if err != nil {
		t.Fatalf("RolePairs: %v", err)
	}
	for role, want := range map[string]store.RolePolicy{
		"implementer": {Base: []string{"sonnet/flow-low", "opus/flow-high", "agy/flash_lite", "agy/flash", "agy/pro", "agy/inherit"}, Optin: []string{}},
		"fixer":       {Base: []string{"agy/pro", "opus/flow-low", "agy/flash_lite", "agy/flash", "agy/inherit"}, Optin: []string{}},
		"general":     {Base: []string{"sonnet/flow-low", "agy/flash_lite", "agy/pro", "agy/inherit"}, Optin: []string{"agy/flash"}},
		"decider":     {Base: []string{"opus/flow-low"}, Optin: []string{}},
		"pair-judge":  {Base: []string{"sonnet/flow-low"}, Optin: []string{}},
	} {
		if got := policy[role]; !slices.Equal(got.Base, want.Base) || !slices.Equal(got.Optin, want.Optin) {
			t.Errorf("%s = %+v, want %+v", role, got, want)
		}
	}
}

// TestDispatchKindBackfill: rows of every historical key shape get their kind,
// round, part (the task ids of a row without a task_id) and missing slot; no other column changes.
func TestDispatchKindBackfill(t *testing.T) {
	t.Parallel()
	const migration = "0008_dispatch_kind.sql"
	dsn := newTestDatabase(t)
	st, err := store.Open(context.Background(), dsn)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(st.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := st.RunMigrations(ctx); err != nil {
		t.Fatalf("RunMigrations: %v", err)
	}
	seedChange(t, st, "proj-backfill", "kan-1")
	// Back to the state before the migration.
	execSQL(t, dsn, `
		DELETE FROM schema_migrations WHERE filename = '`+migration+`';
		ALTER TABLE dispatches
			DROP CONSTRAINT dispatches_key_key,
			DROP COLUMN kind, DROP COLUMN round, DROP COLUMN part, DROP COLUMN attempt,
			ADD CONSTRAINT dispatches_key_key UNIQUE NULLS NOT DISTINCT (change_id, session_token, dispatch_key, request);
	`)
	rows := []struct{ role, key, slot, want string }{
		{"implementer", "task-7", "", "task - 7 -"},
		{"implementer", "task-2+7-implementer", "", "task - 2+7 -"},
		{"implementer", "task-13+14-implementer-fix-2", "", "task 2 13+14 -"},
		{"implementer", "tasks-2+7-implementer-fix-1", "", "task 1 2+7 -"},
		{"implementer", "task-9", "", "task - - -"}, // its task_id is set below
		{"implementer", "group-1-implementer", "", "task - - -"},
		{"panel-reviewer", "task-7-reviewer", "task-7-reviewer", "task - 7 task-7-reviewer"},
		{"fixer", "recommit-7-2", "", "recommit 2 7 -"},
		{"fixer", "task-7-implementer-recommit-1", "", "recommit - 7 -"},
		{"fixer", "test-fix-2", "", "test-fix 2 - -"},
		{"implementer", "full-suite-fix-1", "", "test-fix 1 full-suite -"},
		{"fixer", "fix-3", "", "fix 3 - -"},
		{"fixer", "fix-18-admin", "", "fix 18 admin -"},
		{"implementer", "fix-2-implementer", "", "fix 2 - -"},
		{"implementer", "pipeline-fix-3-fix-1", "", "fix - - -"},
		{"fixer", "capture-1", "", "fix - - -"},
		{"fixer", "minor-fix-2", "", "minor-fix 2 - -"},
		{"fixer", "panel-1-minor-fix", "", "minor-fix 1 panel -"},
		{"fixer", "panel-fix-0", "", "panel-fix 0 - -"},
		{"fixer", "panel-fix-3-2", "", "panel-fix 3 2 -"},
		{"fixer", "panel-fix-round-4", "", "panel-fix 4 - -"},
		{"fixer", "panel-1-fix-backend", "", "panel-fix 1 fix-backend -"},
		{"panel-reviewer", "panel-1-primary+principles-gymie", "", "panel 1 gymie primary+principles"},
		{"panel-reviewer", "panel-1-code-review-low", "", "panel 1 - code-review-low"},
		{"panel-reviewer", "panel-1-primary-gymie", "primary", "panel 1 - primary"},
		{"panel-reviewer", "panel-1-correctness", "", "panel 1 correctness -"},
		{"panel-rerun", "panel-rerun-2-primary", "", "panel - rerun primary"},
		{"panel-rerun", "panel-2-test-proof", "test-proof", "panel 2 - test-proof"},
		{"panel-reviewer", "plan-review-1", "", "panel - - -"},
		{"panel-reviewer", "fix-review-2", "", "fix-review 2 - -"},
		{"panel-reviewer", "fix-3-review", "", "fix-review 3 - -"},
		{"visual-verifier", "visual-verify", "", "visual-verify 1 - -"},
		{"visual-verifier", "visual-verify-gymie-s1of3", "", "visual-verify 1 gymie-s1of3 -"},
		{"visual-verifier", "visual-verify-2", "", "visual-verify 2 - -"},
		{"visual-verifier", "visual-verify-2-1of3", "", "visual-verify 2 1of3 -"},
		{"visual-verifier", "visual-verify-fix-2", "", "visual-verify 3 after fix 2 -"},
		{"visual-verifier", "visual-verify-fix-2-rest-gymie", "", "visual-verify 3 after fix 2 · rest-gymie -"},
		{"explorer", "explore-4", "", "explore 4 - -"},
		{"explorer", "agent-toolu_01P2eN", "", "explore - - -"},
		{"designer", "designer-1", "", "designer 1 - -"},
		{"designer", "design-2", "", "designer 2 - -"},
		{"general", "triage-1", "", "triage 1 - -"},
		{"general", "verify-gymie", "", "other - - -"},
		{"general", "verify-fix-3-gymie", "", "other 3 - -"},
		{"qa-tester", "qa-1", "", "qa 1 - -"},
		{"graph-checker", "graph-check-1", "", "graph-check 1 - -"},
		{"operator-asked", "operator-12", "", "operator 12 - -"},
		{"self-review-pass", "self-review-kan-1-x-pass", "", "self-review - - -"},
		{"self-review-pass", "self-review-kan-1-x-review-2", "", "self-review 2 review -"},
		{"self-review-pass", "agent-toolu_02Q3fO", "", "self-review - unnamed -"},
		{"planner", "plan-3", "", "other - - -"},
		{"implementer", "", "", "task - - -"},
	}
	var seed strings.Builder
	var want []string
	for i, r := range rows {
		fmt.Fprintf(&seed, "INSERT INTO dispatches (change_id, seq, role, model, started_at, dispatch_key, slot) SELECT id, %d, '%s', 'opus', '2026-08-22T09:00:00Z', NULLIF('%s', ''), NULLIF('%s', '') FROM changes;\n", i+1, r.role, r.key, r.slot)
		want = append(want, r.role+" "+r.key+": "+r.want)
	}
	execSQL(t, dsn, seed.String())
	execSQL(t, dsn, `UPDATE dispatches SET task_id = '9' WHERE dispatch_key = 'task-9'`)
	// Changes whose rows only the state board's figures read.
	boards := []struct{ name, rows, want string }{
		// fix rounds, reviewer runs, self-review fix rounds and reviewer runs, full and all panel runs
		{"kan-verify-fixes", "general verify-fix-1,visual-verifier visual-verify-fix-3,visual-verifier visual-verify-7", "3 0 0 0 0/0"},
		{"kan-task-fixes", "implementer task-1-implementer,implementer task-1-implementer-fix-1,implementer full-suite-fix-1,implementer test-fix-1,fixer task-1-implementer-recommit-1,fixer recommit-1-2,fixer fix-1", "4 0 0 0 0/0"},
		{"kan-panel-fixes", "panel-reviewer panel-1-primary,panel-reviewer panel-rerun-4-primary,fixer panel-fix-5,fixer panel-1-minor-fix,fixer panel-2-fix-a,fixer minor-fix-1", "3 2 0 0 1/1"},
		{"kan-suffixed", "panel-reviewer panel-1-primary-a,panel-reviewer panel-1-primary-b,panel-rerun panel-2-primary", "2 3 0 0 1/2"},
		{"kan-slotted", "panel-reviewer panel-1-primary-a primary,panel-reviewer panel-1-primary-b primary,panel-rerun panel-2-primary primary", "2 3 0 0 2/2"},
		{"kan-self-review", "self-review-pass self-review-k-pass,self-review-pass self-review-k-review-2,fixer self-review-k-fix-v3,self-review-pass agent-toolu_1", "0 1 3 1 0/0"},
	}
	for _, b := range boards {
		seedChange(t, st, "proj-board", b.name)
		for i, row := range strings.Split(b.rows, ",") {
			f := append(strings.Fields(row), "")
			execSQL(t, dsn, fmt.Sprintf(`INSERT INTO dispatches (change_id, seq, role, model, started_at, dispatch_key, slot)
				SELECT id, %d, '%s', 'opus', '2026-08-22T09:00:00Z', '%s', NULLIF('%s', '') FROM changes WHERE name = '%s'`, i+1, f[0], f[1], f[2], b.name))
		}
	}
	// task_id is among them, so no change's committed-task count moves.
	const others = `SELECT (to_jsonb(d) - 'kind' - 'round' - 'part' - 'attempt' - 'slot')::text FROM dispatches d ORDER BY id`
	before := queryLines(t, dsn, others)
	if err := st.RunMigrations(ctx); err != nil {
		t.Fatalf("RunMigrations over old rows: %v", err)
	}
	got := queryLines(t, dsn, `SELECT role || ' ' || COALESCE(dispatch_key, '') || ': ' ||
		concat_ws(' ', kind, COALESCE(round::text, '-'), COALESCE(part, '-'), COALESCE(slot, '-')) FROM dispatches
		WHERE change_id = (SELECT id FROM changes WHERE name = 'kan-1') ORDER BY seq`)
	for i := range want {
		if i >= len(got) || got[i] != want[i] {
			t.Errorf("row %d = %v, want %q", i+1, got[min(i, len(got)-1)], want[i])
		}
	}
	if after := queryLines(t, dsn, others); !slices.Equal(after, before) {
		t.Errorf("other columns changed: %v, want %v", after, before)
	}
	if got := queryLines(t, dsn, `SELECT DISTINCT attempt::text FROM dispatches`); !slices.Equal(got, []string{"1"}) {
		t.Errorf("attempts = %v, want all 1", got)
	}
	project := "proj-board"
	board, err := st.LiveStateBoard(ctx, store.Period{}, &project, nil)
	if err != nil {
		t.Fatalf("LiveStateBoard: %v", err)
	}
	figures := map[string]string{}
	for _, r := range board {
		figures[r.Name] = fmt.Sprintf("%d %d %d %d %d/%d", r.FixRounds, r.ReviewerRuns, r.SelfReviewFixRounds, r.SelfReviewReviewerRuns, r.FullPanelRuns, r.PanelRuns)
	}
	for _, b := range boards {
		if figures[b.name] != b.want {
			t.Errorf("%s figures = %q, want %q", b.name, figures[b.name], b.want)
		}
	}
}

// TestDropTimeSplit: over filled rows of the schema before it, the migration
// removes the time split's columns, triggers and function and the unused
// dispatch_stage_run, and changes no other column.
func TestDropTimeSplit(t *testing.T) {
	t.Parallel()
	const migration = "0009_drop_time_split.sql"
	dsn := newTestDatabase(t)
	files, err := filepath.Glob("migrations/*.sql")
	if err != nil {
		t.Fatal(err)
	}
	execSQL(t, dsn, `CREATE TABLE schema_migrations (filename text PRIMARY KEY, applied_at timestamptz NOT NULL DEFAULT now())`)
	for _, file := range files {
		name := filepath.Base(file)
		if name >= migration {
			break
		}
		body, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		execSQL(t, dsn, string(body))
		execSQL(t, dsn, `INSERT INTO schema_migrations (filename) VALUES ('`+name+`')`)
	}
	st, err := store.Open(context.Background(), dsn)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(st.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	seedChange(t, st, "proj-split", "kan-1")
	execSQL(t, dsn, `
		INSERT INTO stage_runs (change_id, harness, command, stage, attempt, started_at, ended_at, outcome, metrics, session_token, request_n, transcript_path, time_split)
			SELECT id, 'claude', '/flow', 'flow.implement', 1, '2026-08-22T09:00:00Z', '2026-08-22T10:00:00Z', 'completed', '{"a":1}', 'cc-1', 2, '/t.jsonl', '{"llmMs":5}' FROM changes;
		INSERT INTO dispatches (change_id, stage_run_id, seq, task_id, role, model, outcome, session_token, started_at, ended_at, metrics, agent_id, dispatch_key, request, kind, round, part, attempt, time_split)
			SELECT change_id, id, 1, '7', 'implementer', 'opus', 'DONE', 'cc-1', '2026-08-22T09:10:00Z', '2026-08-22T09:20:00Z', '{"b":2}', 'a1', 'task-7', 2, 'task', 3, 'p', 2, '{"llmMs":7}' FROM stage_runs;
	`)
	const (
		rows = `SELECT line FROM (
			SELECT (to_jsonb(d) - 'time_split')::text FROM dispatches d
			UNION ALL SELECT (to_jsonb(s) - 'time_split')::text FROM stage_runs s) r(line) ORDER BY line`
		split = `SELECT line FROM (
			SELECT table_name || '.' || column_name FROM information_schema.columns WHERE table_schema = 'public' AND column_name = 'time_split'
			UNION ALL SELECT tgname::text FROM pg_trigger WHERE tgname LIKE '%time_split'
			UNION ALL SELECT proname::text FROM pg_proc WHERE proname IN ('reset_time_split', 'dispatch_stage_run')) r(line) ORDER BY line`
	)
	before := queryLines(t, dsn, rows)
	if had := queryLines(t, dsn, split); len(before) != 2 || len(had) != 6 {
		t.Fatalf("before the migration: rows %v, time split objects %v; want 2 and 6", before, had)
	}
	if err := st.RunMigrations(ctx); err != nil {
		t.Fatalf("RunMigrations: %v", err)
	}
	if left := queryLines(t, dsn, split); len(left) != 0 {
		t.Errorf("left after the migration: %v", left)
	}
	if after := queryLines(t, dsn, rows); !slices.Equal(after, before) {
		t.Errorf("other columns changed: %v, want %v", after, before)
	}
}

// TestSeedPricesClaude56Dispatches: an alias-labelled dispatch served as
// claude-opus-5-6 / claude-sonnet-5-6 and harvested before the 5.6 rows
// existed is priced once the startup seed and reprice run.
func TestSeedPricesClaude56Dispatches(t *testing.T) {
	t.Parallel()
	st, pool := newRecordStore(t)
	ctx := context.Background()
	const project = "proj-claude56"
	seedChange(t, st, project, "kan-1")
	openStage(t, st, project, "kan-1")
	tokens := `"tokens":{"main":{"input":1000000,"output":1000000}}`
	ids := map[string]int64{}
	for alias, served := range map[string]string{"opus": "claude-opus-5-6", "sonnet": "claude-sonnet-5-6"} {
		d := baseDispatch("implementer", alias)
		d.Key, d.AgentID = alias, "agent-"+alias
		d.Metrics = json.RawMessage(`{"modelVersion":"` + served + `",` + tokens + `}`)
		out, err := st.RecordDispatch(ctx, project, "kan-1", d)
		if err != nil {
			t.Fatalf("RecordDispatch(%s): %v", alias, err)
		}
		ids[served] = out.ID
	}
	run := runStage(t, st, baseBeginInput(project, "kan-1", "/flow", "implement"),
		json.RawMessage(`{"models":{"claude-opus-5-6":{`+tokens+`}},"dispatches":{"a":{"model":"opus","signals":{"served_models":{"claude-opus-5-6":3}},`+tokens+`}}}`),
		time.Date(2026, 8, 13, 11, 0, 0, 0, time.UTC), "completed")
	if err := st.SeedPricing(ctx); err != nil {
		t.Fatalf("SeedPricing: %v", err)
	}
	if err := st.RepriceUnpriced(ctx); err != nil {
		t.Fatalf("RepriceUnpriced: %v", err)
	}
	cost := func(table string, id int64) *float64 {
		t.Helper()
		var c *float64
		if err := pool.QueryRow(ctx, `SELECT (metrics->>'cost_usd')::float8 FROM `+table+` WHERE id = $1`, id).Scan(&c); err != nil {
			t.Fatalf("read %s %d cost: %v", table, id, err)
		}
		return c
	}
	for served, want := range map[string]float64{"claude-opus-5-6": 24, "claude-sonnet-5-6": 12} {
		if c := cost("dispatches", ids[served]); c == nil || math.Abs(*c-want) > 1e-9 {
			t.Errorf("%s dispatch cost = %v, want %v", served, c, want)
		}
	}
	if c := cost("stage_runs", run.ID); c == nil {
		t.Error("claude-opus-5-6 stage run cost = null, want priced")
	}
	var dispatchCost *float64
	if err := pool.QueryRow(ctx, `SELECT (metrics->'dispatches'->'a'->>'cost_usd')::float8 FROM stage_runs WHERE id = $1`, run.ID).Scan(&dispatchCost); err != nil {
		t.Fatalf("read bag dispatch cost: %v", err)
	}
	if dispatchCost == nil || math.Abs(*dispatchCost-24) > 1e-9 {
		t.Errorf("served_models opus dispatch cost = %v, want 24", dispatchCost)
	}
}

// TestRepriceUnpriced covers rows harvested before their model had a rate:
// once the rate is seeded, RepriceUnpriced prices the dispatch and the
// stage run, and a row still without a rate stays unpriced.
func TestRepriceUnpriced(t *testing.T) {
	t.Parallel()
	st, pool := newRecordStore(t)
	ctx := context.Background()
	const project = "proj-reprice"
	seedChange(t, st, project, "kan-1")
	openStage(t, st, project, "kan-1")
	tokens := `"tokens":{"main":{"output":600000},"sidechain":{"output":400000}}`
	record := func(key, model string) int64 {
		t.Helper()
		d := baseDispatch("implementer", "flash")
		d.Key, d.AgentID = key, "agent-"+key
		d.Metrics = json.RawMessage(`{"modelVersion":"` + model + `",` + tokens + `}`)
		out, err := st.RecordDispatch(ctx, project, "kan-1", d)
		if err != nil {
			t.Fatalf("RecordDispatch(%s): %v", key, err)
		}
		return out.ID
	}
	newRate := record("helium", "gemini-helium")
	noRate := record("unrated", "gemini-unrated")
	run := runStage(t, st, baseBeginInput(project, "kan-1", "/flow", "implement"),
		json.RawMessage(`{"models":{"gemini-helium":{`+tokens+`}}}`), time.Date(2026, 8, 13, 11, 0, 0, 0, time.UTC), "completed")
	var has bool
	if err := pool.QueryRow(ctx, `SELECT metrics ? 'cost_usd' FROM dispatches WHERE id = $1`, newRate).Scan(&has); err != nil || has {
		t.Fatalf("before the rate: priced = %v, %v, want unpriced", has, err)
	}
	if err := st.PutPricing(ctx, store.PricingRate{Model: "gemini-helium", EffectiveFrom: firstRateFrom.AddDate(0, -2, 0), OutputPerMTok: 10}); err != nil {
		t.Fatalf("PutPricing: %v", err)
	}
	if err := st.RepriceUnpriced(ctx); err != nil {
		t.Fatalf("RepriceUnpriced: %v", err)
	}
	cost := func(table string, id int64) *float64 {
		t.Helper()
		var c *float64
		if err := pool.QueryRow(ctx, `SELECT (metrics->>'cost_usd')::float8 FROM `+table+` WHERE id = $1`, id).Scan(&c); err != nil {
			t.Fatalf("read %s %d cost: %v", table, id, err)
		}
		return c
	}
	if c := cost("dispatches", newRate); c == nil || math.Abs(*c-10) > 1e-9 {
		t.Errorf("repriced dispatch cost = %v, want 10", c)
	}
	if c := cost("stage_runs", run.ID); c == nil || math.Abs(*c-10) > 1e-9 {
		t.Errorf("repriced stage run cost = %v, want 10", c)
	}
	if c := cost("dispatches", noRate); c != nil {
		t.Errorf("unrated dispatch cost = %v, want none", *c)
	}
	if err := st.RepriceUnpriced(ctx); err != nil {
		t.Fatalf("second RepriceUnpriced: %v", err)
	}
}
