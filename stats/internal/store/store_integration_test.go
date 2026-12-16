//go:build integration

package store_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/tweety53/agents/stats/internal/harvest"
	"github.com/tweety53/agents/stats/internal/records"
	"github.com/tweety53/agents/stats/internal/store"
)

// *store.Store must satisfy harvest.SessionTokenBinder structurally; this is
// the compile-time half of the wiring assertion cmd/flowd/main.go makes.
var _ harvest.SessionTokenBinder = (*store.Store)(nil)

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

// baseDispatch is the minimal valid dispatch: the NOT NULL columns and
// nothing else. Seq is left zero; RecordDispatch allocates it.
func baseDispatch(role, model string) records.Dispatch {
	return records.Dispatch{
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
		Severity: "major",
		Note:     "the handler swallows the decode error",
		Status:   "open",
	}
}

// TestMigrationsAreIdempotent asserts that running the migration runner a
// second time against an already-migrated database is a no-op: no error,
// and the schema_migrations bookkeeping is not duplicated.
func TestMigrationsAreIdempotent(t *testing.T) {
	t.Parallel()
	st := newTestStore(t)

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

	t.Run("dispatch_class matches records.Class", func(t *testing.T) { checkDispatchClass(t) })
}

// checkDispatchClass holds the SQL dispatch_class (0094) to records.Class: the
// queries fold a stored roles-table role to its coarse class in SQL, the Go
// consumers in Go, and the two must never disagree.
func checkDispatchClass(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	pool, err := pgxpool.New(ctx, newMigratedDatabase(t))
	if err != nil {
		t.Fatalf("open raw pool: %v", err)
	}
	t.Cleanup(pool.Close)

	roles := []string{"implementer", "reviewer", "visual-verifier", "explorer", "decider", "unknown-role"}
	for role := range records.RoleClasses() {
		roles = append(roles, role)
	}
	for _, role := range roles {
		var got string
		if err := pool.QueryRow(ctx, `SELECT dispatch_class($1::text)`, role).Scan(&got); err != nil {
			t.Fatalf("dispatch_class(%q): %v", role, err)
		}
		if want := records.Class(role); got != want {
			t.Errorf("dispatch_class(%q) = %q, records.Class = %q", role, got, want)
		}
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
			for i, role := range []string{"implementer", "reviewer"} {
				got, err := st.RecordDispatch(ctx, projectKey, "kan-1", baseDispatch(role, "opus"))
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
			in.SessionToken, in.Notes = "mf-round-trip", "second fix round"
			got, err := st.RecordDispatch(ctx, projectKey, "kan-1", in)
			if err != nil {
				t.Fatalf("RecordDispatch: %v", err)
			}
			if got.Seq != 3 || got.TaskID != in.TaskID || got.Slot != in.Slot || got.CommitSHA != in.CommitSHA ||
				got.Outcome != in.Outcome || got.SessionToken != in.SessionToken || got.Notes != in.Notes ||
				got.Model != in.Model || !got.StartedAt.Equal(in.StartedAt) {
				t.Errorf("RecordDispatch returned %+v, want every field of %+v round-tripped", got, in)
			}
		}},
		{"a replayed dispatch key is one row", func(t *testing.T, projectKey string) {
			seedChange(t, st, projectKey, "kan-1")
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
			second := in
			second.Key = "task-7-implementer"
			if _, err := st.RecordDispatch(ctx, projectKey, "kan-1", second); err != nil {
				t.Fatalf("a different key: %v", err)
			}
			rec, err := st.RunRecord(ctx, projectKey, "kan-1")
			if err != nil || len(rec.Dispatches) != 2 {
				t.Fatalf("RunRecord: %d dispatches, err = %v, want 2", len(rec.Dispatches), err)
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
		{"a finding with no dispatch seq links to the one panel dispatch of its round and slot", func(t *testing.T, projectKey string) {
			seedChange(t, st, projectKey, "kan-1")
			for _, d := range []struct{ role, slot, key, token string }{
				{"panel-reviewer", "primary+principles", "panel-2-primary+principles", "s1"},
				{"panel-rerun", "principles", "panel-3-principles", "s1"},
				{"panel-reviewer", "principles", "panel-4-principles", "s1"},
				{"panel-reviewer", "principles", "panel-4-principles", "s2"},
			} {
				in := baseDispatch(d.role, "opus")
				in.Slot, in.Key, in.SessionToken = d.slot, d.key, d.token
				if _, err := st.RecordDispatch(ctx, projectKey, "kan-1", in); err != nil {
					t.Fatalf("RecordDispatch %s: %v", d.key, err)
				}
			}
			for _, tc := range []struct {
				ref   string
				round int
				want  string
			}{{"F1", 2, "1"}, {"F2", 3, "2"}, {"F3", 4, "<nil>"}, {"F4", 5, "<nil>"}} {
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
			bad.Status, bad.Category = "deferred cosmetic dead-code removal only", "cosmetic"
			if _, _, err := st.UpsertFinding(ctx, projectKey, "kan-1", bad); !errors.Is(err, store.ErrDeferredNotMinor) {
				t.Fatalf("deferred beside major: err = %v, want ErrDeferredNotMinor", err)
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
				ok.Severity, ok.Status, ok.Category = sev, "deferred cosmetic dead-code removal only", "cosmetic"
				if _, _, err := st.UpsertFinding(ctx, projectKey, "kan-1", ok); err != nil {
					t.Fatalf("deferred beside %q: %v", sev, err)
				}
			}
		}},
		{"RunRecord orders by seq and natural ref, and tells unknown from empty", func(t *testing.T, projectKey string) {
			seedChange(t, st, projectKey, "kan-1")
			for i, role := range []string{"implementer", "reviewer", "panel-fix"} {
				in := baseDispatch(role, "opus")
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
// re-end refusal, the repo-root foreign key, plan sessions, StageCompleted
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
		{"a token binds every run sharing it, once, and a bound token resolves at begin", func(t *testing.T, projectKey string) {
			seedChange(t, st, projectKey, "kan-1")
			var ids []int64
			for i, stage := range []string{"a", "b"} {
				in := baseBeginInput(projectKey, "kan-1", "/flow", stage)
				in.SessionID, in.SessionToken = nil, ptr("mf-bind")
				in.StartedAt = in.StartedAt.Add(time.Duration(i) * time.Hour)
				run, err := st.BeginStage(ctx, in)
				if err != nil {
					t.Fatalf("BeginStage %s: %v", stage, err)
				}
				ids = append(ids, run.ID)
			}
			tokens, err := st.UnresolvedSessionTokens(ctx)
			if err != nil {
				t.Fatalf("UnresolvedSessionTokens: %v", err)
			}
			var awaiting bool
			for _, tok := range tokens {
				awaiting = awaiting || tok == "mf-bind"
			}
			if !awaiting {
				t.Errorf("UnresolvedSessionTokens = %v, want mf-bind listed", tokens)
			}
			bound, err := st.BindSession(ctx, "mf-bind", "session-bound")
			if err != nil || bound != 2 {
				t.Fatalf("BindSession: bound = %d, err = %v, want 2", bound, err)
			}
			if again, err := st.BindSession(ctx, "mf-bind", "session-other"); err != nil || again != 0 {
				t.Errorf("second BindSession: bound = %d, err = %v, want 0 (one-way)", again, err)
			}
			for _, id := range ids {
				got, err := st.GetStageRun(ctx, id)
				if err != nil || got.SessionID == nil || *got.SessionID != "session-bound" {
					t.Errorf("run %d: SessionID = %v, err = %v, want session-bound", id, got.SessionID, err)
				}
			}
			late := baseBeginInput(projectKey, "kan-1", "/flow", "c")
			late.SessionID, late.SessionToken = nil, ptr("mf-bind")
			late.StartedAt = late.StartedAt.Add(3 * time.Hour)
			run, err := st.BeginStage(ctx, late)
			if err != nil || run.SessionID == nil || *run.SessionID != "session-bound" {
				t.Errorf("BeginStage on a bound token: SessionID = %v, err = %v, want session-bound", run.SessionID, err)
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
		{"repo_root must name one of the change's repos or be null", func(t *testing.T, projectKey string) {
			bare := baseChange(projectKey, "kan-bare")
			bare.Repos = nil
			if err := st.PutChange(ctx, bare); err != nil {
				t.Fatalf("PutChange: %v", err)
			}
			in := baseBeginInput(projectKey, "kan-bare", "/flow", "SDD + TDD per task")
			if _, err := st.BeginStage(ctx, in); err != nil {
				t.Fatalf("null repo_root without change_repos rows: %v", err)
			}
			withRepo := baseChange(projectKey, "kan-repo")
			withRepo.Repos = []store.Repo{{RepoRoot: "/repo/a"}}
			if err := st.PutChange(ctx, withRepo); err != nil {
				t.Fatalf("PutChange: %v", err)
			}
			in = baseBeginInput(projectKey, "kan-repo", "/flow", "SDD + TDD per task")
			in.RepoRoot = ptr("/repo/a")
			if _, err := st.BeginStage(ctx, in); err != nil {
				t.Fatalf("repo_root naming a change repo: %v", err)
			}
			in.RepoRoot = ptr("/repo/does-not-exist")
			if _, err := st.BeginStage(ctx, in); err == nil {
				t.Errorf("repo_root absent from change_repos was accepted, want a foreign-key rejection")
			}
		}},
		{"a plan session has no change and a jira key needs a project key", func(t *testing.T, projectKey string) {
			in := store.BeginStageInput{
				ProjectKey: projectKey, MainCheckoutPath: "/tmp/" + projectKey, JiraKey: "KAN-900",
				Harness: "claude-code", SessionToken: ptr("fp-plan-token"), Command: "/flow-plan",
				Stage: "plan.session", StartedAt: time.Date(2026, 9, 1, 10, 0, 0, 0, time.UTC),
			}
			run, err := st.BeginStage(ctx, in)
			if err != nil || run.ChangeID != 0 || run.Attempt != 1 {
				t.Fatalf("BeginStage plan session: %+v, err = %v, want attempt 1 with no change", run, err)
			}
			second, err := st.BeginStage(ctx, in)
			if err != nil || second.Attempt != 2 {
				t.Fatalf("second plan session: %+v, err = %v, want attempt 2", second, err)
			}
			if _, err := st.BindSession(ctx, "fp-plan-token", "sess-plan"); err != nil {
				t.Fatalf("BindSession: %v", err)
			}
			open, _, err := st.QueryStageRuns(ctx, store.Query{
				Filters: []store.Filter{
					{Field: "project_key", Op: store.OpEq, Value: projectKey},
					{Field: "jira_key", Op: store.OpEq, Value: "KAN-900"},
					{Field: "ended_at", Op: store.OpNull},
				},
				Sort:  []store.SortKey{{Field: "attempt", Desc: true}},
				Limit: 1,
			})
			if err != nil || len(open) != 1 || open[0].ID != second.ID || open[0].ChangeName != nil {
				t.Errorf("open plan session = %+v, err = %v, want the second row with a nil change name", open, err)
			}
			bad := baseBeginInput("", "", "/flow-plan", "plan.session")
			bad.JiraKey = "KAN-1"
			if _, err := st.BeginStage(ctx, bad); err == nil {
				t.Errorf("a jira key without a project key was accepted, want a refusal")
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
		{"the period is half-open and the same in every stage-run view", func(t *testing.T, projectKey string) {
			seedChange(t, st, projectKey, "kan-1")
			boundary := june.To
			costed(t, projectKey, "kan-1", "SDD + TDD per task", boundary, `{"cost_usd":1.0}`)
			before := store.Period{From: boundary.Add(-time.Hour), To: boundary}
			at := store.Period{From: boundary, To: boundary.Add(time.Hour)}
			views := map[string]func(p store.Period) (int, error){
				"cost-per-change": func(p store.Period) (int, error) {
					rows, err := st.CostPerChange(ctx, p, &projectKey, nil, nil)
					return len(rows), err
				},
				"stage-leaderboard": func(p store.Period) (int, error) {
					rows, err := st.StageLeaderboard(ctx, p, &projectKey, nil)
					return len(rows), err
				},
				"weekly-costs": func(p store.Period) (int, error) {
					rows, err := st.WeeklyCosts(ctx, p, &projectKey, nil)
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
			if rows, err := st.CostPerChange(ctx, empty, &projectKey, nil, nil); err != nil || len(rows) != 0 {
				t.Errorf("CostPerChange(empty period) = %d rows, err = %v, want none and no error", len(rows), err)
			}
		}},
		{"a two-repo change is one row with summed cost, and change alone filters", func(t *testing.T, projectKey string) {
			two := baseChange(projectKey, "kan-1")
			two.Repos = []store.Repo{{RepoRoot: "/repos/a"}, {RepoRoot: "/repos/b"}}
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

			rows, err := st.CostPerChange(ctx, june, &projectKey, nil, nil)
			if err != nil || len(rows) != 2 {
				t.Fatalf("CostPerChange = %d rows, err = %v, want one per change", len(rows), err)
			}
			rows, err = st.CostPerChange(ctx, june, &projectKey, nil, ptr("kan-1"))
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
			rows, err := st.CostPerChange(ctx, june, &projectKey, nil, nil)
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
			rows, err := st.StageLeaderboard(ctx, june, &projectKey, nil)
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
		ProjectKey:        projectKey,
		MainCheckoutPath:  "/Users/tweety53/Projects/" + projectKey,
		Name:              name,
		State:             store.StateStarted,
		Branch:            ptr("kan-16-flow-stats-app"),
		Worktrees:         json.RawMessage(`{"do":"/tmp/wt-do"}`),
		ArtifactURL:       ptr("https://claude.ai/artifacts/abc"),
		JiraIssue:         ptr("KAN-16"),
		PlanningEffort:    ptr("standard"),
		Models:            json.RawMessage(`{"implementer":"opus","panel":"sonnet"}`),
		ReviewPanelRoster: ptr("light"),
		PRURL:             ptr("https://github.com/example/agents/pull/1"),
		UpdatedAt:         time.Date(2026, 8, 13, 12, 0, 0, 0, time.UTC),
		UpdatedBy:         "flow-do",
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

	t.Run("repair writes", func(t *testing.T) {
		received := time.Date(2026, 10, 31, 10, 27, 31, 0, time.UTC)
		endedAt := time.Date(2026, 10, 31, 10, 28, 5, 0, time.UTC)
		if err := st.PutRequest(ctx, project, change, records.Request{N: 1, Title: "right", ReceivedAt: received, EndedAt: &endedAt, Outcome: "answered"}); err != nil {
			t.Fatalf("PutRequest overwrite: %v", err)
		}
		if err := st.PutRequest(ctx, project, change, records.Request{N: 31, Title: "moved", ReceivedAt: received, EndedAt: &endedAt, Outcome: "landed", CommitSHA: "c9", BaseSHA: "b9"}); err != nil {
			t.Fatalf("PutRequest insert: %v", err)
		}
		list, err := st.ListRequests(ctx, project, change)
		if err != nil {
			t.Fatalf("ListRequests: %v", err)
		}
		if r := list[0]; r.N != 1 || r.Title != "right" || r.Outcome != "answered" || r.CommitSHA != "" || !r.ReceivedAt.Equal(received) {
			t.Errorf("row 1 = %+v, want it overwritten whole", r)
		}
		if r := list[len(list)-1]; r.N != 31 || r.CommitSHA != "c9" {
			t.Errorf("last row = %+v, want the inserted request 31", r)
		}
		if err := st.PutRequest(ctx, project, change, records.Request{N: 2, Title: "t", ReceivedAt: received, EndedAt: &endedAt, Outcome: "landed"}); !errors.Is(err, store.ErrInvalidRequest) {
			t.Errorf("PutRequest landed with no commit: err = %v, want ErrInvalidRequest", err)
		}
		run, err := st.BeginStage(ctx, baseBeginInput(project, change, "/flow-interactive", "flow.sdd-tdd"))
		if err != nil {
			t.Fatalf("BeginStage: %v", err)
		}
		if err := st.SetStageRunRequest(ctx, run.ID, 0); !errors.Is(err, store.ErrInvalidRequest) {
			t.Errorf("SetStageRunRequest n 0: err = %v, want ErrInvalidRequest", err)
		}
		if err := st.SetStageRunRequest(ctx, -1, 7); err == nil {
			t.Error("SetStageRunRequest unknown id: err = nil, want an error")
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
		d.Key, d.AgentID = key, "inline"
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

	t.Run("a restamp replaces the cost", func(t *testing.T) {
		const doubled = `{"tokens":{"main":{"output":2000000}}}`
		agent := record("restamp-agent", opus+dispatchTokens[1:])
		inline := record("restamp-inline", opus+dispatchTokens[1:])
		price(t, agent)
		price(t, inline)
		if err := st.RestampDispatch(ctx, agent, "agent-x", json.RawMessage(doubled)); err != nil {
			t.Fatalf("RestampDispatch: %v", err)
		}
		if err := st.RestampInlineDispatch(ctx, inline, json.RawMessage(doubled)); err != nil {
			t.Fatalf("RestampInlineDispatch: %v", err)
		}
		wantCost(t, agent, 20)
		wantCost(t, inline, 20)
	})

	t.Run("a dropped row's tokens are priced on the kept row", func(t *testing.T) {
		keep := record("keep", `{"modelVersion":"claude-opus-5-5"}`)
		drop := record("drop", opus+dispatchTokens[1:])
		if err := st.DropDispatch(ctx, drop, keep); err != nil {
			t.Fatalf("DropDispatch: %v", err)
		}
		wantCost(t, keep, 10)
	})

	t.Run("a model-version backfill prices a row its label could not", func(t *testing.T) {
		id := record("backfill", dispatchTokens)
		agent := fmt.Sprintf("agent-backfill-%d", id)
		if _, err := pool.Exec(ctx, `UPDATE dispatches SET agent_id = $2 WHERE id = $1`, id, agent); err != nil {
			t.Fatalf("set agent: %v", err)
		}
		if _, err := st.BackfillModelVersions(ctx, func(a string) (string, bool) { return "claude-opus-5-5", a == agent }); err != nil {
			t.Fatalf("BackfillModelVersions: %v", err)
		}
		wantCost(t, id, 10)
	})

	t.Run("reprice-since fixes a stale cost and counts unpriceable rows", func(t *testing.T) {
		stale := record("reprice-stale", `{"modelVersion":"claude-opus-5-5","cost_usd":99,`+dispatchTokens[1:])
		priced, skipped, err := st.RepriceSince(ctx, firstRateFrom)
		if err != nil {
			t.Fatalf("RepriceSince: %v", err)
		}
		if priced < 1 || skipped < 1 {
			t.Errorf("RepriceSince = priced %d, skipped %d, want both at least 1", priced, skipped)
		}
		wantCost(t, stale, 10)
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
// disposition round-trips, a bad shape is refused and writes nothing, and a
// repeat of the same finding answers with its first row. A new finding rule
// adds a case here.
func TestSelfReviewFindings(t *testing.T) {
	t.Parallel()
	st, _, projectKey := newProjectStore(t)
	ctx := context.Background()

	t.Run("every disposition round-trips in order", func(t *testing.T) {
		three := 3
		in := []records.SelfReviewFinding{
			{Change: "kan-1", Angle: "myflow-fix", Note: "guard misses a case", Disposition: "fixed", Ref: "abc1234", BlastRadius: &three},
			{Change: "kan-1", Angle: "myflow-cost", Note: "needs a redesign", Disposition: "filed", Ref: "KAN-9"},
			{Change: "kan-1", Angle: "myflow-improvement", Note: "not worth it", Disposition: "declined"},
			{Change: "kan-1", Angle: "myflow-improvement", Note: "the panel caught it early", Disposition: "noted"},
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
			if (want.BlastRadius == nil) != (g.BlastRadius == nil) || (want.BlastRadius != nil && *g.BlastRadius != *want.BlastRadius) {
				t.Errorf("row %d: BlastRadius = %v, want %v", i, g.BlastRadius, want.BlastRadius)
			}
		}
	})

	t.Run("a bad shape is refused and writes nothing", func(t *testing.T) {
		const a, n = "myflow-fix", "a finding"
		negative := -1
		for name, f := range map[string]records.SelfReviewFinding{
			"unknown disposition": {Change: "kan-3", Angle: a, Note: n, Disposition: "bogus"},
			"fixed with a key":    {Change: "kan-3", Angle: a, Note: n, Disposition: "fixed", Ref: "KAN-9"},
			"fixed with no ref":   {Change: "kan-3", Angle: a, Note: n, Disposition: "fixed"},
			"filed with a sha":    {Change: "kan-3", Angle: a, Note: n, Disposition: "filed", Ref: "abc1234"},
			"declined with a ref": {Change: "kan-3", Angle: a, Note: n, Disposition: "declined", Ref: "KAN-9"},
			"empty angle":         {Change: "kan-3", Note: n, Disposition: "declined"},
			"empty note":          {Change: "kan-3", Angle: a, Disposition: "declined"},
			"empty change":        {Angle: a, Note: n, Disposition: "declined"},
			"negative blast":      {Change: "kan-3", Angle: a, Note: n, Disposition: "declined", BlastRadius: &negative},
		} {
			if _, err := st.RecordSelfReviewFinding(ctx, projectKey, f); !errors.Is(err, store.ErrSelfReviewFindingInvalid) {
				t.Errorf("%s: err = %v, want ErrSelfReviewFindingInvalid", name, err)
			}
		}
		if got, err := st.ListSelfReviewFindings(ctx, projectKey, "kan-3"); err != nil || len(got) != 0 {
			t.Errorf("refused writes stored %+v, %v", got, err)
		}
	})

	t.Run("a repeat answers with the first row and fills a blast radius", func(t *testing.T) {
		one := 1
		writes := []records.SelfReviewFinding{
			{Change: "kan-4", Angle: "flow-fix", Note: "the landing's own row", Disposition: "fixed", Ref: "14a900ef"},
			{Change: "kan-4", Angle: "flow-fix", Note: "the landing's own row", Disposition: "fixed", Ref: "14a900ef", BlastRadius: &one},
			{Change: "kan-4", Angle: "flow-fix", Note: "the landing's own row", Disposition: "fixed", Ref: "b0d0cdd5"},
			{Change: "kan-4", Angle: "flow-cost", Note: "an observation", Disposition: "noted"},
			{Change: "kan-4", Angle: "flow-cost", Note: "an observation", Disposition: "noted"},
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
		if got[0].BlastRadius == nil || *got[0].BlastRadius != 1 {
			t.Errorf("first row's blast radius = %v, want 1 from the repeat", got[0].BlastRadius)
		}
	})
}
