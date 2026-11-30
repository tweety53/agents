package store_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/tweety53/agents/stats/internal/api"
	"github.com/tweety53/agents/stats/internal/harvest"
	"github.com/tweety53/agents/stats/internal/records"
	"github.com/tweety53/agents/stats/internal/store"
)

// newRecordStore returns a freshly-migrated store together with a raw pool
// onto the same database. It composes the package's existing fixture
// (newTestDatabase, store.Open, RunMigrations) rather than introducing a
// second one -- the same shape TestSupersedeIndexExists already builds
// inline, factored out here because three of this file's cases need it.
//
// The raw pool exists because *store.Store deliberately exposes no
// raw-query escape hatch (store.go's package doc, "the only package in this
// module that builds SQL"), and three facts these tests assert are not
// reachable through the typed API at all: what schema_migrations recorded,
// which constraint a duplicate ref violates, and what a finding's own
// dispatch_id column holds -- the last of which the wire type reports back
// as a seq, never as the row id it is stored under.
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

// baseDispatch is the minimal valid dispatch every case in this file
// starts from: the columns the schema marks NOT NULL and nothing else, so
// a case that cares about task, slot or commit sets only what it is about.
// Seq is deliberately left zero -- RecordDispatch allocates it, and a
// caller-supplied value is ignored.
func baseDispatch(role, model string) records.Dispatch {
	return records.Dispatch{
		Role:      role,
		Model:     model,
		StartedAt: time.Date(2026, 8, 22, 9, 0, 0, 0, time.UTC),
	}
}

// baseFinding is the minimal valid finding: every NOT NULL column of the
// findings table, with the optional location and reproducer left unset.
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

// TestRunRecordsMigrationAppliesTwiceIdempotently pins that this change
// adds exactly one migration file and that applying it twice records it
// once -- the same guarantee TestMigrationsAreIdempotent makes for the set
// as a whole, asserted here for the file this change adds so that a later
// edit splitting it in two, or making its DDL non-repeatable, fails at the
// migration rather than at whichever method first touches a half-created
// table.
//
// The count is asserted as "exactly one filename beginning 0010_" rather
// than as a literal total, so migration 0011 does not have to edit this
// test to add a table this change knows nothing about.
func TestRunRecordsMigrationAppliesTwiceIdempotently(t *testing.T) {
	t.Parallel()
	st, pool := newRecordStore(t)
	ctx := context.Background()

	if err := st.RunMigrations(ctx); err != nil {
		t.Fatalf("second RunMigrations call: %v", err)
	}

	var recorded int
	if err := pool.QueryRow(ctx,
		"SELECT count(*) FROM schema_migrations WHERE filename LIKE '0010\\_%'",
	).Scan(&recorded); err != nil {
		t.Fatalf("count schema_migrations rows for this change's migration: %v", err)
	}
	if recorded != 1 {
		t.Errorf("schema_migrations holds %d rows for 0010_*, want exactly 1 after two runs", recorded)
	}

	total, err := st.MigrationCount(ctx)
	if err != nil {
		t.Fatalf("count schema_migrations rows: %v", err)
	}
	want, err := store.EmbeddedMigrationCount()
	if err != nil {
		t.Fatalf("count embedded migration files: %v", err)
	}
	if total != want {
		t.Errorf("schema_migrations has %d rows after two runs, want %d (one per embedded migration file)", total, want)
	}

	for _, table := range []string{"dispatches", "findings"} {
		var exists bool
		if err := pool.QueryRow(ctx,
			"SELECT EXISTS (SELECT 1 FROM information_schema.tables WHERE table_name = $1)", table,
		).Scan(&exists); err != nil {
			t.Fatalf("check for table %s: %v", table, err)
		}
		if !exists {
			t.Errorf("table %s does not exist after the migration ran", table)
		}
	}
}

// TestRecordDispatchAllocatesSeqPerChange asserts the delta spec's "the
// append order SHALL be unique per change": the series restarts for a
// second change rather than being one global counter, so a change's own
// record reads 1, 2, 3 no matter what else the store holds.
func TestRecordDispatchAllocatesSeqPerChange(t *testing.T) {
	t.Parallel()
	st, _ := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-record-seq-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")
	seedChange(t, st, projectKey, "kan-2")

	first, err := st.RecordDispatch(ctx, projectKey, "kan-1", baseDispatch("implementer", "opus"))
	if err != nil {
		t.Fatalf("first RecordDispatch: %v", err)
	}
	if first.Seq != 1 {
		t.Errorf("first RecordDispatch seq = %d, want 1", first.Seq)
	}

	second, err := st.RecordDispatch(ctx, projectKey, "kan-1", baseDispatch("reviewer", "sonnet"))
	if err != nil {
		t.Fatalf("second RecordDispatch: %v", err)
	}
	if second.Seq != 2 {
		t.Errorf("second RecordDispatch seq = %d, want 2", second.Seq)
	}

	other, err := st.RecordDispatch(ctx, projectKey, "kan-2", baseDispatch("implementer", "opus"))
	if err != nil {
		t.Fatalf("RecordDispatch for a second change: %v", err)
	}
	if other.Seq != 1 {
		t.Errorf("RecordDispatch seq for a second change = %d, want 1 (seq is per change, not global)", other.Seq)
	}

	// Every recorded field comes back on the row the caller is handed, so
	// a caller never has to re-read to learn what it just wrote.
	in := baseDispatch("panel-fix", "unknown (agent-defined)")
	in.TaskID = "3.1"
	in.Slot = "principles"
	in.CommitSHA = "abc1234"
	in.Outcome = "completed"
	in.SessionToken = "mf-record-dispatch-round-trip"
	in.Notes = "second fix round"
	got, err := st.RecordDispatch(ctx, projectKey, "kan-1", in)
	if err != nil {
		t.Fatalf("RecordDispatch with every optional field: %v", err)
	}
	if got.Seq != 3 {
		t.Errorf("seq = %d, want 3", got.Seq)
	}
	if got.TaskID != in.TaskID || got.Slot != in.Slot || got.Role != in.Role ||
		got.CommitSHA != in.CommitSHA || got.Outcome != in.Outcome ||
		got.SessionToken != in.SessionToken || got.Notes != in.Notes {
		t.Errorf("RecordDispatch returned %+v, want every field of %+v round-tripped", got, in)
	}
	// The model is recorded intent, stored verbatim: a slot whose model the
	// dispatcher cannot read records this literal, and the store must never
	// normalise it into something that looks like a real slug.
	if got.Model != "unknown (agent-defined)" {
		t.Errorf("Model = %q, want the literal %q stored verbatim", got.Model, "unknown (agent-defined)")
	}
	if !got.StartedAt.Equal(in.StartedAt) {
		t.Errorf("StartedAt = %v, want %v", got.StartedAt, in.StartedAt)
	}
}

// TestConcurrentRecordDispatchDoesNotCollide is the case that stops
// RecordDispatch being written as a read-then-insert. Sixteen writers race
// for one change; the delta spec requires that both rows exist with
// distinct append positions and neither has overwritten the other, so
// sixteen rows must carry sixteen distinct seq values -- the same shape
// TestConcurrentBeginStageDoesNotCollide already asserts for attempt
// allocation.
func TestConcurrentRecordDispatchDoesNotCollide(t *testing.T) {
	t.Parallel()
	st, _ := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-record-concurrent-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")

	const writers = 16

	var wg sync.WaitGroup
	seqs := make([]int, writers)
	errs := make([]error, writers)

	for i := range writers {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			callCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
			defer cancel()

			got, err := st.RecordDispatch(callCtx, projectKey, "kan-1", baseDispatch("implementer", "opus"))
			errs[i] = err
			if err == nil {
				seqs[i] = got.Seq
			}
		}(i)
	}
	wg.Wait()

	seen := make(map[int]int)
	for i, err := range errs {
		if err != nil {
			t.Fatalf("writer %d: RecordDispatch: %v", i, err)
		}
		seen[seqs[i]]++
	}
	for seq := 1; seq <= writers; seq++ {
		if seen[seq] != 1 {
			t.Errorf("seq %d was allocated %d times, want exactly 1", seq, seen[seq])
		}
	}
	if len(seen) != writers {
		t.Errorf("got %d distinct seq values, want %d", len(seen), writers)
	}

	rec, err := st.RunRecord(ctx, projectKey, "kan-1")
	if err != nil {
		t.Fatalf("RunRecord: %v", err)
	}
	if len(rec.Dispatches) != writers {
		t.Errorf("RunRecord returned %d dispatches, want %d -- a lost race overwrote a row", len(rec.Dispatches), writers)
	}
}

// TestUpsertFindingRefusesADuplicateRef asserts the delta spec's "a
// finding's reference SHALL be unique per change, not per round": a second
// write for F1 updates the row rather than appending a second one, so the
// record of a change's findings is never cumulative.
//
// The second half asserts the constraint name itself, through a raw insert
// that bypasses the upsert. UpsertFinding keys its ON CONFLICT on that
// exact name rather than on a column list, so the name is part of this
// change's contract with Postgres, not an incidental identifier Postgres
// picked -- an edit renaming it would otherwise fail nowhere until a real
// concurrent write lost a row.
// TestUpsertFindingDeferredMinorOnly pins the raise-path half of the
// Minor-only rule (KAN-508's F5, review panel round 0): SetFindingStatus
// refuses a deferral beside any severity but Minor, and the raise path
// must refuse the identical shape, or a finding recorded deferred beside
// Critical lands in the store and the SPA's deferred-Minor numerator
// silently counts it. Severity matches case-insensitively, the update
// path's own ILIKE rule, so a lowercase "minor" is still Minor.
func TestUpsertFindingDeferredMinorOnly(t *testing.T) {
	t.Parallel()
	st, pool := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-record-deferred-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")

	critical := baseFinding("F1", 0)
	critical.Status = "deferred cosmetic dead-code removal only"
	critical.Category = "cosmetic"
	_, _, err := st.UpsertFinding(ctx, projectKey, "kan-1", critical)
	if !errors.Is(err, store.ErrDeferredNotMinor) {
		t.Fatalf("UpsertFinding deferred beside Critical: err = %v, want store.ErrDeferredNotMinor", err)
	}
	// The refusal must leave no row behind. The upsert is a single
	// autocommit statement, so a guard moved after the statement would
	// still return this error -- while the deferred-Critical row the
	// guard exists to keep out of the deferred-Minor numerator had
	// already landed. F9, mutation fix re-run 1: asserting only the
	// error let exactly that mutant survive.
	var landed int
	if err := pool.QueryRow(ctx,
		"SELECT count(*) FROM findings f JOIN changes c ON c.id = f.change_id WHERE c.project_key = $1 AND f.ref = $2",
		projectKey, "F1",
	).Scan(&landed); err != nil {
		t.Fatalf("count findings after the refused deferral: %v", err)
	}
	if landed != 0 {
		t.Fatalf("findings rows for the refused ref = %d, want 0 -- the refusal must leave nothing behind", landed)
	}

	minor := baseFinding("F2", 0)
	minor.Severity = "Minor"
	minor.Status = "deferred cosmetic dead-code removal only"
	minor.Category = "cosmetic"
	if _, _, err := st.UpsertFinding(ctx, projectKey, "kan-1", minor); err != nil {
		t.Fatalf("UpsertFinding deferred beside Minor: %v", err)
	}

	lowercase := baseFinding("F3", 0)
	lowercase.Severity = "minor"
	lowercase.Status = "deferred doc wording only"
	lowercase.Category = "doc-only"
	if _, _, err := st.UpsertFinding(ctx, projectKey, "kan-1", lowercase); err != nil {
		t.Fatalf("UpsertFinding deferred beside lowercase minor: %v -- severity is matched case-insensitively, the update path's own rule", err)
	}
}

func TestUpsertFindingRefusesADuplicateRef(t *testing.T) {
	t.Parallel()
	st, pool := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-record-finding-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")

	_, created, err := st.UpsertFinding(ctx, projectKey, "kan-1", baseFinding("F1", 0))
	if err != nil {
		t.Fatalf("first UpsertFinding: %v", err)
	}
	if !created {
		t.Error("first UpsertFinding reported the row as updated, want created -- the API answers 201 on this")
	}

	second := baseFinding("F1", 1)
	second.Note = "restated after the fix round re-read the handler"
	second.Severity = "minor"
	got, created, err := st.UpsertFinding(ctx, projectKey, "kan-1", second)
	if err != nil {
		t.Fatalf("second UpsertFinding for the same ref: %v", err)
	}
	if created {
		t.Error("second UpsertFinding for the same ref reported the row as created, want updated -- the API answers 200 on this")
	}
	if got.Note != second.Note || got.Severity != second.Severity || got.Round != second.Round {
		t.Errorf("UpsertFinding returned %+v, want the second write's own values %+v", got, second)
	}

	rec, err := st.RunRecord(ctx, projectKey, "kan-1")
	if err != nil {
		t.Fatalf("RunRecord: %v", err)
	}
	if len(rec.Findings) != 1 {
		t.Fatalf("RunRecord returned %d findings, want exactly 1 -- the second write appended instead of updating", len(rec.Findings))
	}
	if rec.Findings[0].Note != second.Note {
		t.Errorf("stored note = %q, want the second write's %q", rec.Findings[0].Note, second.Note)
	}

	var changeID int64
	if err := pool.QueryRow(ctx,
		"SELECT id FROM changes WHERE project_key = $1 AND name = $2", projectKey, "kan-1",
	).Scan(&changeID); err != nil {
		t.Fatalf("look up change id: %v", err)
	}
	_, err = pool.Exec(ctx, `
		INSERT INTO findings (change_id, ref, round, slot, severity, note, status)
		VALUES ($1, 'F1', 2, 'principles', 'major', 'a raw insert bypassing the upsert', 'open')
	`, changeID)
	if err == nil {
		t.Fatal("a raw insert of a duplicate ref succeeded, want a unique violation")
	}
	if !strings.Contains(err.Error(), "findings_ref_key") {
		t.Errorf("duplicate-ref error = %v, want it to name the constraint findings_ref_key", err)
	}
}

// warmUp opens the store pool's connections before a concurrency case
// measures anything, by firing n concurrent reads and waiting for them.
// A pool that has not yet dialled serialises the writers behind
// connection setup, which is exactly the interleaving a snapshot race
// needs and does not get.
func warmUp(t *testing.T, st *store.Store, projectKey string, n int) {
	t.Helper()

	var wg sync.WaitGroup
	ready := make(chan struct{})
	for range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-ready
			if _, err := st.RunRecord(context.Background(), projectKey, "kan-1"); err != nil {
				t.Errorf("warm-up RunRecord: %v", err)
			}
		}()
	}
	close(ready)
	wg.Wait()
}

// TestConcurrentUpsertFindingReportsCreatedExactlyOnce is the case that
// stops the created flag being read from a snapshot the conflict
// resolution never re-evaluates. Twenty writers race to be the first to
// record F1 for a change that holds no finding at all; exactly one of them
// inserted the row, so exactly one may report created.
//
// A statement-start CTE lookup fails this: every writer whose snapshot
// predates the winning insert sees no row and reports created, so the API
// answers 201 Created several times for one ref -- the exact ambiguity the
// flag exists to remove. RETURNING (xmax = 0) is per-row and evaluated at
// write time instead, so it reports what conflict resolution actually did.
//
// It is the same shape TestConcurrentRecordDispatchDoesNotCollide uses for
// seq allocation, against a real database because the race is Postgres's
// snapshot semantics and nothing else can exhibit it.
func TestConcurrentUpsertFindingReportsCreatedExactlyOnce(t *testing.T) {
	t.Parallel()
	st, _ := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-record-finding-concurrent-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")

	const writers = 20

	var wg sync.WaitGroup
	createds := make([]bool, writers)
	errs := make([]error, writers)

	// The writers wait on one barrier and are released together. Without
	// it they start as the loop schedules them, each one's statement
	// beginning after the previous has committed, and a snapshot race
	// that needs overlapping statements reproduces only occasionally.
	// The warm-up round before it opens the pool's connections first, so
	// the barrier releases writers that are ready to send rather than
	// writers that must still dial Postgres one after another.
	warmUp(t, st, projectKey, writers)
	ready := make(chan struct{})

	for i := range writers {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			callCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
			defer cancel()

			<-ready
			_, created, err := st.UpsertFinding(callCtx, projectKey, "kan-1", baseFinding("F1", i))
			errs[i] = err
			createds[i] = created
		}(i)
	}
	close(ready)
	wg.Wait()

	inserts := 0
	for i, err := range errs {
		if err != nil {
			t.Fatalf("writer %d: UpsertFinding: %v", i, err)
		}
		if createds[i] {
			inserts++
		}
	}
	if inserts != 1 {
		t.Errorf("%d of %d concurrent writers reported created, want exactly 1 -- the API would answer 201 Created %d times for one ref", inserts, writers, inserts)
	}

	rec, err := st.RunRecord(ctx, projectKey, "kan-1")
	if err != nil {
		t.Fatalf("RunRecord: %v", err)
	}
	if len(rec.Findings) != 1 {
		t.Errorf("RunRecord returned %d findings, want exactly 1", len(rec.Findings))
	}
}

// TestSetFindingStatusUpdatesInPlace asserts the delta spec's fix-round
// scenario: F1's single row has its status updated, the change still holds
// exactly one row for F1, and nothing else about the finding moves --
// status is the only column a fix round may rewrite.
func TestSetFindingStatusUpdatesInPlace(t *testing.T) {
	t.Parallel()
	st, _ := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-record-status-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")

	in := baseFinding("F1", 0)
	in.Location = "internal/api/records.go:42"
	in.Reproducer = "cd stats && go test ./internal/api -run RecordDispatch"
	before, _, err := st.UpsertFinding(ctx, projectKey, "kan-1", in)
	if err != nil {
		t.Fatalf("UpsertFinding: %v", err)
	}

	if err := st.SetFindingStatus(ctx, projectKey, "kan-1", "F1", "fixed", ""); err != nil {
		t.Fatalf("SetFindingStatus: %v", err)
	}

	rec, err := st.RunRecord(ctx, projectKey, "kan-1")
	if err != nil {
		t.Fatalf("RunRecord: %v", err)
	}
	if len(rec.Findings) != 1 {
		t.Fatalf("RunRecord returned %d findings, want exactly 1", len(rec.Findings))
	}
	after := rec.Findings[0]
	if after.Status != "fixed" {
		t.Errorf("status = %q, want fixed", after.Status)
	}
	want := before
	want.Status = "fixed"
	if after != want {
		t.Errorf("finding after SetFindingStatus = %+v, want only its status changed from %+v", after, before)
	}

	err = st.SetFindingStatus(ctx, projectKey, "kan-1", "F9", "fixed", "")
	if !errors.Is(err, store.ErrFindingNotFound) {
		t.Errorf("SetFindingStatus for an unknown ref = %v, want ErrFindingNotFound so the API can answer 404 rather than 500", err)
	}
}

// TestSetFindingStatusDeferredMinorOnly pins design.md's `deferred <reason>`
// section against the real store, not a hand-built mock: a Major finding is
// refused with ErrDeferredNotMinor and its status is left untouched, while a
// Minor finding is deferred successfully.
func TestSetFindingStatusDeferredMinorOnly(t *testing.T) {
	t.Parallel()
	st, _ := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-record-status-deferred-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")

	major := baseFinding("F1", 0)
	major.Severity = "Major"
	if _, _, err := st.UpsertFinding(ctx, projectKey, "kan-1", major); err != nil {
		t.Fatalf("UpsertFinding F1: %v", err)
	}

	minor := baseFinding("F2", 0)
	minor.Severity = "Minor"
	if _, _, err := st.UpsertFinding(ctx, projectKey, "kan-1", minor); err != nil {
		t.Fatalf("UpsertFinding F2: %v", err)
	}

	err := st.SetFindingStatus(ctx, projectKey, "kan-1", "F1", "deferred cosmetic", "")
	if !errors.Is(err, store.ErrDeferredNotMinor) {
		t.Errorf("SetFindingStatus(deferred) on a Major finding = %v, want ErrDeferredNotMinor", err)
	}

	rec, err := st.RunRecord(ctx, projectKey, "kan-1")
	if err != nil {
		t.Fatalf("RunRecord: %v", err)
	}
	for _, f := range rec.Findings {
		if f.Ref == "F1" && f.Status != "open" {
			t.Errorf("F1 status = %q after a refused deferral, want unchanged (open)", f.Status)
		}
	}

	if err := st.SetFindingStatus(ctx, projectKey, "kan-1", "F2", "deferred cosmetic", ""); err != nil {
		t.Fatalf("SetFindingStatus(deferred) on a Minor finding: %v", err)
	}
	rec, err = st.RunRecord(ctx, projectKey, "kan-1")
	if err != nil {
		t.Fatalf("RunRecord: %v", err)
	}
	for _, f := range rec.Findings {
		if f.Ref == "F2" && f.Status != "deferred cosmetic" {
			t.Errorf("F2 status = %q, want %q", f.Status, "deferred cosmetic")
		}
	}
}

// TestSetFindingStatusDeferredAcceptsLowercaseMinor pins that the deferred
// guard matches severity case-insensitively, the same convention this
// package's Reviewers/Decisions queries already apply (severity is free
// text a caller writes verbatim -- records_test.go's own fixtures use both
// "important" and "Important"). A finding recorded with lowercase "minor"
// is genuinely Minor and must be deferrable, not refused with
// ErrDeferredNotMinor.
func TestSetFindingStatusDeferredAcceptsLowercaseMinor(t *testing.T) {
	t.Parallel()
	st, _ := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-record-status-deferred-case-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")

	lower := baseFinding("F1", 0)
	lower.Severity = "minor"
	if _, _, err := st.UpsertFinding(ctx, projectKey, "kan-1", lower); err != nil {
		t.Fatalf("UpsertFinding F1: %v", err)
	}

	if err := st.SetFindingStatus(ctx, projectKey, "kan-1", "F1", "deferred cosmetic", ""); err != nil {
		t.Fatalf("SetFindingStatus(deferred) on a lowercase-minor finding: %v", err)
	}

	rec, err := st.RunRecord(ctx, projectKey, "kan-1")
	if err != nil {
		t.Fatalf("RunRecord: %v", err)
	}
	for _, f := range rec.Findings {
		if f.Ref == "F1" && f.Status != "deferred cosmetic" {
			t.Errorf("F1 status = %q, want %q", f.Status, "deferred cosmetic")
		}
	}
}

// TestWithdrawnStatusCarriesAReason pins the withdrawal half of the
// finding-status contract (KAN-791): a finding leaves the board only into
// `fixed` or `withdrawn <reason>`, so a bare `withdrawn` -- the word with
// no reason after it, or only whitespace -- names nothing a reader could
// act on and is refused by both write paths, the CLI's validateFindingStatus
// mirrored where the CLI cannot reach: an HTTP write and a journalled
// replay land here, not in the validator. A reasoned withdrawal succeeds on
// both paths, so the refusal is about the missing reason and nothing else.
func TestWithdrawnStatusCarriesAReason(t *testing.T) {
	t.Parallel()
	st, pool := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-record-withdrawn-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")

	open := baseFinding("F1", 0)
	if _, _, err := st.UpsertFinding(ctx, projectKey, "kan-1", open); err != nil {
		t.Fatalf("UpsertFinding F1: %v", err)
	}

	for _, status := range []string{"withdrawn", "withdrawn   "} {
		err := st.SetFindingStatus(ctx, projectKey, "kan-1", "F1", status, "")
		if !errors.Is(err, store.ErrWithdrawnReasonMissing) {
			t.Errorf("SetFindingStatus(%q) = %v, want ErrWithdrawnReasonMissing", status, err)
		}
	}
	// The refusal must leave no rewrite behind -- the same
	// no-row-after-refusal rule TestUpsertFindingDeferredMinorOnly's F9
	// mutation fix states for the deferred path.
	rec, err := st.RunRecord(ctx, projectKey, "kan-1")
	if err != nil {
		t.Fatalf("RunRecord after the refused withdrawals: %v", err)
	}
	for _, f := range rec.Findings {
		if f.Ref == "F1" && f.Status != "open" {
			t.Errorf("F1 status = %q after a refused bare withdrawal, want unchanged (open)", f.Status)
		}
	}

	bare := baseFinding("F2", 0)
	bare.Status = "withdrawn"
	if _, _, err := st.UpsertFinding(ctx, projectKey, "kan-1", bare); !errors.Is(err, store.ErrWithdrawnReasonMissing) {
		t.Errorf("UpsertFinding with a bare withdrawn status: err = %v, want ErrWithdrawnReasonMissing", err)
	}
	var landed int
	if err := pool.QueryRow(ctx,
		"SELECT count(*) FROM findings f JOIN changes c ON c.id = f.change_id WHERE c.project_key = $1 AND f.ref = $2",
		projectKey, "F2",
	).Scan(&landed); err != nil {
		t.Fatalf("count findings after the refused raise: %v", err)
	}
	if landed != 0 {
		t.Fatalf("findings rows for the refused ref = %d, want 0 -- the refusal must leave nothing behind", landed)
	}

	if err := st.SetFindingStatus(ctx, projectKey, "kan-1", "F1", "withdrawn the fix is deliberately elsewhere", ""); err != nil {
		t.Errorf("SetFindingStatus with a reasoned withdrawal: %v", err)
	}
	reasoned := baseFinding("F3", 0)
	reasoned.Status = "withdrawn the defect was a missing test, not source"
	if _, _, err := st.UpsertFinding(ctx, projectKey, "kan-1", reasoned); err != nil {
		t.Errorf("UpsertFinding with a reasoned withdrawal: %v", err)
	}
}

// TestMergeDispatchMetricsDeepMerges pins that a dispatch's metrics bag is
// merged recursively, not concatenated: a top-level `||` loses "input"
// here, which is exactly the defect jsonb_deep_merge already exists to
// prevent for stage_runs.metrics. The harvester writes this bag in more
// than one pass, so a shallow merge would discard whatever an earlier pass
// recorded under the same parent.
//
// The third merge pins the half a recursive merge alone does not give: the
// harvester sends a per-batch *delta*, so a figure this bag already holds
// must be added to, never replaced. jsonb_deep_merge would leave "input"
// at 4 below rather than 14 -- a dispatch spanning two harvest cycles
// silently reduced to whichever batch landed last.
func TestMergeDispatchMetricsDeepMerges(t *testing.T) {
	t.Parallel()
	st, _ := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-record-metrics-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")

	recorded, err := st.RecordDispatch(ctx, projectKey, "kan-1", baseDispatch("implementer", "opus"))
	if err != nil {
		t.Fatalf("RecordDispatch: %v", err)
	}
	dispatchID := recorded.ID

	if err := st.MergeDispatchMetrics(ctx, dispatchID, json.RawMessage(`{"tokens":{"input":10}}`)); err != nil {
		t.Fatalf("first MergeDispatchMetrics: %v", err)
	}
	if err := st.MergeDispatchMetrics(ctx, dispatchID, json.RawMessage(`{"tokens":{"output":5}}`)); err != nil {
		t.Fatalf("second MergeDispatchMetrics: %v", err)
	}

	rec, err := st.RunRecord(ctx, projectKey, "kan-1")
	if err != nil {
		t.Fatalf("RunRecord: %v", err)
	}
	if len(rec.Dispatches) != 1 {
		t.Fatalf("RunRecord returned %d dispatches, want 1", len(rec.Dispatches))
	}
	if !jsonEqual(t, rec.Dispatches[0].Metrics, json.RawMessage(`{"tokens":{"input":10,"output":5}}`)) {
		t.Errorf("metrics = %s, want both nested keys to survive the second merge", rec.Dispatches[0].Metrics)
	}

	if err := st.MergeDispatchMetrics(ctx, dispatchID, json.RawMessage(`{"tokens":{"input":4}}`)); err != nil {
		t.Fatalf("third MergeDispatchMetrics: %v", err)
	}
	rec, err = st.RunRecord(ctx, projectKey, "kan-1")
	if err != nil {
		t.Fatalf("RunRecord after the third merge: %v", err)
	}
	if !jsonEqual(t, rec.Dispatches[0].Metrics, json.RawMessage(`{"tokens":{"input":14,"output":5}}`)) {
		t.Errorf("metrics = %s, want input summed to 14: the harvester sends a batch delta, not a total", rec.Dispatches[0].Metrics)
	}

	if err := st.MergeDispatchMetrics(ctx, dispatchID, nil); !errors.Is(err, store.ErrNilMetricsPatch) {
		t.Errorf("MergeDispatchMetrics with a nil patch = %v, want ErrNilMetricsPatch refused in Go rather than a NOT NULL violation", err)
	}

	if err := st.MergeDispatchMetrics(ctx, dispatchID+9999, json.RawMessage(`{"tokens":{"input":1}}`)); err == nil {
		t.Error("MergeDispatchMetrics for an unknown dispatch id succeeded, want an error naming the missing row")
	}
}

// TestRunRecordOrdersDispatchesAndFindings pins the order a render reads.
// Both are written here out of order on purpose: a record whose order came
// from insertion time rather than from seq and ref would pass a test that
// wrote them in order and fail the moment a journalled write replayed late.
// smoke: core — a run record reads back in write order
func TestRunRecordOrdersDispatchesAndFindings(t *testing.T) {
	t.Parallel()
	st, _ := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-record-order-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")

	for i, role := range []string{"implementer", "reviewer", "panel-fix"} {
		in := baseDispatch(role, "opus")
		// Later-recorded dispatches carry earlier start instants, so an
		// ORDER BY started_at would come back reversed.
		in.StartedAt = time.Date(2026, 8, 22, 9, 0, 0, 0, time.UTC).Add(time.Duration(-i) * time.Hour)
		if _, err := st.RecordDispatch(ctx, projectKey, "kan-1", in); err != nil {
			t.Fatalf("RecordDispatch %s: %v", role, err)
		}
	}

	for _, ref := range []string{"F3", "F1", "F2"} {
		if _, _, err := st.UpsertFinding(ctx, projectKey, "kan-1", baseFinding(ref, 0)); err != nil {
			t.Fatalf("UpsertFinding %s: %v", ref, err)
		}
	}

	rec, err := st.RunRecord(ctx, projectKey, "kan-1")
	if err != nil {
		t.Fatalf("RunRecord: %v", err)
	}
	if rec.Change != "kan-1" {
		t.Errorf("Run.Change = %q, want kan-1", rec.Change)
	}

	wantSeqs := []int{1, 2, 3}
	gotSeqs := make([]int, 0, len(rec.Dispatches))
	for _, d := range rec.Dispatches {
		gotSeqs = append(gotSeqs, d.Seq)
	}
	if fmt.Sprint(gotSeqs) != fmt.Sprint(wantSeqs) {
		t.Errorf("dispatch seqs = %v, want %v (seq order)", gotSeqs, wantSeqs)
	}

	wantRefs := []string{"F1", "F2", "F3"}
	gotRefs := make([]string, 0, len(rec.Findings))
	for _, f := range rec.Findings {
		gotRefs = append(gotRefs, f.Ref)
	}
	if fmt.Sprint(gotRefs) != fmt.Sprint(wantRefs) {
		t.Errorf("finding refs = %v, want %v (ref order)", gotRefs, wantRefs)
	}

	// A change the store has never heard of is a distinct condition from a
	// change holding no rows: the former is ErrChangeNotFound, the latter
	// an empty record with no error, which is what lets a render report
	// "no rows for this change" rather than a failure.
	if _, err := st.RunRecord(ctx, projectKey, "kan-does-not-exist"); !errors.Is(err, store.ErrChangeNotFound) {
		t.Errorf("RunRecord for an unknown change = %v, want ErrChangeNotFound", err)
	}
	seedChange(t, st, projectKey, "kan-empty")
	empty, err := st.RunRecord(ctx, projectKey, "kan-empty")
	if err != nil {
		t.Fatalf("RunRecord for a change with no rows: %v", err)
	}
	if len(empty.Dispatches) != 0 || len(empty.Findings) != 0 {
		t.Errorf("RunRecord for a change with no rows = %+v, want an empty record", empty)
	}
}

// TestRunRecordOrdersFindingsNaturally is the case that stops the finding
// order being written as a plain lexical sort. `ORDER BY ref` alone
// returns F1, F10, F2, so a panel that raised ten findings would render
// its tenth between its first and its second -- an order no reader would
// read as an accident of collation rather than as the order the panel
// actually worked in.
//
// The refs are written out of order on purpose, so an implementation that
// happened to return insertion order could not pass by coincidence.
func TestRunRecordOrdersFindingsNaturally(t *testing.T) {
	t.Parallel()
	st, _ := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-record-natural-order-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")

	for _, ref := range []string{"F10", "F2", "F1"} {
		if _, _, err := st.UpsertFinding(ctx, projectKey, "kan-1", baseFinding(ref, 0)); err != nil {
			t.Fatalf("UpsertFinding %s: %v", ref, err)
		}
	}

	rec, err := st.RunRecord(ctx, projectKey, "kan-1")
	if err != nil {
		t.Fatalf("RunRecord: %v", err)
	}
	gotRefs := make([]string, 0, len(rec.Findings))
	for _, f := range rec.Findings {
		gotRefs = append(gotRefs, f.Ref)
	}
	wantRefs := []string{"F1", "F2", "F10"}
	if fmt.Sprint(gotRefs) != fmt.Sprint(wantRefs) {
		t.Errorf("finding refs = %v, want %v -- lexical order would give [F1 F10 F2]", gotRefs, wantRefs)
	}

	// The other half of the same ordering clause: a ref no digits can be
	// read out of is ordered rather than crashing the cast the ordering
	// performs. It sorts last, among its own kind lexically, so a
	// non-conforming value written by a caller this change does not
	// control degrades to a stable position instead of taking the whole
	// record down with it.
	seedChange(t, st, projectKey, "kan-2")
	for _, ref := range []string{"F2", "unnumbered", "F1", "another"} {
		if _, _, err := st.UpsertFinding(ctx, projectKey, "kan-2", baseFinding(ref, 0)); err != nil {
			t.Fatalf("UpsertFinding %s: %v", ref, err)
		}
	}
	mixed, err := st.RunRecord(ctx, projectKey, "kan-2")
	if err != nil {
		t.Fatalf("RunRecord for the mixed refs: %v", err)
	}
	gotMixed := make([]string, 0, len(mixed.Findings))
	for _, f := range mixed.Findings {
		gotMixed = append(gotMixed, f.Ref)
	}
	wantMixed := []string{"F1", "F2", "another", "unnumbered"}
	if fmt.Sprint(gotMixed) != fmt.Sprint(wantMixed) {
		t.Errorf("finding refs = %v, want %v -- a ref carrying no digits sorts last, lexically", gotMixed, wantMixed)
	}
}

// TestUpsertFindingResolvesDispatchSeqToDispatchID asserts that the column
// the schema calls "the slot that raised it" is actually written. The wire
// shape names the raising dispatch by its seq -- the only identifier a
// caller has, since the row id is the store's own -- so the resolution
// from seq to dispatch_id has to happen in the store, and a finding whose
// DispatchSeq is nil legitimately leaves the column NULL.
func TestUpsertFindingResolvesDispatchSeqToDispatchID(t *testing.T) {
	t.Parallel()
	st, pool := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-record-dispatchseq-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")

	raiser, err := st.RecordDispatch(ctx, projectKey, "kan-1", baseDispatch("reviewer", "sonnet"))
	if err != nil {
		t.Fatalf("RecordDispatch: %v", err)
	}

	raised := baseFinding("F1", 0)
	raised.DispatchSeq = &raiser.Seq
	if _, _, err := st.UpsertFinding(ctx, projectKey, "kan-1", raised); err != nil {
		t.Fatalf("UpsertFinding carrying a dispatch seq: %v", err)
	}
	if _, _, err := st.UpsertFinding(ctx, projectKey, "kan-1", baseFinding("F2", 0)); err != nil {
		t.Fatalf("UpsertFinding carrying no dispatch seq: %v", err)
	}

	var storedDispatchID *int64
	if err := pool.QueryRow(ctx, `
		SELECT f.dispatch_id FROM findings f
		JOIN changes c ON c.id = f.change_id
		WHERE c.project_key = $1 AND c.name = $2 AND f.ref = 'F1'
	`, projectKey, "kan-1").Scan(&storedDispatchID); err != nil {
		t.Fatalf("read F1's dispatch_id: %v", err)
	}
	if storedDispatchID == nil {
		t.Fatal("F1's dispatch_id is NULL, want the raising dispatch's own row id")
	}
	if *storedDispatchID != raiser.ID {
		t.Errorf("F1's dispatch_id = %d, want %d (the raising dispatch's row id)", *storedDispatchID, raiser.ID)
	}

	var unraisedDispatchID *int64
	if err := pool.QueryRow(ctx, `
		SELECT f.dispatch_id FROM findings f
		JOIN changes c ON c.id = f.change_id
		WHERE c.project_key = $1 AND c.name = $2 AND f.ref = 'F2'
	`, projectKey, "kan-1").Scan(&unraisedDispatchID); err != nil {
		t.Fatalf("read F2's dispatch_id: %v", err)
	}
	if unraisedDispatchID != nil {
		t.Errorf("F2's dispatch_id = %d, want NULL -- no single dispatch raised it", *unraisedDispatchID)
	}

	rec, err := st.RunRecord(ctx, projectKey, "kan-1")
	if err != nil {
		t.Fatalf("RunRecord: %v", err)
	}
	if len(rec.Findings) != 2 {
		t.Fatalf("RunRecord returned %d findings, want 2", len(rec.Findings))
	}
	if rec.Findings[0].DispatchSeq == nil || *rec.Findings[0].DispatchSeq != raiser.Seq {
		t.Errorf("F1's DispatchSeq = %v, want %d read back as the seq the caller wrote", rec.Findings[0].DispatchSeq, raiser.Seq)
	}
	if rec.Findings[1].DispatchSeq != nil {
		t.Errorf("F2's DispatchSeq = %d, want nil", *rec.Findings[1].DispatchSeq)
	}
}

// TestRecordDispatchReturnsID asserts that a recorded dispatch comes back
// carrying the row's own id. MergeDispatchMetrics is keyed by that id, so
// without it the harvester's attribution pass could not name the row it
// just recorded through anything but a raw query -- which internal/store
// is the only package allowed to write.
func TestRecordDispatchReturnsID(t *testing.T) {
	t.Parallel()
	st, pool := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-record-id-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")

	first, err := st.RecordDispatch(ctx, projectKey, "kan-1", baseDispatch("implementer", "opus"))
	if err != nil {
		t.Fatalf("first RecordDispatch: %v", err)
	}
	if first.ID == 0 {
		t.Fatal("RecordDispatch returned ID 0, want the inserted row's own id")
	}

	second, err := st.RecordDispatch(ctx, projectKey, "kan-1", baseDispatch("reviewer", "sonnet"))
	if err != nil {
		t.Fatalf("second RecordDispatch: %v", err)
	}
	if second.ID == first.ID {
		t.Errorf("both dispatches came back with ID %d, want distinct row ids", first.ID)
	}

	var storedID int64
	if err := pool.QueryRow(ctx, `
		SELECT d.id FROM dispatches d
		JOIN changes c ON c.id = d.change_id
		WHERE c.project_key = $1 AND c.name = $2 AND d.seq = $3
	`, projectKey, "kan-1", first.Seq).Scan(&storedID); err != nil {
		t.Fatalf("read the stored row's id: %v", err)
	}
	if storedID != first.ID {
		t.Errorf("RecordDispatch returned ID %d, want the stored row's %d", first.ID, storedID)
	}

	// The id is reachable enough to key a metrics merge, which is the
	// whole reason it is returned at all.
	if err := st.MergeDispatchMetrics(ctx, first.ID, json.RawMessage(`{"tokens":{"input":10}}`)); err != nil {
		t.Errorf("MergeDispatchMetrics keyed by the returned id: %v", err)
	}

	// RunRecord reports the same ids, so a record read back names its rows
	// the same way the write path did.
	rec, err := st.RunRecord(ctx, projectKey, "kan-1")
	if err != nil {
		t.Fatalf("RunRecord: %v", err)
	}
	if len(rec.Dispatches) != 2 {
		t.Fatalf("RunRecord returned %d dispatches, want 2", len(rec.Dispatches))
	}
	if rec.Dispatches[0].ID != first.ID || rec.Dispatches[1].ID != second.ID {
		t.Errorf("RunRecord returned ids %d, %d, want %d, %d", rec.Dispatches[0].ID, rec.Dispatches[1].ID, first.ID, second.ID)
	}
}

// TestDispatchWindowsForSessionResolvesTheBoundToken is the query the
// second attribution pass rests on: a dispatch is attributable to a
// session only through the session_token its dispatcher was running under,
// bound to a session id on stage_runs by the harvester itself.
//
// It is a test rather than a bare method because the failure it guards
// against is silent in exactly the way this repository has already been
// bitten by (cmd/flowd's own wiring test records the same lesson): a
// join that resolves nothing returns no windows, no window attributes no
// record, and every dispatch's metrics bag simply stays empty with nothing
// failing anywhere.
func TestDispatchWindowsForSessionResolvesTheBoundToken(t *testing.T) {
	t.Parallel()
	st, _ := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-dispatch-windows-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")

	const (
		sessionID = "session-dispatch-windows"
		token     = "mf-kan258-windows"
	)
	begin := baseBeginInput(projectKey, "kan-1", "/flow", "SDD + TDD per task")
	begin.SessionID = ptr(sessionID)
	begin.SessionToken = ptr(token)
	if _, err := st.BeginStage(ctx, begin); err != nil {
		t.Fatalf("BeginStage: %v", err)
	}

	ended := time.Date(2026, 8, 22, 9, 30, 0, 0, time.UTC)
	mine := baseDispatch("implementer", "opus")
	mine.SessionToken = token
	mine.EndedAt = &ended
	recorded, err := st.RecordDispatch(ctx, projectKey, "kan-1", mine)
	if err != nil {
		t.Fatalf("RecordDispatch (bound token): %v", err)
	}

	// A dispatch under some other session's token, and one under no token
	// at all: neither has a window in this session, and the second has no
	// window anywhere.
	other := baseDispatch("reviewer", "sonnet")
	other.SessionToken = "mf-some-other-session"
	if _, err := st.RecordDispatch(ctx, projectKey, "kan-1", other); err != nil {
		t.Fatalf("RecordDispatch (other token): %v", err)
	}
	if _, err := st.RecordDispatch(ctx, projectKey, "kan-1", baseDispatch("reviewer", "sonnet")); err != nil {
		t.Fatalf("RecordDispatch (no token): %v", err)
	}

	windows, err := st.DispatchWindowsForSession(ctx, sessionID)
	if err != nil {
		t.Fatalf("DispatchWindowsForSession: %v", err)
	}
	if len(windows) != 1 {
		t.Fatalf("windows = %+v, want exactly the one dispatch carrying this session's bound token", windows)
	}
	want := harvest.DispatchWindow{
		DispatchID: recorded.ID,
		StartedAt:  mine.StartedAt,
		EndedAt:    &ended,
	}
	if windows[0].DispatchID != want.DispatchID ||
		!windows[0].StartedAt.Equal(want.StartedAt) ||
		windows[0].EndedAt == nil || !windows[0].EndedAt.Equal(*want.EndedAt) {
		t.Errorf("window = %+v, want %+v", windows[0], want)
	}
	if windows[0].Measured {
		t.Errorf("window = %+v, want Measured false on a row with {} metrics", windows[0])
	}
	if err := st.MergeDispatchMetrics(ctx, recorded.ID, json.RawMessage(`{"tokens":{"input":0}}`)); err != nil {
		t.Fatalf("MergeDispatchMetrics: %v", err)
	}
	if windows, err = st.DispatchWindowsForSession(ctx, sessionID); err != nil || len(windows) != 1 || !windows[0].Measured {
		t.Errorf("windows = %+v (err %v), want the one window Measured once a tokens patch is written", windows, err)
	}

	unbound, err := st.DispatchWindowsForSession(ctx, "session-nobody-bound")
	if err != nil {
		t.Fatalf("DispatchWindowsForSession for an unknown session: %v", err)
	}
	if len(unbound) != 0 {
		t.Errorf("windows for an unbound session = %+v, want none", unbound)
	}
}

// TestDispatchWindowsForSessionMatchesTheRowsOwnSession pins KAN-967: a
// dispatch whose begin recorded its session id has a window in that
// session though no stage run carries its token -- a fix run that marks no
// stage still has its inline rows' windows.
func TestDispatchWindowsForSessionMatchesTheRowsOwnSession(t *testing.T) {
	t.Parallel()
	st, _ := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-dispatch-own-session-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")

	const sessionID = "session-dispatch-own"
	mine := baseDispatch("implementer", "opus")
	mine.SessionToken = "mf-kan967-no-stage"
	mine.SessionID = sessionID
	mine.AgentID = "inline"
	recorded, err := st.RecordDispatch(ctx, projectKey, "kan-1", mine)
	if err != nil {
		t.Fatalf("RecordDispatch: %v", err)
	}

	windows, err := st.DispatchWindowsForSession(ctx, sessionID)
	if err != nil {
		t.Fatalf("DispatchWindowsForSession: %v", err)
	}
	if len(windows) != 1 || windows[0].DispatchID != recorded.ID || windows[0].AgentID != "inline" {
		t.Fatalf("windows = %+v, want the one row begun in this session", windows)
	}
	if other, err := st.DispatchWindowsForSession(ctx, "session-someone-else"); err != nil || len(other) != 0 {
		t.Errorf("another session's windows = %+v (%v), want none", other, err)
	}
}

// TestDispatchWindowsForSessionCapsAnOpenDispatchAtItsStageRunEnd pins the
// cap: a dispatch row whose end never came is closed, for attribution, at
// its owning stage run's end, so it cannot take every later record of the
// session. Without the COALESCE the window comes back open.
func TestDispatchWindowsForSessionCapsAnOpenDispatchAtItsStageRunEnd(t *testing.T) {
	t.Parallel()
	st, _ := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-dispatch-window-cap-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")

	const (
		sessionID = "session-dispatch-window-cap"
		token     = "mf-kan930-window-cap"
	)
	begin := baseBeginInput(projectKey, "kan-1", "/flow", "SDD + TDD per task")
	begin.SessionID = ptr(sessionID)
	begin.SessionToken = ptr(token)
	run, err := st.BeginStage(ctx, begin)
	if err != nil {
		t.Fatalf("BeginStage: %v", err)
	}

	open := baseDispatch("implementer", "opus")
	open.SessionToken = token
	open.AgentID = "inline"
	open.StageRunID = &run.ID
	if _, err := st.RecordDispatch(ctx, projectKey, "kan-1", open); err != nil {
		t.Fatalf("RecordDispatch: %v", err)
	}

	windows, err := st.DispatchWindowsForSession(ctx, sessionID)
	if err != nil {
		t.Fatalf("DispatchWindowsForSession: %v", err)
	}
	if len(windows) != 1 || windows[0].EndedAt != nil {
		t.Fatalf("windows while the stage run is open = %+v, want one open window", windows)
	}

	stageEnd := time.Date(2026, 8, 22, 10, 0, 0, 0, time.UTC)
	if err := st.EndStage(ctx, run.ID, stageEnd, "completed"); err != nil {
		t.Fatalf("EndStage: %v", err)
	}
	windows, err = st.DispatchWindowsForSession(ctx, sessionID)
	if err != nil {
		t.Fatalf("DispatchWindowsForSession: %v", err)
	}
	if len(windows) != 1 || windows[0].EndedAt == nil || !windows[0].EndedAt.Equal(stageEnd) {
		t.Fatalf("windows after the stage run ended = %+v, want the open dispatch capped at %v", windows, stageEnd)
	}
}

// TestDispatchWindowsForSessionOrdersTiesByID pins the secondary sort key
// the windows query carries. Several dispatches recorded at the same
// instant is not an edge case here -- a review panel dispatches its slots
// at once, and the seconds resolution a caller writes -started-at at makes
// an exact tie ordinary -- and ORDER BY d.started_at alone leaves the
// order among them to whatever the plan happens to produce.
//
// The rows are perturbed before the read, deliberately: updating the
// lowest-id row rewrites its tuple at the end of the heap, so a scan in
// physical order no longer agrees with id order and a query with no
// secondary key has something to get wrong. Without that, every ordering
// would coincide and the assertion would pass whether the key were there
// or not.
//
// It states the contract; harvest's TestSameInstantDispatchWindowsResolveTheSameWayEveryTime
// is what makes attribution independent of this order regardless.
func TestDispatchWindowsForSessionOrdersTiesByID(t *testing.T) {
	t.Parallel()
	st, pool := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-dispatch-window-ties-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")

	const (
		sessionID = "session-dispatch-window-ties"
		token     = "mf-kan258-window-ties"
	)
	begin := baseBeginInput(projectKey, "kan-1", "/flow", "SDD + TDD per task")
	begin.SessionID = ptr(sessionID)
	begin.SessionToken = ptr(token)
	if _, err := st.BeginStage(ctx, begin); err != nil {
		t.Fatalf("BeginStage: %v", err)
	}

	// Every slot starts at the same instant: baseDispatch's own StartedAt,
	// unchanged, which is what makes this a tie rather than an ordering.
	var ids []int64
	for range 5 {
		in := baseDispatch("reviewer", "sonnet")
		in.SessionToken = token
		out, err := st.RecordDispatch(ctx, projectKey, "kan-1", in)
		if err != nil {
			t.Fatalf("RecordDispatch: %v", err)
		}
		ids = append(ids, out.ID)
	}

	if _, err := pool.Exec(ctx,
		`UPDATE dispatches SET notes = 'moved to the end of the heap' WHERE id = $1`, ids[0],
	); err != nil {
		t.Fatalf("perturb heap order: %v", err)
	}

	windows, err := st.DispatchWindowsForSession(ctx, sessionID)
	if err != nil {
		t.Fatalf("DispatchWindowsForSession: %v", err)
	}
	if len(windows) != len(ids) {
		t.Fatalf("windows = %d, want %d", len(windows), len(ids))
	}
	for i, w := range windows {
		if w.DispatchID != ids[i] {
			t.Fatalf("windows[%d].DispatchID = %d, want %d -- tied started_at values must come back in ascending id order", i, w.DispatchID, ids[i])
		}
	}
}

// TestDispatchWindowsForAgentOrdersByStartedAt pins the query the
// agent-file attribution pass rests on: one resumed agent shares its
// agentId across several dispatch rows, and the split that separates
// their usage reads the rows back ordered by (started_at, id) -- exactly
// the ordering attributeAgentFileRecords (internal/harvest) splits on.
// A different agent's row and a row with no agent id at all are never
// windows for this agent.
func TestDispatchWindowsForAgentOrdersByStartedAt(t *testing.T) {
	t.Parallel()
	st, _ := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-agent-windows-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")

	first := baseDispatch("implementer", "opus")
	first.AgentID = "a2ad390ad5a6c1507"
	firstRec, err := st.RecordDispatch(ctx, projectKey, "kan-1", first)
	if err != nil {
		t.Fatalf("RecordDispatch (first resume): %v", err)
	}
	second := baseDispatch("implementer", "opus")
	second.AgentID = "a2ad390ad5a6c1507"
	second.StartedAt = first.StartedAt.Add(10 * time.Minute)
	secondRec, err := st.RecordDispatch(ctx, projectKey, "kan-1", second)
	if err != nil {
		t.Fatalf("RecordDispatch (second resume): %v", err)
	}

	// A different agent's row, and one carrying no agent id at all:
	// neither is a window for this agent.
	other := baseDispatch("reviewer", "sonnet")
	other.AgentID = "a52d5a1bd2e13ac30"
	if _, err := st.RecordDispatch(ctx, projectKey, "kan-1", other); err != nil {
		t.Fatalf("RecordDispatch (other agent): %v", err)
	}
	if _, err := st.RecordDispatch(ctx, projectKey, "kan-1", baseDispatch("reviewer", "sonnet")); err != nil {
		t.Fatalf("RecordDispatch (no agent id): %v", err)
	}

	windows, err := st.DispatchWindowsForAgent(ctx, "a2ad390ad5a6c1507")
	if err != nil {
		t.Fatalf("DispatchWindowsForAgent: %v", err)
	}
	if len(windows) != 2 {
		t.Fatalf("windows = %+v, want the two rows carrying this agentId", windows)
	}
	if windows[0].DispatchID != firstRec.ID || windows[1].DispatchID != secondRec.ID {
		t.Errorf("windows ordered %d, %d -- want started_at order %d, %d",
			windows[0].DispatchID, windows[1].DispatchID, firstRec.ID, secondRec.ID)
	}

	none, err := st.DispatchWindowsForAgent(ctx, "a-nobody-recorded")
	if err != nil {
		t.Fatalf("DispatchWindowsForAgent for an unknown agent: %v", err)
	}
	if len(none) != 0 {
		t.Errorf("windows for an unknown agent = %+v, want none", none)
	}
}

// TestDispatchAgentIDRoundTripsAndAbsenceStaysAbsent pins the new column
// end to end through the typed API: a recorded agent id comes back on the
// row and on the window, and a dispatch recorded without one reports ""
// rather than a placeholder -- "not reported", which is the ordinary case
// on the two harnesses that expose no such identifier.
func TestDispatchAgentIDRoundTripsAndAbsenceStaysAbsent(t *testing.T) {
	t.Parallel()
	st, _ := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-dispatch-agent-id-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")

	const (
		sessionID = "session-dispatch-agent-id"
		token     = "mf-kan258-agent-id"
	)
	begin := baseBeginInput(projectKey, "kan-1", "/flow", "SDD + TDD per task")
	begin.SessionID = ptr(sessionID)
	begin.SessionToken = ptr(token)
	if _, err := st.BeginStage(ctx, begin); err != nil {
		t.Fatalf("BeginStage: %v", err)
	}

	named := baseDispatch("reviewer", "sonnet")
	named.SessionToken = token
	named.AgentID = "agent-slot-a"
	if _, err := st.RecordDispatch(ctx, projectKey, "kan-1", named); err != nil {
		t.Fatalf("RecordDispatch (with an agent id): %v", err)
	}

	anonymous := baseDispatch("reviewer", "sonnet")
	anonymous.SessionToken = token
	anonymous.StartedAt = named.StartedAt.Add(time.Minute)
	if _, err := st.RecordDispatch(ctx, projectKey, "kan-1", anonymous); err != nil {
		t.Fatalf("RecordDispatch (no agent id): %v", err)
	}

	rec, err := st.RunRecord(ctx, projectKey, "kan-1")
	if err != nil {
		t.Fatalf("RunRecord: %v", err)
	}
	if len(rec.Dispatches) != 2 {
		t.Fatalf("RunRecord returned %d dispatches, want 2", len(rec.Dispatches))
	}
	if rec.Dispatches[0].AgentID != "agent-slot-a" {
		t.Errorf("dispatch 1 AgentID = %q, want agent-slot-a", rec.Dispatches[0].AgentID)
	}
	if rec.Dispatches[1].AgentID != "" {
		t.Errorf("dispatch 2 AgentID = %q, want empty -- a harness reporting none records none", rec.Dispatches[1].AgentID)
	}

	windows, err := st.DispatchWindowsForSession(ctx, sessionID)
	if err != nil {
		t.Fatalf("DispatchWindowsForSession: %v", err)
	}
	if len(windows) != 2 {
		t.Fatalf("windows = %d, want 2", len(windows))
	}
	if windows[0].AgentID != "agent-slot-a" {
		t.Errorf("windows[0].AgentID = %q, want agent-slot-a -- attribution matches on it and cannot read a column the query does not select", windows[0].AgentID)
	}
	if windows[1].AgentID != "" {
		t.Errorf("windows[1].AgentID = %q, want empty", windows[1].AgentID)
	}
}

// TestRecordDispatchRoundTripsDiffBase pins the sha a panel slot was
// dispatched against through a full write and read: the store writes
// diff_base on the insert and reads back exactly the value it was given.
//
// The base is stored rather than held in the dispatcher's session because
// it has to outlive the session that chose it. A later round asks what a
// slot last read in order to compute that slot's own delta, and a rendered
// ledger names it so a reviewer's "I did not see X" is checkable after the
// fact rather than a matter of recollection. A column written but never
// read back, or read back into the wrong field, loses both silently: the
// dispatch still records, and the base it names is simply gone.
func TestRecordDispatchRoundTripsDiffBase(t *testing.T) {
	t.Parallel()
	st, _ := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-dispatch-diff-base-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")

	const base = "9f1c2d3e4b5a60718293a4b5c6d7e8f901234567"

	in := baseDispatch("reviewer", "sonnet")
	in.Slot = "principles"
	in.DiffBase = base

	written, err := st.RecordDispatch(ctx, projectKey, "kan-1", in)
	if err != nil {
		t.Fatalf("RecordDispatch (with a diff base): %v", err)
	}
	if written.DiffBase != base {
		t.Errorf("RecordDispatch returned DiffBase %q, want %q", written.DiffBase, base)
	}

	rec, err := st.RunRecord(ctx, projectKey, "kan-1")
	if err != nil {
		t.Fatalf("RunRecord: %v", err)
	}
	if len(rec.Dispatches) != 1 {
		t.Fatalf("RunRecord returned %d dispatches, want 1", len(rec.Dispatches))
	}
	if rec.Dispatches[0].DiffBase != base {
		t.Errorf("RunRecord returned DiffBase %q, want %q -- the base a slot read from must survive the read path", rec.Dispatches[0].DiffBase, base)
	}
}

// TestDispatchRoundBaseRoundTrips pins the round base a scoped verifier
// re-run is begun with: written, it reads back as RoundBase; absent, it
// reads back empty.
func TestDispatchRoundBaseRoundTrips(t *testing.T) {
	t.Parallel()
	st, _ := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-dispatch-round-base-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")

	scoped := baseDispatch("verifier", "opus")
	scoped.Key = "visual-verify-2"
	scoped.RoundBase = "c75529d2"
	if _, err := st.RecordDispatch(ctx, projectKey, "kan-1", scoped); err != nil {
		t.Fatalf("RecordDispatch (scoped): %v", err)
	}
	full := baseDispatch("verifier", "opus")
	full.Key = "visual-verify-3"
	if _, err := st.RecordDispatch(ctx, projectKey, "kan-1", full); err != nil {
		t.Fatalf("RecordDispatch (unscoped): %v", err)
	}

	rec, err := st.RunRecord(ctx, projectKey, "kan-1")
	if err != nil {
		t.Fatalf("RunRecord: %v", err)
	}
	got := map[string]string{}
	for _, d := range rec.Dispatches {
		got[d.Key] = d.RoundBase
	}
	if got["visual-verify-2"] != "c75529d2" || got["visual-verify-3"] != "" {
		t.Errorf("RunRecord round bases = %v, want visual-verify-2=c75529d2 and visual-verify-3 empty", got)
	}
}

// TestDispatchPairPickRoundTrips: the pair judge's `<source>: <reason>` a
// dispatch was begun with (-pair-pick) reads back from both the insert's
// return and RunRecord; a dispatch no judge picked reads back empty
// (KAN-1119).
func TestDispatchPairPickRoundTrips(t *testing.T) {
	t.Parallel()
	st, _ := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-dispatch-pair-pick-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")

	judged := baseDispatch("explorer", "sonnet")
	judged.Key = "explore-1"
	judged.PairPick = "judge: a mass rename is mechanical"
	got, err := st.RecordDispatch(ctx, projectKey, "kan-1", judged)
	if err != nil {
		t.Fatalf("RecordDispatch (judged): %v", err)
	}
	if got.PairPick != judged.PairPick {
		t.Errorf("RecordDispatch returned PairPick %q, want %q", got.PairPick, judged.PairPick)
	}
	unjudged := baseDispatch("explorer", "opus")
	unjudged.Key = "explore-2"
	if _, err := st.RecordDispatch(ctx, projectKey, "kan-1", unjudged); err != nil {
		t.Fatalf("RecordDispatch (unjudged): %v", err)
	}

	rec, err := st.RunRecord(ctx, projectKey, "kan-1")
	if err != nil {
		t.Fatalf("RunRecord: %v", err)
	}
	picks := map[string]string{}
	for _, d := range rec.Dispatches {
		picks[d.Key] = d.PairPick
	}
	if picks["explore-1"] != judged.PairPick || picks["explore-2"] != "" {
		t.Errorf("RunRecord pair picks = %v, want explore-1=%q and explore-2 empty", picks, judged.PairPick)
	}
}

// TestDispatchReBeginReplacesPairPick: a dispatch re-begun on the same key
// on another pair records the new pick, never the first begin's.
func TestDispatchReBeginReplacesPairPick(t *testing.T) {
	t.Parallel()
	st, _ := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-dispatch-pair-pick-rebegin-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")

	first := baseDispatch("implementer", "opus")
	first.Key = "impl-1"
	first.SessionToken = "tok-1"
	first.PairPick = "judge: needs care"
	if _, err := st.RecordDispatch(ctx, projectKey, "kan-1", first); err != nil {
		t.Fatalf("RecordDispatch (first): %v", err)
	}
	again := baseDispatch("implementer", "sonnet")
	again.Key = "impl-1"
	again.SessionToken = "tok-1"
	again.PairPick = "override: cap"
	got, err := st.RecordDispatch(ctx, projectKey, "kan-1", again)
	if err != nil {
		t.Fatalf("RecordDispatch (re-begin): %v", err)
	}
	if got.PairPick != again.PairPick {
		t.Errorf("re-begin PairPick = %q, want %q", got.PairPick, again.PairPick)
	}
}

// TestRecordDispatchOmitsAbsentDiffBase pins the other half: a dispatch
// that recorded no base reads back with none, and the rest of its row is
// untouched by the column's addition.
//
// Absent has to stay distinguishable from recorded. Every implementer
// dispatch and the primary reviewer's own dispatch legitimately carry no
// base -- they read the whole diff -- so an absent value is the ordinary
// case rather than a degraded row, and a slot holding no last-reviewed sha
// is given the whole diff rather than a delta anchored at nothing.
func TestRecordDispatchOmitsAbsentDiffBase(t *testing.T) {
	t.Parallel()
	st, _ := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-dispatch-no-diff-base-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")

	in := baseDispatch("implementer", "opus")
	in.TaskID = "1"
	in.Slot = "implementer"
	in.CommitSHA = "0123456789abcdef0123456789abcdef01234567"
	in.Notes = "the whole diff, no base"

	written, err := st.RecordDispatch(ctx, projectKey, "kan-1", in)
	if err != nil {
		t.Fatalf("RecordDispatch (no diff base): %v", err)
	}
	if written.DiffBase != "" {
		t.Errorf("RecordDispatch returned DiffBase %q, want empty -- a dispatch recording none records none", written.DiffBase)
	}

	rec, err := st.RunRecord(ctx, projectKey, "kan-1")
	if err != nil {
		t.Fatalf("RunRecord: %v", err)
	}
	if len(rec.Dispatches) != 1 {
		t.Fatalf("RunRecord returned %d dispatches, want 1", len(rec.Dispatches))
	}
	got := rec.Dispatches[0]
	if got.DiffBase != "" {
		t.Errorf("RunRecord returned DiffBase %q, want empty", got.DiffBase)
	}

	// The neighbouring columns still decode into their own fields. A
	// column added to one of dispatchColumns, the scan and the insert but
	// not the others shifts every scan target after it, which compiles
	// cleanly and reads the right shape into the wrong fields.
	if got.Role != "implementer" {
		t.Errorf("Role = %q, want implementer", got.Role)
	}
	if got.Model != "opus" {
		t.Errorf("Model = %q, want opus", got.Model)
	}
	if got.TaskID != "1" {
		t.Errorf("TaskID = %q, want 1", got.TaskID)
	}
	if got.Slot != "implementer" {
		t.Errorf("Slot = %q, want implementer", got.Slot)
	}
	if got.CommitSHA != in.CommitSHA {
		t.Errorf("CommitSHA = %q, want %q", got.CommitSHA, in.CommitSHA)
	}
	if got.Notes != in.Notes {
		t.Errorf("Notes = %q, want %q", got.Notes, in.Notes)
	}
}

// TestEndDispatchOmittedAgentIDPreservesBeginsIdentifierAgainstPostgres
// pins EndDispatch's `agent_id = COALESCE($8, d.agent_id)` clause against a
// real database, not fakeStore's Go conditional: a dispatch begun with an
// agent id and ended with none must still carry begin's id afterwards. See
// EndDispatch's own doc comment for why COALESCE, not a plain assignment,
// is required here -- a plain `SET agent_id = $8` would clear the column
// on every ordinary end call that omits it.
func TestEndDispatchOmittedAgentIDPreservesBeginsIdentifierAgainstPostgres(t *testing.T) {
	t.Parallel()
	st, _ := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-end-dispatch-agent-id-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")

	const (
		sessionID = "session-end-dispatch-agent-id"
		token     = "mf-kan212-end-agent-id"
		key       = "task-end-agent-id"
	)
	begin := baseBeginInput(projectKey, "kan-1", "/flow", "SDD + TDD per task")
	begin.SessionID = ptr(sessionID)
	begin.SessionToken = ptr(token)
	if _, err := st.BeginStage(ctx, begin); err != nil {
		t.Fatalf("BeginStage: %v", err)
	}

	dispatch := baseDispatch("implementer", "opus")
	dispatch.SessionToken = token
	dispatch.Key = key
	dispatch.AgentID = "agent-begin-original"
	if _, err := st.RecordDispatch(ctx, projectKey, "kan-1", dispatch); err != nil {
		t.Fatalf("RecordDispatch: %v", err)
	}

	out, err := st.EndDispatch(ctx, projectKey, "kan-1", records.DispatchEnd{
		SessionToken: token,
		Key:          key,
		Outcome:      "completed",
		EndedAt:      dispatch.StartedAt.Add(time.Minute),
		// AgentID deliberately omitted -- this is the case COALESCE exists
		// for: an end that says nothing about the identifier must leave
		// begin's already-recorded one untouched.
	})
	if err != nil {
		t.Fatalf("EndDispatch: %v", err)
	}
	if out.AgentID != "agent-begin-original" {
		t.Errorf("EndDispatch's own returned row: AgentID = %q, want agent-begin-original -- an omitted end value must not clear what begin recorded", out.AgentID)
	}

	rec, err := st.RunRecord(ctx, projectKey, "kan-1")
	if err != nil {
		t.Fatalf("RunRecord: %v", err)
	}
	if len(rec.Dispatches) != 1 {
		t.Fatalf("RunRecord returned %d dispatches, want 1", len(rec.Dispatches))
	}
	if rec.Dispatches[0].AgentID != "agent-begin-original" {
		t.Errorf("stored row: AgentID = %q, want agent-begin-original -- re-read from Postgres after the update, not just the call's own return value", rec.Dispatches[0].AgentID)
	}
}

// TestEndDispatchRecordsCause pins the blocked outcome's cause column end
// to end against a real database: an end closed `-outcome blocked` carrying
// a cause stores that cause and reads it back on the dispatch row, and a
// later end that records a different outcome with no cause clears it. The
// cause is a property of the outcome's own last write -- a plain SET, never
// a COALESCE-preserved one -- so a row cannot keep claiming an environment
// block after its outcome has moved on to completed.
func TestEndDispatchRecordsCause(t *testing.T) {
	t.Parallel()
	st, _ := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-end-dispatch-cause-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")

	const (
		token = "mf-kan510-end-cause"
		key   = "visual-verify"
	)
	begin := baseBeginInput(projectKey, "kan-1", "/flow", "SDD + TDD per task")
	begin.SessionToken = ptr(token)
	if _, err := st.BeginStage(ctx, begin); err != nil {
		t.Fatalf("BeginStage: %v", err)
	}

	dispatch := baseDispatch("verifier", "sonnet")
	dispatch.SessionToken = token
	dispatch.Key = key
	if _, err := st.RecordDispatch(ctx, projectKey, "kan-1", dispatch); err != nil {
		t.Fatalf("RecordDispatch: %v", err)
	}

	blocked, err := st.EndDispatch(ctx, projectKey, "kan-1", records.DispatchEnd{
		SessionToken: token,
		Key:          key,
		Outcome:      "blocked",
		Cause:        "environment",
		EndedAt:      dispatch.StartedAt.Add(time.Minute),
	})
	if err != nil {
		t.Fatalf("EndDispatch: %v", err)
	}
	if blocked.Outcome != "blocked" || blocked.Cause != "environment" {
		t.Errorf("EndDispatch's own returned row: Outcome = %q, Cause = %q, want blocked/environment", blocked.Outcome, blocked.Cause)
	}

	rec, err := st.RunRecord(ctx, projectKey, "kan-1")
	if err != nil {
		t.Fatalf("RunRecord: %v", err)
	}
	if len(rec.Dispatches) != 1 {
		t.Fatalf("RunRecord returned %d dispatches, want 1", len(rec.Dispatches))
	}
	if got := rec.Dispatches[0].Cause; got != "environment" {
		t.Errorf("stored row: Cause = %q, want environment -- re-read from Postgres after the update, not just the call's own return value", got)
	}

	closed, err := st.EndDispatch(ctx, projectKey, "kan-1", records.DispatchEnd{
		SessionToken: token,
		Key:          key,
		Outcome:      "completed",
		EndedAt:      dispatch.StartedAt.Add(2 * time.Minute),
	})
	if err != nil {
		t.Fatalf("second EndDispatch: %v", err)
	}
	if closed.Cause != "" {
		t.Errorf("a re-end without a cause left Cause = %q, want it cleared -- the cause follows the outcome's own last write", closed.Cause)
	}
}

// TestEndDispatchRecordsCauseDetail: cause_detail is stored with the end,
// cleared by a re-end without it, and cleared by a re-begin.
func TestEndDispatchRecordsCauseDetail(t *testing.T) {
	t.Parallel()
	st, _ := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-end-dispatch-cause-detail-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")

	const token, key = "mf-cause-detail", "visual-verify"
	begin := baseBeginInput(projectKey, "kan-1", "/flow", "SDD + TDD per task")
	begin.SessionToken = ptr(token)
	if _, err := st.BeginStage(ctx, begin); err != nil {
		t.Fatalf("BeginStage: %v", err)
	}
	dispatch := baseDispatch("verifier", "sonnet")
	dispatch.SessionToken, dispatch.Key = token, key
	if _, err := st.RecordDispatch(ctx, projectKey, "kan-1", dispatch); err != nil {
		t.Fatalf("RecordDispatch: %v", err)
	}
	read := func() string {
		t.Helper()
		rec, err := st.RunRecord(ctx, projectKey, "kan-1")
		if err != nil || len(rec.Dispatches) != 1 {
			t.Fatalf("RunRecord: %v, %d dispatches", err, len(rec.Dispatches))
		}
		return rec.Dispatches[0].CauseDetail
	}
	end := func(in records.DispatchEnd) {
		t.Helper()
		in.SessionToken, in.Key = token, key
		in.EndedAt = dispatch.StartedAt.Add(time.Minute)
		if _, err := st.EndDispatch(ctx, projectKey, "kan-1", in); err != nil {
			t.Fatalf("EndDispatch: %v", err)
		}
	}

	end(records.DispatchEnd{Outcome: "blocked", Cause: "test-failure", CauseDetail: "/tmp/verify.log"})
	if got := read(); got != "/tmp/verify.log" {
		t.Fatalf("CauseDetail = %q, want /tmp/verify.log", got)
	}
	end(records.DispatchEnd{Outcome: "blocked", Cause: "test-failure"})
	if got := read(); got != "" {
		t.Errorf("a re-end without cause detail left CauseDetail = %q, want it cleared", got)
	}
	end(records.DispatchEnd{Outcome: "blocked", Cause: "test-failure", CauseDetail: "/tmp/again.log"})
	again := dispatch
	again.StartedAt = dispatch.StartedAt.Add(time.Hour)
	if _, err := st.RecordDispatch(ctx, projectKey, "kan-1", again); err != nil {
		t.Fatalf("re-begin: %v", err)
	}
	if got := read(); got != "" {
		t.Errorf("a re-begin left CauseDetail = %q, want it cleared", got)
	}
}

// TestRenderedLedgerCallsAStoredDispatchWithNoMetricsNotMeasured renders a
// dispatch that came OUT OF THE STORE, rather than one built as a Go
// composite literal in the test, and pins that an unmeasured one still
// reads `not measured` in the ledger.
//
// The distinction is the whole point of the test. insertDispatch defaults
// an empty Metrics to the JSON object `{}` on the way in, so the shape a
// dispatch actually has between `flow record dispatch` and the harvester
// running -- and the PERMANENT shape of every dispatch on a harness
// that writes no transcript at all -- is two bytes, never
// zero-length and never SQL NULL. A renderer that decided "nothing was
// measured" by the bag's byte length agreed with every hand-built
// `records.Dispatch{}` in internal/records' own tests while reporting
// `input 0, output 0, cache read 0, cache creation 0` for every real row:
// a measured zero, indistinguishable from a genuine one.
//
// It lives in this package because that is where a real store is
// reachable. internal/records imports nothing but encoding/json and time,
// by design, so the round trip can only be asserted from the far side of
// it -- and asserting it from here is what makes the coverage real rather
// than self-agreeing.
func TestRenderedLedgerCallsAStoredDispatchWithNoMetricsNotMeasured(t *testing.T) {
	t.Parallel()
	st, _ := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-record-render-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")

	unmeasured, err := st.RecordDispatch(ctx, projectKey, "kan-1", baseDispatch("implementer", "opus"))
	if err != nil {
		t.Fatalf("record the unmeasured dispatch: %v", err)
	}

	measured := baseDispatch("implementer", "sonnet")
	measured.Metrics = json.RawMessage(`{"tokens":{"main":{"input":0,"output":0,"cache_read":0,"cache_creation":0},"sidechain":{"input":0,"output":0,"cache_read":0,"cache_creation":0}}}`)
	if _, err := st.RecordDispatch(ctx, projectKey, "kan-1", measured); err != nil {
		t.Fatalf("record the measured dispatch: %v", err)
	}

	// The stored shape is asserted explicitly: if insertDispatch ever stops
	// defaulting to `{}` this test would otherwise keep passing while
	// covering a case the store no longer produces.
	if got := string(unmeasured.Metrics); got != "{}" {
		t.Errorf("a dispatch recorded with no metrics came back with Metrics = %q, want %q -- this test covers the store's real shape, so a change here has to be reflected in internal/records' rendering rule", got, "{}")
	}

	rec, err := st.RunRecord(ctx, projectKey, "kan-1")
	if err != nil {
		t.Fatalf("read the run record back: %v", err)
	}
	if len(rec.Dispatches) != 2 {
		t.Fatalf("run record holds %d dispatches, want 2", len(rec.Dispatches))
	}
	if got := string(rec.Dispatches[0].Metrics); got != "{}" {
		t.Errorf("RunRecord returned Metrics = %q for the unmeasured dispatch, want %q", got, "{}")
	}

	out := records.RenderLedger(rec)
	sections := strings.Split(out, "## Dispatch ")
	if len(sections) != 3 {
		t.Fatalf("ledger renders %d dispatch sections, want 2:\n%s", len(sections)-1, out)
	}

	if line := tokensLine(t, sections[1]); line != "not measured" {
		t.Errorf("a dispatch the store holds no measurement for renders Tokens as %q, want %q -- zero is a measurement, and reporting it here is a figure the reader cannot tell from a real one:\n%s", line, "not measured", out)
	}
	want := "input 0, output 0, cache read 0, cache creation 0"
	if line := tokensLine(t, sections[2]); line != want {
		t.Errorf("a dispatch measured at exactly zero renders Tokens as %q, want %q -- an explicit zero is a real figure and must not be hidden:\n%s", line, want, out)
	}
}

// tokensLine returns the value of the one `- Tokens: ` line in a rendered
// ledger section.
func tokensLine(t *testing.T, section string) string {
	t.Helper()
	const prefix = "- Tokens: "
	for _, line := range strings.Split(section, "\n") {
		if after, ok := strings.CutPrefix(line, prefix); ok {
			return after
		}
	}
	t.Fatalf("ledger section carries no %q line:\n%s", prefix, section)
	return ""
}

// --- the begin/end pair, and what each half is for -------------------------

// dispatchPairFixture seeds a change and an open stage run whose session
// token is bound to sessionID, and returns the project key. It is the
// preamble every case below shares: a dispatch is attributable to a session
// only through that binding (DispatchWindowsForSession's own doc comment),
// so without it none of these cases can observe a window at all.
func dispatchPairFixture(t *testing.T, st *store.Store, label, sessionID, token string) string {
	t.Helper()
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-%s-%d", label, time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")

	begin := baseBeginInput(projectKey, "kan-1", "/flow", "SDD + TDD per task")
	begin.SessionID = ptr(sessionID)
	begin.SessionToken = ptr(token)
	if _, err := st.BeginStage(ctx, begin); err != nil {
		t.Fatalf("BeginStage: %v", err)
	}
	return projectKey
}

// TestUsageDuringAnUnfinishedDispatchIsAttributedToIt is the case the
// begin half of the pair exists for, and it spans two packages on purpose:
// it records a dispatch that has NOT ended, reads its window straight back
// out of Postgres, and runs the real DispatchAttributor over a sidechain
// record timestamped inside it.
//
// The defect it pins is not a bug in either package alone. The harvester
// commits the transcript offset it has consumed every few seconds and never
// re-reads behind it (internal/harvest, Watcher), so a transcript record is
// offered to attribution exactly once -- at the tick that consumed it. A
// dispatch row written only when the dispatch CLOSED therefore did not
// exist for any of the ticks that ran while it was working, and every one
// of those records found no window: dropped, or credited to whichever
// earlier dispatch still had an open one. A subagent dispatch runs for
// minutes and a tick is seconds, so that was most of the usage this table
// exists to record.
//
// Reverting the insert in `begin` -- recording the dispatch at its close
// instead -- makes this test fail with the delta empty, which is exactly
// what the production defect looked like: nothing errored, the figures were
// simply not there.
func TestUsageDuringAnUnfinishedDispatchIsAttributedToIt(t *testing.T) {
	t.Parallel()
	st, _ := newRecordStore(t)
	ctx := context.Background()

	const (
		sessionID = "session-open-dispatch"
		token     = "mf-kan258-open-dispatch"
	)
	projectKey := dispatchPairFixture(t, st, "open-dispatch", sessionID, token)

	// Recorded as the dispatch STARTS: no end instant, no commit, no
	// outcome -- none of them knowable yet.
	in := baseDispatch("implementer", "opus")
	in.SessionToken = token
	in.Key = "task-6-implementer"
	opened, err := st.RecordDispatch(ctx, projectKey, "kan-1", in)
	if err != nil {
		t.Fatalf("RecordDispatch (begin): %v", err)
	}
	if opened.EndedAt != nil {
		t.Fatalf("a begun dispatch has EndedAt = %v, want nil -- begin records no end", opened.EndedAt)
	}

	// A harvest tick landing while the dispatch is still running, over a
	// sidechain record timestamped half an hour into it.
	deltas, err := harvest.NewDispatchAttributor(st).Attribute(ctx, []harvest.Record{{
		Timestamp:   in.StartedAt.Add(30 * time.Minute),
		SessionID:   sessionID,
		IsSidechain: true,
		Usage:       harvest.Usage{InputTokens: 1_200, OutputTokens: 340},
	}})
	if err != nil {
		t.Fatalf("Attribute: %v", err)
	}
	got, ok := deltas[opened.ID]
	if !ok {
		t.Fatalf("deltas = %+v, want usage attributed to dispatch %d -- a dispatch that has not ended yet still has an open window, and a harvest tick that runs mid-dispatch must find it", deltas, opened.ID)
	}
	if got.Tokens.Sidechain.Input != 1_200 || got.Tokens.Sidechain.Output != 340 {
		t.Errorf("delta = %+v, want the record's own 1200/340 figures", got.Tokens.Sidechain)
	}
}

// TestAClosedDispatchStopsClaimingLaterUsage is the case the END half
// exists for. A dispatch row whose ended_at is NULL is an OPEN window, and
// an open window contains every instant after its start, forever: before
// `end` existed, no production path set the column at all, so every
// dispatch ever recorded went on being a candidate for every later record
// in its session.
//
// The case is deliberately a record in the GAP after a dispatch, not one
// after a later dispatch started. Where a second dispatch is open, the
// latest-start rule picks it whether or not the first was closed, and the
// stale window costs nothing observable. In the gap there is no second
// candidate, so a window that should have closed is the only one there --
// and it takes usage that belongs to nothing this table recorded.
func TestAClosedDispatchStopsClaimingLaterUsage(t *testing.T) {
	t.Parallel()
	st, _ := newRecordStore(t)
	ctx := context.Background()

	const (
		sessionID = "session-closed-dispatch"
		token     = "mf-kan258-closed-dispatch"
	)
	projectKey := dispatchPairFixture(t, st, "closed-dispatch", sessionID, token)

	in := baseDispatch("implementer", "opus")
	in.SessionToken = token
	in.Key = "task-6-implementer"
	opened, err := st.RecordDispatch(ctx, projectKey, "kan-1", in)
	if err != nil {
		t.Fatalf("RecordDispatch (begin): %v", err)
	}

	endedAt := in.StartedAt.Add(20 * time.Minute)
	closed, err := st.EndDispatch(ctx, projectKey, "kan-1", records.DispatchEnd{
		SessionToken: token,
		Key:          "task-6-implementer",
		CommitSHA:    "abc1234",
		Outcome:      "completed",
		EndedAt:      endedAt,
	})
	if err != nil {
		t.Fatalf("EndDispatch: %v", err)
	}
	if closed.ID != opened.ID || closed.Seq != opened.Seq {
		t.Fatalf("EndDispatch returned dispatch %d/seq %d, want the row begin wrote (%d/seq %d)", closed.ID, closed.Seq, opened.ID, opened.Seq)
	}
	if closed.EndedAt == nil || !closed.EndedAt.Equal(endedAt) {
		t.Fatalf("EndedAt = %v, want %v -- an unclosed window claims later usage forever", closed.EndedAt, endedAt)
	}
	if closed.CommitSHA != "abc1234" || closed.Outcome != "completed" {
		t.Errorf("closed row = commit %q outcome %q, want abc1234/completed", closed.CommitSHA, closed.Outcome)
	}

	deltas, err := harvest.NewDispatchAttributor(st).Attribute(ctx, []harvest.Record{{
		Timestamp:   endedAt.Add(5 * time.Minute),
		SessionID:   sessionID,
		IsSidechain: true,
		Usage:       harvest.Usage{InputTokens: 999},
	}})
	if err != nil {
		t.Fatalf("Attribute: %v", err)
	}
	if len(deltas) != 0 {
		t.Errorf("deltas = %+v, want none -- usage after a dispatch closed belongs to no dispatch, and a window left open would claim it", deltas)
	}
}

// TestRecordDispatchIsIdempotentUnderTheSameKey pins the third property of
// the pair: recording the same dispatch twice records ONE dispatch.
//
// A record write that could not reach the store is journalled and replayed
// later, and a lost response is indistinguishable from a store that was
// never reached -- so a replay carrying a row the store already holds is
// ordinary, not exotic. Without a key to collide on, the replay allocated a
// fresh seq and inserted a second row for one logical dispatch, and every
// cost figure derived from this table counted that dispatch twice.
// UpsertFinding and SetFindingStatus were already idempotent; this was the
// write whose duplicate costs money.
func TestRecordDispatchIsIdempotentUnderTheSameKey(t *testing.T) {
	t.Parallel()
	st, _ := newRecordStore(t)
	ctx := context.Background()

	const token = "mf-kan258-replay"
	projectKey := fmt.Sprintf("proj-dispatch-replay-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")

	in := baseDispatch("implementer", "opus")
	in.SessionToken = token
	in.Key = "task-6-implementer"

	first, err := st.RecordDispatch(ctx, projectKey, "kan-1", in)
	if err != nil {
		t.Fatalf("RecordDispatch (first attempt): %v", err)
	}
	replayed, err := st.RecordDispatch(ctx, projectKey, "kan-1", in)
	if err != nil {
		t.Fatalf("RecordDispatch (replay): %v", err)
	}
	if replayed.ID != first.ID || replayed.Seq != first.Seq {
		t.Errorf("replay produced dispatch %d/seq %d, want the original %d/seq %d", replayed.ID, replayed.Seq, first.ID, first.Seq)
	}

	rec, err := st.RunRecord(ctx, projectKey, "kan-1")
	if err != nil {
		t.Fatalf("RunRecord: %v", err)
	}
	if len(rec.Dispatches) != 1 {
		t.Fatalf("the change holds %d dispatch rows, want 1 -- one logical dispatch, recorded twice, is one row", len(rec.Dispatches))
	}
	if rec.Dispatches[0].Key != "task-6-implementer" {
		t.Errorf("stored key = %q, want task-6-implementer", rec.Dispatches[0].Key)
	}

	// A different key under the same token is a different dispatch, so the
	// idempotency must not be "the store refuses a second dispatch".
	second := in
	second.Key = "task-7-implementer"
	if _, err := st.RecordDispatch(ctx, projectKey, "kan-1", second); err != nil {
		t.Fatalf("RecordDispatch (a genuinely different dispatch): %v", err)
	}
	rec, err = st.RunRecord(ctx, projectKey, "kan-1")
	if err != nil {
		t.Fatalf("RunRecord (after the second dispatch): %v", err)
	}
	if len(rec.Dispatches) != 2 {
		t.Fatalf("the change holds %d dispatch rows, want 2", len(rec.Dispatches))
	}
}

// TestEndDispatchReportsAKeyNamingNoDispatch pins that a key the change
// holds no dispatch under is reported rather than silently doing nothing.
// It is the answer internal/api turns into a 404 and the one 404 in this
// verb the CLI journals rather than refuses -- the begin it closes may
// still be queued ahead of it -- so a silent no-op here would lose the end
// entirely and leave the window open.
func TestEndDispatchReportsAKeyNamingNoDispatch(t *testing.T) {
	t.Parallel()
	st, _ := newRecordStore(t)
	ctx := context.Background()

	projectKey := fmt.Sprintf("proj-dispatch-end-404-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")

	_, err := st.EndDispatch(ctx, projectKey, "kan-1", records.DispatchEnd{
		SessionToken: "mf-kan258-nothing",
		Key:          "task-6-implementer",
		EndedAt:      time.Date(2026, 8, 22, 9, 30, 0, 0, time.UTC),
	})
	if !errors.Is(err, store.ErrDispatchNotFound) {
		t.Fatalf("EndDispatch for an unknown key = %v, want store.ErrDispatchNotFound", err)
	}
}

// TestMarkDispatchesUnattributed pins the dispatch-grain counterpart of a
// persisted give-up: every dispatch carrying the given session token has
// the reason merged into its metrics bag, a dispatch under a different
// token is untouched, and a dispatch that already carries a real tokens
// figure keeps it -- a dispatch that was measured and then had its session
// marked given up is a contradiction the store must not resolve by
// destroying the measurement.
func TestMarkDispatchesUnattributed(t *testing.T) {
	t.Parallel()
	st, _ := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-unattributed-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")

	const (
		tokenA = "mf-unattributed-a"
		tokenB = "mf-unattributed-b"
		reason = "session never bound"
	)

	unmeasured := baseDispatch("implementer", "opus")
	unmeasured.SessionToken = tokenA
	unmeasuredRecorded, err := st.RecordDispatch(ctx, projectKey, "kan-1", unmeasured)
	if err != nil {
		t.Fatalf("RecordDispatch unmeasured: %v", err)
	}

	measured := baseDispatch("reviewer", "sonnet")
	measured.SessionToken = tokenA
	measuredRecorded, err := st.RecordDispatch(ctx, projectKey, "kan-1", measured)
	if err != nil {
		t.Fatalf("RecordDispatch measured: %v", err)
	}
	if err := st.MergeDispatchMetrics(ctx, measuredRecorded.ID, json.RawMessage(`{"tokens":{"input":10}}`)); err != nil {
		t.Fatalf("MergeDispatchMetrics: %v", err)
	}

	untouched := baseDispatch("panel-fix", "opus")
	untouched.SessionToken = tokenB
	untouchedRecorded, err := st.RecordDispatch(ctx, projectKey, "kan-1", untouched)
	if err != nil {
		t.Fatalf("RecordDispatch untouched: %v", err)
	}

	if err := st.MarkDispatchesUnattributed(ctx, tokenA, reason, 0); err != nil {
		t.Fatalf("MarkDispatchesUnattributed: %v", err)
	}

	rec, err := st.RunRecord(ctx, projectKey, "kan-1")
	if err != nil {
		t.Fatalf("RunRecord: %v", err)
	}
	if len(rec.Dispatches) != 3 {
		t.Fatalf("RunRecord returned %d dispatches, want 3", len(rec.Dispatches))
	}
	byID := make(map[int64]json.RawMessage, len(rec.Dispatches))
	for _, d := range rec.Dispatches {
		byID[d.ID] = d.Metrics
	}

	if want := json.RawMessage(`{"unattributed":{"reason":"session never bound"}}`); !jsonEqual(t, byID[unmeasuredRecorded.ID], want) {
		t.Errorf("unmeasured dispatch metrics = %s, want %s -- candidates is omitted for a non-ambiguity reason", byID[unmeasuredRecorded.ID], want)
	}
	if want := json.RawMessage(`{"tokens":{"input":10},"unattributed":{"reason":"session never bound"}}`); !jsonEqual(t, byID[measuredRecorded.ID], want) {
		t.Errorf("measured dispatch metrics = %s, want %s -- a real tokens figure must survive the stamp", byID[measuredRecorded.ID], want)
	}
	if want := json.RawMessage(`{}`); !jsonEqual(t, byID[untouchedRecorded.ID], want) {
		t.Errorf("dispatch under a different token's metrics = %s, want %s -- the stamp must not reach a dispatch outside the given token", byID[untouchedRecorded.ID], want)
	}
}

// TestMarkDispatchesUnattributedRepeatStampIsIdempotent pins the repair for
// F18 (review panel round 1): unattributed.candidates is a snapshot fact,
// not a delta, so restamping the same ambiguity must never inflate it.
// attributeDispatches restamps on every harvest cycle that still sees the
// same unresolved ambiguity, and a give-up retried after a restart restamps
// too -- both are ordinary, repeated calls with the identical reason and
// candidates count, not a sign of a second, independent ambiguity. The
// stamp must therefore replace the "unattributed" key wholesale rather than
// summing its candidates leaf.
func TestMarkDispatchesUnattributedRepeatStampIsIdempotent(t *testing.T) {
	t.Parallel()
	st, _ := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-unattributed-repeat-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")

	const (
		token  = "mf-unattributed-repeat"
		reason = "matched more than one dispatch"
	)

	measured := baseDispatch("reviewer", "sonnet")
	measured.SessionToken = token
	measuredRecorded, err := st.RecordDispatch(ctx, projectKey, "kan-1", measured)
	if err != nil {
		t.Fatalf("RecordDispatch measured: %v", err)
	}
	if err := st.MergeDispatchMetrics(ctx, measuredRecorded.ID, json.RawMessage(`{"tokens":{"input":10}}`)); err != nil {
		t.Fatalf("MergeDispatchMetrics: %v", err)
	}

	// Two identical stamps, as a session that stays ambiguous across two
	// harvest cycles produces.
	if err := st.MarkDispatchesUnattributed(ctx, token, reason, 2); err != nil {
		t.Fatalf("MarkDispatchesUnattributed (1st): %v", err)
	}
	if err := st.MarkDispatchesUnattributed(ctx, token, reason, 2); err != nil {
		t.Fatalf("MarkDispatchesUnattributed (2nd): %v", err)
	}

	rec, err := st.RunRecord(ctx, projectKey, "kan-1")
	if err != nil {
		t.Fatalf("RunRecord: %v", err)
	}
	byID := make(map[int64]json.RawMessage, len(rec.Dispatches))
	for _, d := range rec.Dispatches {
		byID[d.ID] = d.Metrics
	}

	if want := json.RawMessage(`{"tokens":{"input":10},"unattributed":{"reason":"matched more than one dispatch","candidates":2}}`); !jsonEqual(t, byID[measuredRecorded.ID], want) {
		t.Errorf("metrics after two identical stamps = %s, want %s -- candidates must not double on a repeat stamp, and the real tokens figure must still survive", byID[measuredRecorded.ID], want)
	}

	// A third stamp with a different reason and candidates count -- as a
	// dispatch reattributed from one ambiguity into a different one would
	// produce -- must replace the stale reason and count wholesale, not
	// merge them.
	if err := st.MarkDispatchesUnattributed(ctx, token, "session never bound", 0); err != nil {
		t.Fatalf("MarkDispatchesUnattributed (reason change): %v", err)
	}

	rec, err = st.RunRecord(ctx, projectKey, "kan-1")
	if err != nil {
		t.Fatalf("RunRecord: %v", err)
	}
	byID = make(map[int64]json.RawMessage, len(rec.Dispatches))
	for _, d := range rec.Dispatches {
		byID[d.ID] = d.Metrics
	}

	if want := json.RawMessage(`{"tokens":{"input":10},"unattributed":{"reason":"session never bound"}}`); !jsonEqual(t, byID[measuredRecorded.ID], want) {
		t.Errorf("metrics after a reason change = %s, want %s -- the new stamp must replace the old reason and candidates, not retain a stale candidates figure", byID[measuredRecorded.ID], want)
	}
}

// TestGuardLogMigrationAppliesTwiceIdempotently is
// TestRunRecordsMigrationAppliesTwiceIdempotently's counterpart for this
// change's own migration file: applying the full embedded set twice must
// record 0018_guard_log.sql exactly once and leave both tables it creates
// in place.
func TestGuardLogMigrationAppliesTwiceIdempotently(t *testing.T) {
	t.Parallel()
	st, pool := newRecordStore(t)
	ctx := context.Background()

	if err := st.RunMigrations(ctx); err != nil {
		t.Fatalf("second RunMigrations call: %v", err)
	}

	var recorded int
	if err := pool.QueryRow(ctx,
		"SELECT count(*) FROM schema_migrations WHERE filename LIKE '0018\\_%'",
	).Scan(&recorded); err != nil {
		t.Fatalf("count schema_migrations rows for this change's migration: %v", err)
	}
	if recorded != 1 {
		t.Errorf("schema_migrations holds %d rows for 0018_*, want exactly 1 after two runs", recorded)
	}

	for _, table := range []string{"guard_verdicts", "incidents"} {
		var exists bool
		if err := pool.QueryRow(ctx,
			"SELECT EXISTS (SELECT 1 FROM information_schema.tables WHERE table_name = $1)", table,
		).Scan(&exists); err != nil {
			t.Fatalf("check for table %s: %v", table, err)
		}
		if !exists {
			t.Errorf("table %s does not exist after the migration ran", table)
		}
	}
}

// baseVerdict is the minimal valid verdict every case in this file starts
// from: the columns the schema marks NOT NULL and nothing else.
func baseVerdict(guard, verdict string, recordedAt time.Time) records.Verdict {
	return records.Verdict{
		Guard:      guard,
		Worktree:   "/tmp/worktree",
		Verdict:    verdict,
		RecordedAt: recordedAt,
	}
}

// TestRecordVerdictRoundTrips asserts RecordVerdict returns an allocated ID
// and that ListVerdicts reads the row back with Change joined in and
// FalsePositive false, exactly as an unflagged verdict should read.
func TestRecordVerdictRoundTrips(t *testing.T) {
	t.Parallel()
	st, _ := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-verdict-roundtrip-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")

	in := baseVerdict("check-unfinished-work", "OUTSTANDING: /tmp/worktree -- task 3 unchecked",
		time.Date(2026, 9, 1, 10, 0, 0, 0, time.UTC))
	got, err := st.RecordVerdict(ctx, projectKey, "kan-1", in)
	if err != nil {
		t.Fatalf("RecordVerdict: %v", err)
	}
	if got.ID == 0 {
		t.Errorf("RecordVerdict returned ID 0, want an allocated id")
	}

	list, err := st.ListVerdicts(ctx, projectKey, "", false)
	if err != nil {
		t.Fatalf("ListVerdicts: %v", err)
	}
	if len(list) != 1 {
		t.Fatalf("ListVerdicts returned %d rows, want 1", len(list))
	}
	row := list[0]
	if row.Change != "kan-1" {
		t.Errorf("Change = %q, want %q", row.Change, "kan-1")
	}
	if row.Guard != in.Guard || row.Worktree != in.Worktree || row.Verdict != in.Verdict {
		t.Errorf("ListVerdicts row = %+v, want guard/worktree/verdict of %+v round-tripped", row, in)
	}
	if !row.RecordedAt.Equal(in.RecordedAt) {
		t.Errorf("RecordedAt = %v, want %v", row.RecordedAt, in.RecordedAt)
	}
	if row.FalsePositive {
		t.Errorf("FalsePositive = true, want false for a verdict never flagged")
	}
	if row.FlaggedAt != nil {
		t.Errorf("FlaggedAt = %v, want nil for a verdict never flagged", row.FlaggedAt)
	}
}

// TestFlagVerdictFalsePositiveFlagsTheLatestForChangeAndGuard asserts
// FlagVerdictFalsePositive flags only the newest verdict for the (change,
// guard) pair it names -- not an older verdict for the same pair, and not a
// verdict recorded under the same change but a different guard -- and that
// flagging the same row a second time overwrites the reason rather than
// erroring or stacking a second flag.
func TestFlagVerdictFalsePositiveFlagsTheLatestForChangeAndGuard(t *testing.T) {
	t.Parallel()
	st, _ := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-verdict-flag-latest-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")

	older, err := st.RecordVerdict(ctx, projectKey, "kan-1", baseVerdict("check-unfinished-work",
		"OUTSTANDING: older", time.Date(2026, 9, 1, 9, 0, 0, 0, time.UTC)))
	if err != nil {
		t.Fatalf("RecordVerdict older: %v", err)
	}
	newer, err := st.RecordVerdict(ctx, projectKey, "kan-1", baseVerdict("check-unfinished-work",
		"OUTSTANDING: newer", time.Date(2026, 9, 1, 11, 0, 0, 0, time.UTC)))
	if err != nil {
		t.Fatalf("RecordVerdict newer: %v", err)
	}
	otherGuard, err := st.RecordVerdict(ctx, projectKey, "kan-1", baseVerdict("check-finish-preflight",
		"OUTSTANDING: other guard", time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC)))
	if err != nil {
		t.Fatalf("RecordVerdict other guard: %v", err)
	}

	flagged, err := st.FlagVerdictFalsePositive(ctx, projectKey, "kan-1",
		records.VerdictFlag{Guard: "check-unfinished-work", Reason: "verified structural"})
	if err != nil {
		t.Fatalf("FlagVerdictFalsePositive: %v", err)
	}
	if flagged.ID != newer.ID {
		t.Errorf("FlagVerdictFalsePositive flagged id %d, want the newest verdict's id %d", flagged.ID, newer.ID)
	}
	if !flagged.FalsePositive {
		t.Errorf("FalsePositive = false, want true after flagging")
	}
	if flagged.FalsePositiveReason != "verified structural" {
		t.Errorf("FalsePositiveReason = %q, want %q", flagged.FalsePositiveReason, "verified structural")
	}
	if flagged.FlaggedAt == nil {
		t.Fatalf("FlaggedAt = nil, want a timestamp after flagging")
	}

	list, err := st.ListVerdicts(ctx, projectKey, "check-unfinished-work", false)
	if err != nil {
		t.Fatalf("ListVerdicts: %v", err)
	}
	byID := make(map[int64]records.Verdict, len(list))
	for _, v := range list {
		byID[v.ID] = v
	}
	if byID[older.ID].FalsePositive {
		t.Errorf("older verdict was flagged, want only the newest for this change+guard flagged")
	}
	if !byID[newer.ID].FalsePositive {
		t.Errorf("newer verdict was not flagged")
	}
	otherList, err := st.ListVerdicts(ctx, projectKey, "check-finish-preflight", false)
	if err != nil {
		t.Fatalf("ListVerdicts other guard: %v", err)
	}
	for _, v := range otherList {
		if v.ID == otherGuard.ID && v.FalsePositive {
			t.Errorf("a different guard's verdict was flagged by a call naming check-unfinished-work")
		}
	}

	reflagged, err := st.FlagVerdictFalsePositive(ctx, projectKey, "kan-1",
		records.VerdictFlag{Guard: "check-unfinished-work", Reason: "second reason"})
	if err != nil {
		t.Fatalf("FlagVerdictFalsePositive (re-flag): %v", err)
	}
	if reflagged.ID != newer.ID {
		t.Errorf("re-flag flagged id %d, want the same row %d", reflagged.ID, newer.ID)
	}
	if reflagged.FalsePositiveReason != "second reason" {
		t.Errorf("FalsePositiveReason after re-flag = %q, want the overwritten reason %q", reflagged.FalsePositiveReason, "second reason")
	}
}

// TestFlagVerdictFalsePositiveReportsNoVerdict asserts flagging a
// (change, guard) pair the store holds no verdict for is a reported error,
// not a silent no-op -- the same not-found reporting EndDispatch gives an
// unknown (session token, key) pair, and the same sentinel this store
// already exports for exactly that shape of failure.
func TestFlagVerdictFalsePositiveReportsNoVerdict(t *testing.T) {
	t.Parallel()
	st, _ := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-verdict-flag-missing-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")

	_, err := st.FlagVerdictFalsePositive(ctx, projectKey, "kan-1",
		records.VerdictFlag{Guard: "check-unfinished-work", Reason: "no such verdict exists"})
	if !errors.Is(err, store.ErrDispatchNotFound) {
		t.Errorf("FlagVerdictFalsePositive error = %v, want errors.Is(_, store.ErrDispatchNotFound)", err)
	}
}

// TestUnflagVerdictClearsTheFlag asserts UnflagVerdict clears a verdict's
// false-positive flag, reason and flagged_at by row id, and that an id no row
// has is ErrDispatchNotFound (kan-1003: verdict 646 was flagged in error).
func TestUnflagVerdictClearsTheFlag(t *testing.T) {
	t.Parallel()
	st, _ := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-verdict-unflag-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")
	const guard = "check-unfinished-work"

	v, err := st.RecordVerdict(ctx, projectKey, "kan-1", baseVerdict(guard,
		"CLEAR", time.Date(2026, 9, 1, 9, 0, 0, 0, time.UTC)))
	if err != nil {
		t.Fatalf("RecordVerdict: %v", err)
	}
	if _, err := st.FlagVerdictFalsePositive(ctx, projectKey, "kan-1",
		records.VerdictFlag{Guard: guard, Reason: "flagged in error"}); err != nil {
		t.Fatalf("FlagVerdictFalsePositive: %v", err)
	}
	if err := st.UnflagVerdict(ctx, v.ID); err != nil {
		t.Fatalf("UnflagVerdict: %v", err)
	}

	flagged, err := st.ListVerdicts(ctx, projectKey, guard, true)
	if err != nil {
		t.Fatalf("ListVerdicts flagged: %v", err)
	}
	if len(flagged) != 0 {
		t.Errorf("flagged verdicts after unflag = %d, want 0", len(flagged))
	}
	all, err := st.ListVerdicts(ctx, projectKey, guard, false)
	if err != nil {
		t.Fatalf("ListVerdicts: %v", err)
	}
	if len(all) != 1 || all[0].ID != v.ID {
		t.Fatalf("ListVerdicts = %+v, want the one verdict %d", all, v.ID)
	}
	if all[0].FalsePositive || all[0].FalsePositiveReason != "" || all[0].FlaggedAt != nil {
		t.Errorf("after unflag: FalsePositive=%v reason=%q FlaggedAt=%v, want false, empty, nil",
			all[0].FalsePositive, all[0].FalsePositiveReason, all[0].FlaggedAt)
	}

	if err := st.UnflagVerdict(ctx, -1); !errors.Is(err, store.ErrDispatchNotFound) {
		t.Errorf("UnflagVerdict(unknown id) error = %v, want errors.Is(_, store.ErrDispatchNotFound)", err)
	}
}

// TestListVerdictsFiltersByGuardAndFlag asserts ListVerdicts' two filters
// compose independently and that, whichever filter is applied, the result
// is newest first.
func TestListVerdictsFiltersByGuardAndFlag(t *testing.T) {
	t.Parallel()
	st, _ := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-verdict-list-filter-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")

	a, err := st.RecordVerdict(ctx, projectKey, "kan-1", baseVerdict("check-unfinished-work", "first",
		time.Date(2026, 9, 1, 9, 0, 0, 0, time.UTC)))
	if err != nil {
		t.Fatalf("RecordVerdict a: %v", err)
	}
	b, err := st.RecordVerdict(ctx, projectKey, "kan-1", baseVerdict("check-unfinished-work", "second",
		time.Date(2026, 9, 1, 10, 0, 0, 0, time.UTC)))
	if err != nil {
		t.Fatalf("RecordVerdict b: %v", err)
	}
	c, err := st.RecordVerdict(ctx, projectKey, "kan-1", baseVerdict("check-finish-preflight", "third",
		time.Date(2026, 9, 1, 11, 0, 0, 0, time.UTC)))
	if err != nil {
		t.Fatalf("RecordVerdict c: %v", err)
	}
	if _, err := st.FlagVerdictFalsePositive(ctx, projectKey, "kan-1",
		records.VerdictFlag{Guard: "check-unfinished-work", Reason: "flagged"}); err != nil {
		t.Fatalf("FlagVerdictFalsePositive: %v", err)
	}

	byGuard, err := st.ListVerdicts(ctx, projectKey, "check-unfinished-work", false)
	if err != nil {
		t.Fatalf("ListVerdicts by guard: %v", err)
	}
	if len(byGuard) != 2 {
		t.Fatalf("ListVerdicts by guard returned %d rows, want 2", len(byGuard))
	}
	if byGuard[0].ID != b.ID || byGuard[1].ID != a.ID {
		t.Errorf("ListVerdicts by guard = [%d, %d], want newest first [%d, %d]", byGuard[0].ID, byGuard[1].ID, b.ID, a.ID)
	}
	for _, v := range byGuard {
		if v.ID == c.ID {
			t.Errorf("ListVerdicts by guard %q returned a row for a different guard", "check-unfinished-work")
		}
	}

	flaggedOnly, err := st.ListVerdicts(ctx, projectKey, "", true)
	if err != nil {
		t.Fatalf("ListVerdicts falsePositiveOnly: %v", err)
	}
	if len(flaggedOnly) != 1 || flaggedOnly[0].ID != b.ID {
		t.Errorf("ListVerdicts falsePositiveOnly = %+v, want exactly the flagged verdict %d", flaggedOnly, b.ID)
	}

	all, err := st.ListVerdicts(ctx, projectKey, "", false)
	if err != nil {
		t.Fatalf("ListVerdicts unfiltered: %v", err)
	}
	if len(all) != 3 || all[0].ID != c.ID || all[1].ID != b.ID || all[2].ID != a.ID {
		t.Errorf("ListVerdicts unfiltered = %+v, want newest first [%d, %d, %d]", all, c.ID, b.ID, a.ID)
	}
}

func baseSubstitution(guard, shape, substitution string, recordedAt time.Time) records.Substitution {
	return records.Substitution{
		Guard:        guard,
		Shape:        shape,
		Substitution: substitution,
		RecordedAt:   recordedAt,
	}
}

// TestRecordSubstitutionRoundTrip asserts RecordSubstitution returns an
// allocated ID and that ListSubstitutions reads the row back with Change
// joined in, exactly as a verdict round-trips -- a substitution is the
// same shape of row, one per hand-substitution, never deduplicated.
func TestRecordSubstitutionRoundTrip(t *testing.T) {
	t.Parallel()
	st, _ := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-substitution-roundtrip-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")

	in := baseSubstitution("gather-dispatch-context", "cross-repo",
		"ran git -C each repo rev-parse HEAD by hand and composed the bundle",
		time.Date(2026, 9, 13, 10, 0, 0, 0, time.UTC))
	got, err := st.RecordSubstitution(ctx, projectKey, "kan-1", in)
	if err != nil {
		t.Fatalf("RecordSubstitution: %v", err)
	}
	if got.ID == 0 {
		t.Errorf("RecordSubstitution returned ID 0, want an allocated id")
	}

	list, err := st.ListSubstitutions(ctx, projectKey, "", "")
	if err != nil {
		t.Fatalf("ListSubstitutions: %v", err)
	}
	if len(list) != 1 {
		t.Fatalf("ListSubstitutions returned %d rows, want 1", len(list))
	}
	row := list[0]
	if row.Change != "kan-1" {
		t.Errorf("Change = %q, want %q", row.Change, "kan-1")
	}
	if row.Guard != in.Guard || row.Shape != in.Shape || row.Substitution != in.Substitution {
		t.Errorf("ListSubstitutions row = %+v, want guard/shape/substitution of %+v round-tripped", row, in)
	}
	if !row.RecordedAt.Equal(in.RecordedAt) {
		t.Errorf("RecordedAt = %v, want %v", row.RecordedAt, in.RecordedAt)
	}
}

// TestRecordVerifyRunRoundTrip asserts RecordVerifyRun allocates an id,
// ListVerifyRuns reads rows back oldest first, and an unknown change is
// ErrChangeNotFound.
func TestRecordVerifyRunRoundTrip(t *testing.T) {
	t.Parallel()
	st, _ := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-verify-run-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")

	later := records.VerifyRun{Kind: "recapture", Label: "visual", Seconds: 30, Tests: 5, Failed: 0, ExitCode: 0,
		RecordedAt: time.Date(2026, 11, 18, 10, 5, 0, 0, time.UTC)}
	earlier := records.VerifyRun{Kind: "run-verify-list", Label: "test", Seconds: 12, Tests: 40, Failed: 2, ExitCode: 1,
		RecordedAt: time.Date(2026, 11, 18, 10, 0, 0, 0, time.UTC)}
	for _, in := range []records.VerifyRun{later, earlier} {
		got, err := st.RecordVerifyRun(ctx, projectKey, "kan-1", in)
		if err != nil {
			t.Fatalf("RecordVerifyRun: %v", err)
		}
		if got.ID == 0 {
			t.Errorf("RecordVerifyRun returned ID 0, want an allocated id")
		}
	}

	list, err := st.ListVerifyRuns(ctx, projectKey, "kan-1")
	if err != nil {
		t.Fatalf("ListVerifyRuns: %v", err)
	}
	if len(list) != 2 {
		t.Fatalf("ListVerifyRuns returned %d rows, want 2", len(list))
	}
	for i, want := range []records.VerifyRun{earlier, later} {
		got := list[i]
		got.ID = 0
		if !got.RecordedAt.Equal(want.RecordedAt) {
			t.Errorf("row %d RecordedAt = %v, want %v", i, got.RecordedAt, want.RecordedAt)
		}
		got.RecordedAt = want.RecordedAt
		if got != want {
			t.Errorf("row %d = %+v, want %+v", i, got, want)
		}
	}

	if _, err := st.RecordVerifyRun(ctx, projectKey, "nope", earlier); !errors.Is(err, store.ErrChangeNotFound) {
		t.Errorf("RecordVerifyRun on unknown change: error = %v, want ErrChangeNotFound", err)
	}
}

// TestStoreRejectsSubstitutionShapeOutsideVocabulary asserts the migration's
// own CHECK is the schema-level backstop behind ApplySubstitutionRecord's
// validation: a row written past the API layer with a shape outside the
// closed vocabulary is refused by Postgres, never stored (panel F4).
func TestStoreRejectsSubstitutionShapeOutsideVocabulary(t *testing.T) {
	t.Parallel()
	st, pool := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-substitution-check-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")

	_, err := pool.Exec(ctx, `
		INSERT INTO guard_substitutions (change_id, guard, shape, substitution, recorded_at)
		SELECT c.id, 'g', 'all', 's', now() FROM changes c
		WHERE c.project_key = $1 AND c.name = 'kan-1'
	`, projectKey)
	if err == nil || !strings.Contains(err.Error(), "guard_substitutions_shape_check") {
		t.Fatalf("INSERT with shape 'all' error = %v, want the guard_substitutions_shape_check violation", err)
	}
}

// TestRecordSubstitutionReportsUnknownChange asserts an unknown
// (projectKey, change) pair is ErrChangeNotFound -- the same sentinel
// RecordVerdict returns for the same shape of failure.
func TestRecordSubstitutionReportsUnknownChange(t *testing.T) {
	t.Parallel()
	st, _ := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-substitution-missing-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")

	_, err := st.RecordSubstitution(ctx, projectKey, "kan-nope", baseSubstitution(
		"gather-dispatch-context", "cross-repo", "n/a", time.Now()))
	if !errors.Is(err, store.ErrChangeNotFound) {
		t.Errorf("RecordSubstitution error = %v, want errors.Is(_, store.ErrChangeNotFound)", err)
	}
}

// TestListSubstitutionsFilters asserts ListSubstitutions' two filters
// compose independently and that, whichever filter is applied, the result
// is newest first.
func TestListSubstitutionsFilters(t *testing.T) {
	t.Parallel()
	st, _ := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-substitution-filter-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")

	a, err := st.RecordSubstitution(ctx, projectKey, "kan-1", baseSubstitution(
		"gather-dispatch-context", "cross-repo", "first", time.Date(2026, 9, 13, 9, 0, 0, 0, time.UTC)))
	if err != nil {
		t.Fatalf("RecordSubstitution a: %v", err)
	}
	b, err := st.RecordSubstitution(ctx, projectKey, "kan-1", baseSubstitution(
		"gather-dispatch-context", "single-repo", "second", time.Date(2026, 9, 13, 10, 0, 0, 0, time.UTC)))
	if err != nil {
		t.Fatalf("RecordSubstitution b: %v", err)
	}
	c, err := st.RecordSubstitution(ctx, projectKey, "kan-1", baseSubstitution(
		"check-task-commit-fields", "cross-repo", "third", time.Date(2026, 9, 13, 11, 0, 0, 0, time.UTC)))
	if err != nil {
		t.Fatalf("RecordSubstitution c: %v", err)
	}

	byGuard, err := st.ListSubstitutions(ctx, projectKey, "gather-dispatch-context", "")
	if err != nil {
		t.Fatalf("ListSubstitutions by guard: %v", err)
	}
	if len(byGuard) != 2 || byGuard[0].ID != b.ID || byGuard[1].ID != a.ID {
		t.Errorf("by guard = %+v, want newest first [%d, %d]", byGuard, b.ID, a.ID)
	}

	byShape, err := st.ListSubstitutions(ctx, projectKey, "", "cross-repo")
	if err != nil {
		t.Fatalf("ListSubstitutions by shape: %v", err)
	}
	if len(byShape) != 2 || byShape[0].ID != c.ID || byShape[1].ID != a.ID {
		t.Errorf("by shape = %+v, want newest first [%d, %d]", byShape, c.ID, a.ID)
	}

	all, err := st.ListSubstitutions(ctx, projectKey, "", "")
	if err != nil {
		t.Fatalf("ListSubstitutions unfiltered: %v", err)
	}
	if len(all) != 3 || all[0].ID != c.ID || all[1].ID != b.ID || all[2].ID != a.ID {
		t.Errorf("unfiltered = %+v, want newest first [%d, %d, %d]", all, c.ID, b.ID, a.ID)
	}
}

// TestRecordIncidentWithAndWithoutAChange asserts Change is optional on the
// write side -- empty stores NULL and reads back empty, a known change
// resolves to its name, and an unknown change name is the same not-found
// error RecordDispatch gives for the same shape of failure -- and that a
// zero OccurredAt takes the column's own now() default instead of storing
// the zero time literally.
func TestRecordIncidentWithAndWithoutAChange(t *testing.T) {
	t.Parallel()
	st, _ := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-incident-change-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")

	before := time.Now().Add(-time.Minute)

	noChange, err := st.RecordIncident(ctx, projectKey, records.Incident{
		Guard: "check-task-commit-fields", Symptom: "planning dir wiped",
		Recovery: "restored from stash", MinutesLost: 55,
	})
	if err != nil {
		t.Fatalf("RecordIncident without a change: %v", err)
	}
	if noChange.Change != "" {
		t.Errorf("Change = %q, want empty for an incident recorded with no change", noChange.Change)
	}
	if noChange.OccurredAt.Before(before) {
		t.Errorf("OccurredAt = %v, want the column default (roughly now), not the zero time", noChange.OccurredAt)
	}

	withChange, err := st.RecordIncident(ctx, projectKey, records.Incident{
		Change: "kan-1", Guard: "check-unfinished-work", Symptom: "false OUTSTANDING",
		Recovery: "hand-verified and overridden", MinutesLost: 5,
	})
	if err != nil {
		t.Fatalf("RecordIncident with a known change: %v", err)
	}
	if withChange.Change != "kan-1" {
		t.Errorf("Change = %q, want %q", withChange.Change, "kan-1")
	}

	_, err = st.RecordIncident(ctx, projectKey, records.Incident{
		Change: "kan-does-not-exist", Guard: "check-unfinished-work", Symptom: "x", Recovery: "y",
	})
	if !errors.Is(err, store.ErrChangeNotFound) {
		t.Errorf("RecordIncident with an unknown change error = %v, want errors.Is(_, store.ErrChangeNotFound)", err)
	}
}

// TestListIncidentsNewestFirst asserts ListIncidents orders newest first
// and that the project filter excludes another project's rows.
func TestListIncidentsNewestFirst(t *testing.T) {
	t.Parallel()
	st, _ := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-incident-list-%d", time.Now().UnixNano())
	otherProjectKey := fmt.Sprintf("proj-incident-list-other-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")
	seedChange(t, st, otherProjectKey, "kan-2")

	older, err := st.RecordIncident(ctx, projectKey, records.Incident{
		Guard: "check-unfinished-work", Symptom: "older", Recovery: "r", MinutesLost: 1,
	})
	if err != nil {
		t.Fatalf("RecordIncident older: %v", err)
	}
	time.Sleep(2 * time.Millisecond)
	newer, err := st.RecordIncident(ctx, projectKey, records.Incident{
		Guard: "check-unfinished-work", Symptom: "newer", Recovery: "r", MinutesLost: 2,
	})
	if err != nil {
		t.Fatalf("RecordIncident newer: %v", err)
	}
	if _, err := st.RecordIncident(ctx, otherProjectKey, records.Incident{
		Change: "kan-2", Guard: "check-unfinished-work", Symptom: "other project", Recovery: "r", MinutesLost: 3,
	}); err != nil {
		t.Fatalf("RecordIncident other project: %v", err)
	}

	list, err := st.ListIncidents(ctx, projectKey)
	if err != nil {
		t.Fatalf("ListIncidents: %v", err)
	}
	if len(list) != 2 {
		t.Fatalf("ListIncidents returned %d rows, want 2 (the other project's row must be excluded)", len(list))
	}
	if list[0].ID != newer.ID || list[1].ID != older.ID {
		t.Errorf("ListIncidents = [%d, %d], want newest first [%d, %d]", list[0].ID, list[1].ID, newer.ID, older.ID)
	}
}

// TestRecordDecisionUpsertsPerSession asserts (change_id, session_token) is
// the upsert key design.md's decisions-jsonb-row decision names: recording
// twice under the same token leaves exactly one row, and the second call's
// body is the one that survives -- the same "second write wins" shape
// UpsertFinding gives a ref.
func TestRecordDecisionUpsertsPerSession(t *testing.T) {
	t.Parallel()
	st, pool := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-decision-upsert-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")

	first, created, err := st.RecordDecision(ctx, projectKey, "kan-1", records.Decision{
		SessionToken: "sess-1",
		Decision:     json.RawMessage(`{"class":"small"}`),
	})
	if err != nil {
		t.Fatalf("first RecordDecision: %v", err)
	}
	if !created {
		t.Errorf("first RecordDecision created = false, want true")
	}

	second, created, err := st.RecordDecision(ctx, projectKey, "kan-1", records.Decision{
		SessionToken: "sess-1",
		Decision:     json.RawMessage(`{"class":"regular"}`),
	})
	if err != nil {
		t.Fatalf("second RecordDecision: %v", err)
	}
	if created {
		t.Errorf("second RecordDecision created = true, want false (same session token)")
	}
	if second.ID != first.ID {
		t.Errorf("second RecordDecision ID = %d, want %d (same row, updated)", second.ID, first.ID)
	}
	var gotClass struct {
		Class string `json:"class"`
	}
	if err := json.Unmarshal(second.Decision, &gotClass); err != nil {
		t.Fatalf("unmarshal second RecordDecision Decision: %v", err)
	}
	if gotClass.Class != "regular" {
		t.Errorf("second RecordDecision Decision class = %q, want %q (the second call's body to win)", gotClass.Class, "regular")
	}

	var count int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM decisions WHERE session_token = 'sess-1'").Scan(&count); err != nil {
		t.Fatalf("count decisions rows: %v", err)
	}
	if count != 1 {
		t.Errorf("decisions holds %d rows for sess-1, want exactly 1", count)
	}

	if _, _, err := st.RecordDecision(ctx, projectKey, "kan-does-not-exist", records.Decision{
		SessionToken: "sess-2", Decision: json.RawMessage(`{}`),
	}); !errors.Is(err, store.ErrChangeNotFound) {
		t.Errorf("RecordDecision with an unknown change error = %v, want errors.Is(_, store.ErrChangeNotFound)", err)
	}

	if _, _, err := st.RecordDecision(ctx, projectKey, "kan-1", records.Decision{
		SessionToken: "", Decision: json.RawMessage(`{}`),
	}); !errors.Is(err, store.ErrInvalidDecision) {
		t.Errorf("RecordDecision with an empty session token error = %v, want errors.Is(_, store.ErrInvalidDecision)", err)
	}

	if _, _, err := st.RecordDecision(ctx, projectKey, "kan-1", records.Decision{
		SessionToken: "sess-3", Decision: json.RawMessage(`not json`),
	}); !errors.Is(err, store.ErrInvalidDecision) {
		t.Errorf("RecordDecision with invalid JSON error = %v, want errors.Is(_, store.ErrInvalidDecision)", err)
	}
}

// TestRecordDecisionKeepsSuppliedRecordedAt asserts a decision carrying its
// own RecordedAt is stored at that instant rather than at now() -- what
// lets cmd/uitest-seed anchor its fixture decisions on fixtureNow, so the
// Decisions view's period filter still finds them weeks later -- while a
// zero RecordedAt keeps the now() default every `flow record decision`
// call relies on.
func TestRecordDecisionKeepsSuppliedRecordedAt(t *testing.T) {
	t.Parallel()
	st, _ := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-decision-at-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")

	at := time.Date(2026, 8, 15, 8, 0, 0, 0, time.UTC)
	got, _, err := st.RecordDecision(ctx, projectKey, "kan-1", records.Decision{
		SessionToken: "sess-at", RecordedAt: at, Decision: json.RawMessage(`{"n":1}`),
	})
	if err != nil {
		t.Fatalf("RecordDecision with RecordedAt: %v", err)
	}
	if !got.RecordedAt.Equal(at) {
		t.Errorf("RecordedAt = %v, want %v", got.RecordedAt, at)
	}

	before := time.Now().Add(-time.Minute)
	got, _, err = st.RecordDecision(ctx, projectKey, "kan-1", records.Decision{
		SessionToken: "sess-now", Decision: json.RawMessage(`{"n":2}`),
	})
	if err != nil {
		t.Fatalf("RecordDecision without RecordedAt: %v", err)
	}
	if got.RecordedAt.Before(before) {
		t.Errorf("RecordedAt = %v, want now() for a zero RecordedAt", got.RecordedAt)
	}
}

// TestListDecisionsNewestFirst asserts ListDecisions orders newest first
// and that the project filter excludes another project's rows -- the same
// shape TestListIncidentsNewestFirst asserts for incidents.
func TestListDecisionsNewestFirst(t *testing.T) {
	t.Parallel()
	st, _ := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-decision-list-%d", time.Now().UnixNano())
	otherProjectKey := fmt.Sprintf("proj-decision-list-other-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")
	seedChange(t, st, otherProjectKey, "kan-2")

	older, _, err := st.RecordDecision(ctx, projectKey, "kan-1", records.Decision{
		SessionToken: "sess-older", Decision: json.RawMessage(`{"n":1}`),
	})
	if err != nil {
		t.Fatalf("RecordDecision older: %v", err)
	}
	time.Sleep(2 * time.Millisecond)
	newer, _, err := st.RecordDecision(ctx, projectKey, "kan-1", records.Decision{
		SessionToken: "sess-newer", Decision: json.RawMessage(`{"n":2}`),
	})
	if err != nil {
		t.Fatalf("RecordDecision newer: %v", err)
	}
	if _, _, err := st.RecordDecision(ctx, otherProjectKey, "kan-2", records.Decision{
		SessionToken: "sess-other", Decision: json.RawMessage(`{"n":3}`),
	}); err != nil {
		t.Fatalf("RecordDecision other project: %v", err)
	}

	list, err := st.ListDecisions(ctx, projectKey, "kan-1")
	if err != nil {
		t.Fatalf("ListDecisions: %v", err)
	}
	if len(list) != 2 {
		t.Fatalf("ListDecisions returned %d rows, want 2 (the other project's row must be excluded)", len(list))
	}
	if list[0].ID != newer.ID || list[1].ID != older.ID {
		t.Errorf("ListDecisions = [%d, %d], want newest first [%d, %d]", list[0].ID, list[1].ID, newer.ID, older.ID)
	}
}

// TestRecordDispatchStoresEffort pins design.md's Enforcement rule that an
// absent effort is a known fact -- the dispatcher set none -- never an
// unknown one: a dispatch recorded with no Effort must read back "default"
// rather than an empty string or NULL, and one recorded with an explicit
// effort must read back exactly that word.
func TestRecordDispatchStoresEffort(t *testing.T) {
	t.Parallel()
	st, _ := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-record-effort-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")

	withNoEffort := baseDispatch("implementer", "opus")
	stored, err := st.RecordDispatch(ctx, projectKey, "kan-1", withNoEffort)
	if err != nil {
		t.Fatalf("RecordDispatch (no effort): %v", err)
	}
	if stored.Effort != "default" {
		t.Errorf("RecordDispatch's own return: Effort = %q, want %q for a dispatch recorded with none", stored.Effort, "default")
	}

	withEffort := baseDispatch("reviewer", "sonnet")
	withEffort.Effort = "high"
	if _, err := st.RecordDispatch(ctx, projectKey, "kan-1", withEffort); err != nil {
		t.Fatalf("RecordDispatch (effort=high): %v", err)
	}

	rec, err := st.RunRecord(ctx, projectKey, "kan-1")
	if err != nil {
		t.Fatalf("RunRecord: %v", err)
	}
	if len(rec.Dispatches) != 2 {
		t.Fatalf("RunRecord returned %d dispatches, want 2", len(rec.Dispatches))
	}
	if rec.Dispatches[0].Effort != "default" {
		t.Errorf("stored row 1: Effort = %q, want %q -- re-read from Postgres, not just RecordDispatch's own return", rec.Dispatches[0].Effort, "default")
	}
	if rec.Dispatches[1].Effort != "high" {
		t.Errorf("stored row 2: Effort = %q, want %q -- re-read from Postgres, not just RecordDispatch's own return", rec.Dispatches[1].Effort, "high")
	}
}

// --- pass log (KAN-331) ---

// TestRecordPanelPassAndMutation pins the two pass-log writes: append-only
// inserts that allocate ids in call order, carry round verbatim, and refuse
// an unknown change with ErrChangeNotFound.
func TestRecordPanelPassAndMutation(t *testing.T) {
	t.Parallel()
	st, _ := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-passlog-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")

	first, err := st.RecordPass(ctx, projectKey, "kan-1", records.Pass{Round: 0, Note: "roster: full"})
	if err != nil {
		t.Fatalf("RecordPass: %v", err)
	}
	second, err := st.RecordPass(ctx, projectKey, "kan-1", records.Pass{Round: 1, Note: "not re-run — nothing new"})
	if err != nil {
		t.Fatalf("second RecordPass: %v", err)
	}
	if second.ID <= first.ID {
		t.Errorf("second pass ID = %d, want greater than %d (append order)", second.ID, first.ID)
	}

	mut, err := st.RecordMutation(ctx, projectKey, "kan-1", records.Mutation{
		Round: 1, Path: "src/foo.go", Mutated: "flipped the guard", Test: "TestFoo",
	})
	if err != nil {
		t.Fatalf("RecordMutation: %v", err)
	}
	if mut.Round != 1 || mut.Path != "src/foo.go" || mut.Mutated != "flipped the guard" || mut.Test != "TestFoo" {
		t.Errorf("mutation row = %+v, want the fields verbatim", mut)
	}

	if _, err := st.RecordPass(ctx, projectKey, "kan-404", records.Pass{Note: "x"}); !errors.Is(err, store.ErrChangeNotFound) {
		t.Errorf("RecordPass on an unknown change = %v, want ErrChangeNotFound", err)
	}
	if _, err := st.RecordMutation(ctx, projectKey, "kan-404", records.Mutation{Path: "p", Mutated: "m", Test: "t"}); !errors.Is(err, store.ErrChangeNotFound) {
		t.Errorf("RecordMutation on an unknown change = %v, want ErrChangeNotFound", err)
	}
}

// TestRecordPassDropsAnIdenticalNote pins kan-1040's doubled pass line: a
// note recorded twice for one round keeps one row, while a different note or
// round is still added.
func TestRecordPassDropsAnIdenticalNote(t *testing.T) {
	t.Parallel()
	st, _ := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-passdedup-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")

	first, err := st.RecordPass(ctx, projectKey, "kan-1", records.Pass{Round: 0, Note: "n"})
	if err != nil {
		t.Fatalf("RecordPass: %v", err)
	}
	again, err := st.RecordPass(ctx, projectKey, "kan-1", records.Pass{Round: 0, Note: "n"})
	if err != nil {
		t.Fatalf("second RecordPass: %v", err)
	}
	if again.ID != first.ID {
		t.Errorf("identical pass ID = %d, want the first row's %d", again.ID, first.ID)
	}
	for _, p := range []records.Pass{{Round: 0, Note: "m"}, {Round: 1, Note: "n"}} {
		if _, err := st.RecordPass(ctx, projectKey, "kan-1", p); err != nil {
			t.Fatalf("RecordPass %+v: %v", p, err)
		}
	}
	run, err := st.RunRecord(ctx, projectKey, "kan-1")
	if err != nil {
		t.Fatalf("RunRecord: %v", err)
	}
	if len(run.Passes) != 3 {
		t.Fatalf("passes = %+v, want 3", run.Passes)
	}
	if err := st.DropPass(ctx, first.ID); err != nil {
		t.Fatalf("DropPass: %v", err)
	}
	if err := st.DropPass(ctx, first.ID); err == nil {
		t.Errorf("DropPass of an unknown id = nil, want an error")
	}
}

// TestRunRecordCarriesPassLog pins that the whole-record read returns the
// pass-log rows beside the dispatches and findings, ordered by round then
// id, inside the same REPEATABLE READ snapshot.
func TestRunRecordCarriesPassLog(t *testing.T) {
	t.Parallel()
	st, _ := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-passlog-run-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")

	for _, p := range []records.Pass{
		{Round: 1, Note: "second round entry"},
		{Round: 0, Note: "initial panel entry"},
	} {
		if _, err := st.RecordPass(ctx, projectKey, "kan-1", p); err != nil {
			t.Fatalf("RecordPass: %v", err)
		}
	}
	if _, err := st.RecordMutation(ctx, projectKey, "kan-1", records.Mutation{
		Round: 1, Path: "p", Mutated: "none", Test: "equivalent",
	}); err != nil {
		t.Fatalf("RecordMutation: %v", err)
	}

	run, err := st.RunRecord(ctx, projectKey, "kan-1")
	if err != nil {
		t.Fatalf("RunRecord: %v", err)
	}
	if len(run.Passes) != 2 {
		t.Fatalf("RunRecord carries %d passes, want 2", len(run.Passes))
	}
	if run.Passes[0].Round != 0 || run.Passes[1].Round != 1 {
		t.Errorf("passes = %+v, want round 0 first", run.Passes)
	}
	if len(run.Mutations) != 1 || run.Mutations[0].Round != 1 {
		t.Errorf("mutations = %+v, want the one round-1 row", run.Mutations)
	}
}

// --- finding lineage (KAN-507) ---

// TestUpsertFindingLineageRoundTrip asserts the whole of the lineage
// contract in one store round trip: a supersedes link survives the write,
// a regression-of link survives the write, an unlinked finding reads back
// with neither, and a restatement that carries no lineage clears the
// columns -- the upsert replaces the whole row, exactly as it does for
// note and severity, so a fix round restating a finding is never haunted
// by a link its caller did not restate.
func TestUpsertFindingLineageRoundTrip(t *testing.T) {
	t.Parallel()
	st, _ := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-record-finding-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")

	for _, ref := range []string{"F1", "F2", "F3"} {
		if _, _, err := st.UpsertFinding(ctx, projectKey, "kan-1", baseFinding(ref, 0)); err != nil {
			t.Fatalf("record %s: %v", ref, err)
		}
	}

	superseding := baseFinding("F2", 1)
	superseding.Supersedes = "F1"
	got, created, err := st.UpsertFinding(ctx, projectKey, "kan-1", superseding)
	if err != nil {
		t.Fatalf("upsert F2 with supersedes: %v", err)
	}
	if created {
		t.Error("F2's second write reported created, want updated -- the API answers 200 on this")
	}
	if got.Supersedes != "F1" {
		t.Errorf("returned supersedes = %q, want F1", got.Supersedes)
	}

	regressed := baseFinding("F3", 1)
	regressed.RegressionOf = "F1"
	if _, _, err := st.UpsertFinding(ctx, projectKey, "kan-1", regressed); err != nil {
		t.Fatalf("upsert F3 with regression-of: %v", err)
	}

	rec, err := st.RunRecord(ctx, projectKey, "kan-1")
	if err != nil {
		t.Fatalf("RunRecord: %v", err)
	}
	byRef := map[string]records.Finding{}
	for _, f := range rec.Findings {
		byRef[f.Ref] = f
	}
	if byRef["F2"].Supersedes != "F1" {
		t.Errorf("stored F2 supersedes = %q, want F1", byRef["F2"].Supersedes)
	}
	if byRef["F3"].RegressionOf != "F1" {
		t.Errorf("stored F3 regressionOf = %q, want F1", byRef["F3"].RegressionOf)
	}
	if byRef["F1"].Supersedes != "" || byRef["F1"].RegressionOf != "" {
		t.Errorf("unlinked F1 carries lineage (%q, %q), want neither", byRef["F1"].Supersedes, byRef["F1"].RegressionOf)
	}

	if _, _, err := st.UpsertFinding(ctx, projectKey, "kan-1", baseFinding("F2", 2)); err != nil {
		t.Fatalf("restate F2 without lineage: %v", err)
	}
	rec, err = st.RunRecord(ctx, projectKey, "kan-1")
	if err != nil {
		t.Fatalf("RunRecord after the clearing write: %v", err)
	}
	for _, f := range rec.Findings {
		if f.Ref == "F2" && (f.Supersedes != "" || f.RegressionOf != "") {
			t.Errorf("F2 after a lineage-less restatement carries (%q, %q), want both cleared", f.Supersedes, f.RegressionOf)
		}
	}
}

// TestUpsertFindingLineageUnknownRef asserts a lineage link naming a ref
// the change does not hold is refused, not silently stored NULL: the
// whole worth of a chain like F40 -> F50 -> F56 is that every hop names a
// finding that exists, and a typo'd ref would quietly start a chain to
// nowhere. The refusal is typed -- the API answers 400 on it, so a
// mistyped ref is a definitive CLI refusal rather than a write that
// journals for a replay that could never succeed.
func TestUpsertFindingLineageUnknownRef(t *testing.T) {
	t.Parallel()
	st, _ := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-record-finding-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")

	linked := baseFinding("F2", 1)
	linked.Supersedes = "F99"
	_, _, err := st.UpsertFinding(ctx, projectKey, "kan-1", linked)
	if !errors.Is(err, store.ErrFindingLinkInvalid) {
		t.Fatalf("upsert F2 with an unknown supersedes ref: err = %v, want ErrFindingLinkInvalid", err)
	}
	if !strings.Contains(err.Error(), "F99") {
		t.Errorf("error = %v, want it to name the missing ref F99", err)
	}

	regressed := baseFinding("F3", 1)
	regressed.RegressionOf = "F99"
	_, _, err = st.UpsertFinding(ctx, projectKey, "kan-1", regressed)
	if !errors.Is(err, store.ErrFindingLinkInvalid) {
		t.Fatalf("upsert F3 with an unknown regression-of ref: err = %v, want ErrFindingLinkInvalid", err)
	}
	if !strings.Contains(err.Error(), "F99") {
		t.Errorf("error = %v, want it to name the missing ref F99", err)
	}
}

// TestUpsertFindingLineageSelfRef asserts a finding cannot link to
// itself: such a row is a typo (the caller meant another ref), never a
// chain of one, and a chain of one would sit in the lineage column
// looking exactly like a real hop.
func TestUpsertFindingLineageSelfRef(t *testing.T) {
	t.Parallel()
	st, _ := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-record-finding-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")

	if _, _, err := st.UpsertFinding(ctx, projectKey, "kan-1", baseFinding("F1", 0)); err != nil {
		t.Fatalf("record F1: %v", err)
	}
	linked := baseFinding("F1", 1)
	linked.Supersedes = "F1"
	_, _, err := st.UpsertFinding(ctx, projectKey, "kan-1", linked)
	if !errors.Is(err, store.ErrFindingLinkInvalid) {
		t.Fatalf("upsert F1 linking to itself: err = %v, want ErrFindingLinkInvalid", err)
	}

	linked = baseFinding("F1", 1)
	linked.RegressionOf = "F1"
	_, _, err = st.UpsertFinding(ctx, projectKey, "kan-1", linked)
	if !errors.Is(err, store.ErrFindingLinkInvalid) {
		t.Fatalf("upsert F1 regressing itself: err = %v, want ErrFindingLinkInvalid", err)
	}
}

// TestUpsertFindingRoundTripsCategory pins the write/read half of the
// deferral-category column: a finding recorded as deferred with a category
// reads it back, and a finding recorded without one reads back empty rather
// than inheriting a sibling's word.
func TestUpsertFindingRoundTripsCategory(t *testing.T) {
	t.Parallel()
	st, pool := newRecordStore(t)
	ctx := context.Background()

	if err := st.RunMigrations(ctx); err != nil {
		t.Fatalf("second RunMigrations call: %v", err)
	}
	var recorded int
	if err := pool.QueryRow(ctx,
		"SELECT count(*) FROM schema_migrations WHERE filename LIKE '0025\\_%'",
	).Scan(&recorded); err != nil {
		t.Fatalf("count schema_migrations rows for this change's migration: %v", err)
	}
	if recorded != 1 {
		t.Errorf("schema_migrations holds %d rows for 0025_*, want exactly 1 after two runs", recorded)
	}
	var exists bool
	if err := pool.QueryRow(ctx,
		"SELECT EXISTS (SELECT 1 FROM information_schema.columns WHERE table_name = 'findings' AND column_name = 'deferral_category')",
	).Scan(&exists); err != nil {
		t.Fatalf("check for the deferral_category column: %v", err)
	}
	if !exists {
		t.Fatalf("findings.deferral_category does not exist after the migration ran")
	}

	projectKey := fmt.Sprintf("proj-finding-category-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")

	categorised := baseFinding("F1", 0)
	categorised.Severity = "Minor"
	categorised.Status = "deferred cosmetic dead-code removal only"
	categorised.Category = "cosmetic"
	if _, _, err := st.UpsertFinding(ctx, projectKey, "kan-1", categorised); err != nil {
		t.Fatalf("UpsertFinding F1: %v", err)
	}

	plain := baseFinding("F2", 0)
	if _, _, err := st.UpsertFinding(ctx, projectKey, "kan-1", plain); err != nil {
		t.Fatalf("UpsertFinding F2: %v", err)
	}

	rec, err := st.RunRecord(ctx, projectKey, "kan-1")
	if err != nil {
		t.Fatalf("RunRecord: %v", err)
	}
	if len(rec.Findings) != 2 {
		t.Fatalf("RunRecord returned %d findings, want 2", len(rec.Findings))
	}
	for _, f := range rec.Findings {
		switch f.Ref {
		case "F1":
			if f.Category != "cosmetic" {
				t.Errorf("F1 category = %q, want cosmetic", f.Category)
			}
		case "F2":
			if f.Category != "" {
				t.Errorf("F2 category = %q, want empty -- a finding recorded without a category inherits nobody's word", f.Category)
			}
		}
	}
}

// TestUpsertFindingRoundTripsTaskID pins migration 0036: a finding's task
// id lands on the row and reads back through RunRecord, a restate carries
// the new value, and a finding recorded without one reads back empty.
func TestUpsertFindingRoundTripsTaskID(t *testing.T) {
	t.Parallel()
	st, _ := newRecordStore(t)
	ctx := context.Background()

	projectKey := fmt.Sprintf("proj-finding-task-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")

	tasked := baseFinding("F1", 0)
	tasked.TaskID = "2"
	got, _, err := st.UpsertFinding(ctx, projectKey, "kan-1", tasked)
	if err != nil {
		t.Fatalf("UpsertFinding F1: %v", err)
	}
	if got.TaskID != "2" {
		t.Errorf("UpsertFinding returned task %q, want 2", got.TaskID)
	}
	if _, _, err := st.UpsertFinding(ctx, projectKey, "kan-1", baseFinding("F2", 0)); err != nil {
		t.Fatalf("UpsertFinding F2: %v", err)
	}

	rec, err := st.RunRecord(ctx, projectKey, "kan-1")
	if err != nil {
		t.Fatalf("RunRecord: %v", err)
	}
	if len(rec.Findings) != 2 {
		t.Fatalf("RunRecord returned %d findings, want 2", len(rec.Findings))
	}
	if rec.Findings[0].TaskID != "2" {
		t.Errorf("F1 task = %q, want 2", rec.Findings[0].TaskID)
	}
	if rec.Findings[1].TaskID != "" {
		t.Errorf("F2 task = %q, want empty -- a finding recorded without a task names none", rec.Findings[1].TaskID)
	}

	tasked.TaskID = "3"
	if _, _, err := st.UpsertFinding(ctx, projectKey, "kan-1", tasked); err != nil {
		t.Fatalf("restate F1: %v", err)
	}
	rec, err = st.RunRecord(ctx, projectKey, "kan-1")
	if err != nil {
		t.Fatalf("RunRecord after restate: %v", err)
	}
	if rec.Findings[0].TaskID != "3" {
		t.Errorf("F1 task after restate = %q, want 3", rec.Findings[0].TaskID)
	}
}

// TestSetFindingStatusStoresCategory pins the fix-round write: the category
// lands beside the deferred status it belongs to, and a later call that
// carries no category clears the old one rather than leaving a category
// against a status it no longer describes.
func TestSetFindingStatusStoresCategory(t *testing.T) {
	t.Parallel()
	st, _ := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-status-category-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")

	minor := baseFinding("F1", 0)
	minor.Severity = "Minor"
	if _, _, err := st.UpsertFinding(ctx, projectKey, "kan-1", minor); err != nil {
		t.Fatalf("UpsertFinding F1: %v", err)
	}

	if err := st.SetFindingStatus(ctx, projectKey, "kan-1", "F1", "deferred doc wording only", "doc-only"); err != nil {
		t.Fatalf("SetFindingStatus with a category: %v", err)
	}
	rec, err := st.RunRecord(ctx, projectKey, "kan-1")
	if err != nil {
		t.Fatalf("RunRecord: %v", err)
	}
	if rec.Findings[0].Status != "deferred doc wording only" || rec.Findings[0].Category != "doc-only" {
		t.Errorf("F1 = (%q, %q), want the deferred status and its doc-only category",
			rec.Findings[0].Status, rec.Findings[0].Category)
	}

	if err := st.SetFindingStatus(ctx, projectKey, "kan-1", "F1", "deferred covered elsewhere", ""); err != nil {
		t.Fatalf("SetFindingStatus without a category: %v", err)
	}
	rec, err = st.RunRecord(ctx, projectKey, "kan-1")
	if err != nil {
		t.Fatalf("RunRecord: %v", err)
	}
	if rec.Findings[0].Category != "" {
		t.Errorf("F1 category = %q after a category-less rewrite, want cleared", rec.Findings[0].Category)
	}
}

// TestSetFindingStatusRefusesCategoryOffDeferral pins the store-side
// cross-column invariant: a category describes why a finding was deferred,
// so a non-deferred status carrying one is refused with a typed error and
// the finding is left untouched -- the same shape ErrDeferredNotMinor gives
// the severity rule.
func TestSetFindingStatusRefusesCategoryOffDeferral(t *testing.T) {
	t.Parallel()
	st, _ := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-status-category-guard-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")

	finding := baseFinding("F1", 0)
	if _, _, err := st.UpsertFinding(ctx, projectKey, "kan-1", finding); err != nil {
		t.Fatalf("UpsertFinding F1: %v", err)
	}

	err := st.SetFindingStatus(ctx, projectKey, "kan-1", "F1", "fixed", "cosmetic")
	if !errors.Is(err, store.ErrCategoryNotDeferred) {
		t.Errorf("SetFindingStatus(fixed, cosmetic) = %v, want ErrCategoryNotDeferred", err)
	}

	rec, err := st.RunRecord(ctx, projectKey, "kan-1")
	if err != nil {
		t.Fatalf("RunRecord: %v", err)
	}
	if rec.Findings[0].Status != "open" || rec.Findings[0].Category != "" {
		t.Errorf("F1 = (%q, %q) after a refused write, want untouched (open, no category)",
			rec.Findings[0].Status, rec.Findings[0].Category)
	}
}

// TestUpsertFindingRefusesCategoryOffDeferral pins the upsert half of the
// store's category invariant: a category beside a non-deferred status is
// refused before the statement runs, and the row is left untouched -- the
// same shape SetFindingStatus's own refusal takes.
func TestUpsertFindingRefusesCategoryOffDeferral(t *testing.T) {
	t.Parallel()
	st, _ := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-upsert-category-guard-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")

	first := baseFinding("F1", 0)
	if _, _, err := st.UpsertFinding(ctx, projectKey, "kan-1", first); err != nil {
		t.Fatalf("UpsertFinding F1: %v", err)
	}

	bad := baseFinding("F1", 0)
	bad.Status = "fixed"
	bad.Category = "cosmetic"
	_, _, err := st.UpsertFinding(ctx, projectKey, "kan-1", bad)
	if !errors.Is(err, store.ErrCategoryNotDeferred) {
		t.Errorf("UpsertFinding(fixed, cosmetic) = %v, want ErrCategoryNotDeferred", err)
	}

	rec, err := st.RunRecord(ctx, projectKey, "kan-1")
	if err != nil {
		t.Fatalf("RunRecord: %v", err)
	}
	if rec.Findings[0].Status != "open" || rec.Findings[0].Category != "" {
		t.Errorf("F1 = (%q, %q) after a refused restatement, want untouched (open, no category)",
			rec.Findings[0].Status, rec.Findings[0].Category)
	}
}

// TestUpsertFindingRestateClearsCategory pins the conflict-update half of
// the column: a fix round restating a categorised deferral as fixed clears
// the category with the status, so a stale word can never outlive the
// deferral it described.
func TestUpsertFindingRestateClearsCategory(t *testing.T) {
	t.Parallel()
	st, _ := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-upsert-category-clear-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")

	deferred := baseFinding("F1", 0)
	deferred.Severity = "Minor"
	deferred.Status = "deferred cosmetic dead-code removal only"
	deferred.Category = "cosmetic"
	if _, _, err := st.UpsertFinding(ctx, projectKey, "kan-1", deferred); err != nil {
		t.Fatalf("UpsertFinding F1 (deferred): %v", err)
	}

	fixed := baseFinding("F1", 1)
	fixed.Status = "fixed"
	if _, _, err := st.UpsertFinding(ctx, projectKey, "kan-1", fixed); err != nil {
		t.Fatalf("UpsertFinding F1 (fixed): %v", err)
	}

	rec, err := st.RunRecord(ctx, projectKey, "kan-1")
	if err != nil {
		t.Fatalf("RunRecord: %v", err)
	}
	if len(rec.Findings) != 1 {
		t.Fatalf("RunRecord returned %d findings, want exactly 1", len(rec.Findings))
	}
	if rec.Findings[0].Status != "fixed" || rec.Findings[0].Category != "" {
		t.Errorf("F1 = (%q, %q) after restating as fixed, want the status updated and the category cleared",
			rec.Findings[0].Status, rec.Findings[0].Category)
	}
}

// seedStampedDispatch opens one dispatch row under (token, key) -- the
// identity KAN-322's automatic stamp targets -- and returns it.
func seedStampedDispatch(t *testing.T, st *store.Store, ctx context.Context, projectKey, token, key string) {
	t.Helper()
	in := baseDispatch("implementer", "opus")
	in.SessionToken = token
	in.Key = key
	if _, err := st.RecordDispatch(ctx, projectKey, "kan-1", in); err != nil {
		t.Fatalf("RecordDispatch: %v", err)
	}
}

// TestStampDispatchAgentFillsEmptyID is KAN-322's positive case: the
// daemon read a launch tool result naming an agent id, and the row its
// begin command opened under (session token, key) had recorded none -- so
// the stamp fills it. DispatchWindowsForAgent then resolves that row by
// its agent id, which is what makes overlapping dispatches attributable
// without anyone typing the id by hand.
func TestStampDispatchAgentFillsEmptyID(t *testing.T) {
	t.Parallel()
	st, pool := newRecordStore(t)
	ctx := context.Background()

	projectKey := fmt.Sprintf("proj-stamp-agent-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")
	const token = "mf-kan322-stamp"
	seedStampedDispatch(t, st, ctx, projectKey, token, "task-1-implementer")

	stamped, err := st.StampDispatchAgent(ctx, token, "task-1-implementer", "a68cee7239419a7e7")
	if err != nil {
		t.Fatalf("StampDispatchAgent: %v", err)
	}
	if !stamped {
		t.Fatalf("StampDispatchAgent reported false, want a row filled")
	}

	var agentID *string
	if err := pool.QueryRow(ctx,
		"SELECT agent_id FROM dispatches d WHERE d.session_token = $1 AND d.dispatch_key = $2",
		token, "task-1-implementer",
	).Scan(&agentID); err != nil {
		t.Fatalf("read agent_id back: %v", err)
	}
	if agentID == nil || *agentID != "a68cee7239419a7e7" {
		t.Errorf("agent_id = %v, want a68cee7239419a7e7", agentID)
	}
}

// TestStampLoopDispatchAgentFillsLatestRowByKey pins KAN-967's store
// half: a fix-loop row is named by its key alone, and only the latest
// row recorded under it is filled -- an older row sharing the key is
// another loop's and keeps its empty id.
func TestStampLoopDispatchAgentFillsLatestRowByKey(t *testing.T) {
	t.Parallel()
	st, pool := newRecordStore(t)
	ctx := context.Background()

	projectKey := fmt.Sprintf("proj-stamp-loop-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")
	const key = "self-review-kan-1-plan"
	seedStampedDispatch(t, st, ctx, projectKey, "self-review-kan-1-old", key)
	seedStampedDispatch(t, st, ctx, projectKey, "self-review-kan-1", key)

	stamped, err := st.StampLoopDispatchAgent(ctx, key, "aloop1")
	if err != nil {
		t.Fatalf("StampLoopDispatchAgent: %v", err)
	}
	if !stamped {
		t.Fatalf("StampLoopDispatchAgent reported false, want the latest row filled")
	}
	for token, want := range map[string]string{"self-review-kan-1": "aloop1", "self-review-kan-1-old": ""} {
		var agentID *string
		if err := pool.QueryRow(ctx,
			"SELECT agent_id FROM dispatches d WHERE d.session_token = $1 AND d.dispatch_key = $2",
			token, key,
		).Scan(&agentID); err != nil {
			t.Fatalf("read agent_id back: %v", err)
		}
		got := ""
		if agentID != nil {
			got = *agentID
		}
		if got != want {
			t.Errorf("%s: agent_id = %q, want %q", token, got, want)
		}
	}

	stamped, err = st.StampLoopDispatchAgent(ctx, key, "aloop2")
	if err != nil || stamped {
		t.Errorf("a second stamp = (%v, %v), want (false, nil): the filled row keeps its id", stamped, err)
	}
}

func TestDispatchStartedAtReadsTheLatestRowsBegin(t *testing.T) {
	t.Parallel()
	st, _ := newRecordStore(t)
	ctx := context.Background()

	projectKey := fmt.Sprintf("proj-started-at-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")
	in := baseDispatch("verifier", "opus")
	in.SessionToken, in.Key = "mf-k1", "visual-verify-fix-11-gymie"
	in.StartedAt = time.Date(2026, 10, 23, 9, 40, 11, 0, time.UTC)
	if _, err := st.RecordDispatch(ctx, projectKey, "kan-1", in); err != nil {
		t.Fatalf("RecordDispatch: %v", err)
	}

	at, found, err := st.DispatchStartedAt(ctx, "mf-k1", "visual-verify-fix-11-gymie")
	if err != nil || !found || !at.Equal(in.StartedAt) {
		t.Errorf("DispatchStartedAt = (%v, %v, %v), want (%v, true, nil)", at, found, err, in.StartedAt)
	}
	if _, found, err := st.DispatchStartedAt(ctx, "mf-k1", "panel-1-primary"); err != nil || found {
		t.Errorf("an unknown key = (found %v, %v), want (false, nil)", found, err)
	}
}

// TestStampSessionDispatchAgentFillsTheSessionsLatestEmptyRow pins the
// keyed stamp: a launch whose description names its row stamps the latest
// empty row under that key in the launching session only -- never another
// session's row, never a row already carrying an agent.
func TestStampSessionDispatchAgentFillsTheSessionsLatestEmptyRow(t *testing.T) {
	t.Parallel()
	st, pool := newRecordStore(t)
	ctx := context.Background()

	projectKey := fmt.Sprintf("proj-stamp-session-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")
	const key = "panel-9-primary+principles"
	seed := func(token, sessionID, agentID string, at time.Time) {
		in := baseDispatch("reviewer", "opus")
		in.SessionToken, in.Key, in.SessionID, in.AgentID, in.StartedAt = token, key, sessionID, agentID, at
		if _, err := st.RecordDispatch(ctx, projectKey, "kan-1", in); err != nil {
			t.Fatalf("RecordDispatch: %v", err)
		}
	}
	base := time.Date(2026, 8, 22, 9, 0, 0, 0, time.UTC)
	seed("mf-old", "s1", "aold", base)
	seed("mf-s1", "s1", "", base.Add(time.Minute))
	seed("mf-s2", "s2", "", base.Add(2*time.Minute))

	stamped, err := st.StampSessionDispatchAgent(ctx, "s1", key, "a1")
	if err != nil || !stamped {
		t.Fatalf("StampSessionDispatchAgent = (%v, %v), want (true, nil)", stamped, err)
	}
	for token, want := range map[string]string{"mf-old": "aold", "mf-s1": "a1", "mf-s2": ""} {
		var agentID *string
		if err := pool.QueryRow(ctx,
			"SELECT agent_id FROM dispatches WHERE session_token = $1 AND dispatch_key = $2", token, key,
		).Scan(&agentID); err != nil {
			t.Fatalf("read agent_id back: %v", err)
		}
		got := ""
		if agentID != nil {
			got = *agentID
		}
		if got != want {
			t.Errorf("%s: agent_id = %q, want %q", token, got, want)
		}
	}
	if stamped, err := st.StampSessionDispatchAgent(ctx, "s1", key, "a2"); err != nil || stamped {
		t.Errorf("a second stamp = (%v, %v), want (false, nil)", stamped, err)
	}
	if stamped, err := st.StampSessionDispatchAgent(ctx, "s3", key, "a3"); err != nil || stamped {
		t.Errorf("an unknown session's stamp = (%v, %v), want (false, nil)", stamped, err)
	}
}

// TestStampSessionDispatchAgentStampsATaskPrefix pins kan-1023's row 7560:
// a launch described "Task 13/13 (...)" carries the key prefix "task-13-",
// which stamps the session's newest open agentless row under that prefix --
// never a closed row, and never a "task-130-" row.
func TestStampSessionDispatchAgentStampsATaskPrefix(t *testing.T) {
	t.Parallel()
	st, pool := newRecordStore(t)
	ctx := context.Background()

	projectKey := fmt.Sprintf("proj-stamp-prefix-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")
	base := time.Date(2026, 8, 22, 9, 0, 0, 0, time.UTC)
	seed := func(token, key string, at time.Time, ended bool) {
		in := baseDispatch("implementer", "opus")
		in.SessionToken, in.Key, in.SessionID, in.StartedAt = token, key, "s1", at
		if ended {
			end := at.Add(time.Minute)
			in.EndedAt = &end
		}
		if _, err := st.RecordDispatch(ctx, projectKey, "kan-1", in); err != nil {
			t.Fatalf("RecordDispatch: %v", err)
		}
	}
	seed("mf-impl", "task-13-implementer", base, true)
	seed("mf-130", "task-130-implementer", base.Add(time.Minute), false)
	seed("mf-rev", "task-13-reviewer", base.Add(2*time.Minute), false)

	stamped, err := st.StampSessionDispatchAgent(ctx, "s1", "task-13-", "a1")
	if err != nil || !stamped {
		t.Fatalf("StampSessionDispatchAgent = (%v, %v), want (true, nil)", stamped, err)
	}
	if stamped, err := st.StampSessionDispatchAgent(ctx, "s1", "task-13-", "a2"); err != nil || stamped {
		t.Errorf("a second stamp = (%v, %v), want (false, nil)", stamped, err)
	}
	for token, want := range map[string]string{"mf-impl": "", "mf-130": "", "mf-rev": "a1"} {
		var agentID *string
		if err := pool.QueryRow(ctx,
			"SELECT agent_id FROM dispatches WHERE session_token = $1", token,
		).Scan(&agentID); err != nil {
			t.Fatalf("read agent_id back: %v", err)
		}
		got := ""
		if agentID != nil {
			got = *agentID
		}
		if got != want {
			t.Errorf("%s: agent_id = %q, want %q", token, got, want)
		}
	}
}

// TestStampDispatchAgentNeverOverwrites pins the recorded-intent rule: a
// begin that carried an explicit -agent-id (or an end that supplied one)
// stated what the harness reported, by hand, and the automatic stamp must
// never replace it -- a launch seen later in the transcript is evidence
// about an empty column, never a correction to a filled one.
func TestStampDispatchAgentNeverOverwrites(t *testing.T) {
	t.Parallel()
	st, pool := newRecordStore(t)
	ctx := context.Background()

	projectKey := fmt.Sprintf("proj-stamp-keep-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")
	const token = "mf-kan322-keep"
	seedStampedDispatch(t, st, ctx, projectKey, token, "task-2-reviewer")
	if _, err := st.EndDispatch(ctx, projectKey, "kan-1", records.DispatchEnd{
		SessionToken: token,
		Key:          "task-2-reviewer",
		AgentID:      "ahandtyped",
		EndedAt:      time.Date(2026, 8, 22, 10, 0, 0, 0, time.UTC),
	}); err != nil {
		t.Fatalf("EndDispatch: %v", err)
	}

	stamped, err := st.StampDispatchAgent(ctx, token, "task-2-reviewer", "a68cee7239419a7e7")
	if err != nil {
		t.Fatalf("StampDispatchAgent: %v", err)
	}
	if stamped {
		t.Errorf("StampDispatchAgent reported true over a filled row")
	}

	var agentID *string
	if err := pool.QueryRow(ctx,
		"SELECT agent_id FROM dispatches d WHERE d.session_token = $1 AND d.dispatch_key = $2",
		token, "task-2-reviewer",
	).Scan(&agentID); err != nil {
		t.Fatalf("read agent_id back: %v", err)
	}
	if agentID == nil || *agentID != "ahandtyped" {
		t.Errorf("agent_id = %v, want the hand-typed value kept", agentID)
	}
}

// TestStampDispatchAgentNoRowReportsFalse is the silence case: the pairing
// found a launch whose begin names no row this store holds (a journalled
// begin not yet replayed, a mention-shaped command, a row another
// project's store holds) -- nothing stamps, nothing errors, and the
// caller logs nothing. False is "no row changed", not a failure.
func TestStampDispatchAgentNoRowReportsFalse(t *testing.T) {
	t.Parallel()
	st, _ := newRecordStore(t)
	ctx := context.Background()

	stamped, err := st.StampDispatchAgent(ctx, "mf-kan322-absent", "task-3-panel-fix", "a68cee7239419a7e7")
	if err != nil {
		t.Fatalf("StampDispatchAgent: %v", err)
	}
	if stamped {
		t.Errorf("StampDispatchAgent reported true for a row that does not exist")
	}
}

// TestUpsertFindingRecordsPattern pins the write path's one new row: a
// finding raised with a pattern labels one finding_patterns occurrence,
// under the normalized name, and the finding the caller gets back carries
// that same normalized form.
func TestUpsertFindingRecordsPattern(t *testing.T) {
	t.Parallel()
	st, pool := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-pattern-record-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")

	in := baseFinding("F1", 0)
	in.Pattern = "Restyled Row Loses its Handler!"
	got, _, err := st.UpsertFinding(ctx, projectKey, "kan-1", in)
	if err != nil {
		t.Fatalf("UpsertFinding with a pattern: %v", err)
	}
	if got.Pattern != "restyled-row-loses-its-handler" {
		t.Errorf("UpsertFinding returned pattern %q, want the normalized %q", got.Pattern, "restyled-row-loses-its-handler")
	}

	var landed int
	if err := pool.QueryRow(ctx,
		"SELECT count(*) FROM finding_patterns fp JOIN changes c ON c.id = fp.change_id WHERE c.project_key = $1 AND fp.finding_ref = $2",
		projectKey, "F1",
	).Scan(&landed); err != nil {
		t.Fatalf("count occurrence rows: %v", err)
	}
	if landed != 1 {
		t.Fatalf("finding_patterns rows for F1 = %d, want exactly 1", landed)
	}

	var stored string
	if err := pool.QueryRow(ctx,
		"SELECT pattern FROM finding_patterns fp JOIN changes c ON c.id = fp.change_id WHERE c.project_key = $1 AND fp.finding_ref = $2",
		projectKey, "F1",
	).Scan(&stored); err != nil {
		t.Fatalf("read stored pattern: %v", err)
	}
	if stored != "restyled-row-loses-its-handler" {
		t.Errorf("stored pattern = %q, want the normalized form, since every recurrence query filters on it", stored)
	}

	// A finding raised with no pattern labels nothing -- the ordinary
	// case, and the empty Pattern the wire type reads back as absence.
	plain := baseFinding("F2", 0)
	if _, _, err := st.UpsertFinding(ctx, projectKey, "kan-1", plain); err != nil {
		t.Fatalf("UpsertFinding without a pattern: %v", err)
	}
	if err := pool.QueryRow(ctx,
		"SELECT count(*) FROM finding_patterns fp JOIN changes c ON c.id = fp.change_id WHERE c.project_key = $1 AND fp.finding_ref = $2",
		projectKey, "F2",
	).Scan(&landed); err != nil {
		t.Fatalf("count occurrence rows for the unlabeled finding: %v", err)
	}
	if landed != 0 {
		t.Errorf("finding_patterns rows for the unlabeled F2 = %d, want 0", landed)
	}
}

// TestUpsertFindingPatternIdempotentOnReplay pins what a journalled replay
// must produce: the same finding restated with the same pattern lands one
// occurrence row, never a second -- (change_id, finding_ref) is the
// convergence point, exactly as findings_ref_key is for the finding row.
func TestUpsertFindingPatternIdempotentOnReplay(t *testing.T) {
	t.Parallel()
	st, pool := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-pattern-replay-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")

	first := baseFinding("F1", 0)
	first.Pattern = "restyled-row-loses-its-handler"
	if _, _, err := st.UpsertFinding(ctx, projectKey, "kan-1", first); err != nil {
		t.Fatalf("first UpsertFinding: %v", err)
	}
	second := first
	second.Round = 1
	second.Status = "fixed"
	if _, _, err := st.UpsertFinding(ctx, projectKey, "kan-1", second); err != nil {
		t.Fatalf("replayed UpsertFinding: %v", err)
	}

	var landed int
	if err := pool.QueryRow(ctx,
		"SELECT count(*) FROM finding_patterns fp JOIN changes c ON c.id = fp.change_id WHERE c.project_key = $1 AND fp.finding_ref = $2",
		projectKey, "F1",
	).Scan(&landed); err != nil {
		t.Fatalf("count occurrence rows after the replay: %v", err)
	}
	if landed != 1 {
		t.Fatalf("finding_patterns rows after a replayed write = %d, want exactly 1", landed)
	}
}

// TestUpsertFindingNormalizesPattern pins the registry's canonical form:
// two spellings of one pattern label it identically, a name of separators
// alone is refused rather than landing an unmatchable row, and an
// alphanumeric name passes through unchanged.
func TestUpsertFindingNormalizesPattern(t *testing.T) {
	t.Parallel()
	st, pool := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-pattern-normalize-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")

	messy := baseFinding("F1", 0)
	messy.Pattern = "  Restyled   Row -- loses ITS handler!? "
	got, _, err := st.UpsertFinding(ctx, projectKey, "kan-1", messy)
	if err != nil {
		t.Fatalf("UpsertFinding with a messy pattern: %v", err)
	}
	if got.Pattern != "restyled-row-loses-its-handler" {
		t.Errorf("messy pattern normalized to %q, want %q", got.Pattern, "restyled-row-loses-its-handler")
	}

	plain := baseFinding("F2", 0)
	plain.Pattern = "already-kebab-42"
	got, _, err = st.UpsertFinding(ctx, projectKey, "kan-1", plain)
	if err != nil {
		t.Fatalf("UpsertFinding with a kebab pattern: %v", err)
	}
	if got.Pattern != "already-kebab-42" {
		t.Errorf("kebab pattern changed to %q, want it passed through", got.Pattern)
	}

	nothing := baseFinding("F3", 0)
	nothing.Pattern = " --- !!! ---"
	_, _, err = st.UpsertFinding(ctx, projectKey, "kan-1", nothing)
	if !errors.Is(err, store.ErrFindingPatternInvalid) {
		t.Fatalf("UpsertFinding with a separators-only pattern: err = %v, want store.ErrFindingPatternInvalid", err)
	}
	var landed int
	if err := pool.QueryRow(ctx,
		"SELECT count(*) FROM finding_patterns fp JOIN changes c ON c.id = fp.change_id WHERE c.project_key = $1 AND fp.finding_ref = $2",
		projectKey, "F3",
	).Scan(&landed); err != nil {
		t.Fatalf("count occurrence rows after the refused pattern: %v", err)
	}
	if landed != 0 {
		t.Errorf("finding_patterns rows for the refused pattern = %d, want 0", landed)
	}
}

// TestUpsertFindingRelabelsPattern pins the update path's semantics: a fix
// round restating a finding under a different pattern relabels the one
// occurrence row, last-write-wins -- a finding is one row per ref, and its
// occurrence is one row beside it, never a growing set of labels.
func TestUpsertFindingRelabelsPattern(t *testing.T) {
	t.Parallel()
	st, pool := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-pattern-relabel-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")

	first := baseFinding("F1", 0)
	first.Pattern = "restyled-row-loses-its-handler"
	if _, _, err := st.UpsertFinding(ctx, projectKey, "kan-1", first); err != nil {
		t.Fatalf("first UpsertFinding: %v", err)
	}
	second := first
	second.Pattern = "shared-decode-swallow"
	if _, _, err := st.UpsertFinding(ctx, projectKey, "kan-1", second); err != nil {
		t.Fatalf("relabeling UpsertFinding: %v", err)
	}

	var (
		landed int
		stored string
	)
	if err := pool.QueryRow(ctx,
		"SELECT count(*), min(pattern) FROM finding_patterns fp JOIN changes c ON c.id = fp.change_id WHERE c.project_key = $1 AND fp.finding_ref = $2",
		projectKey, "F1",
	).Scan(&landed, &stored); err != nil {
		t.Fatalf("read the relabeled occurrence: %v", err)
	}
	if landed != 1 {
		t.Fatalf("finding_patterns rows after a relabel = %d, want exactly 1", landed)
	}
	if stored != "shared-decode-swallow" {
		t.Errorf("relabeled pattern = %q, want the second write's %q", stored, "shared-decode-swallow")
	}
}

// TestRunRecordCarriesPattern pins the read join: a change's run record
// reports each finding's pattern where it has one, and absence where it
// has none -- the labeled finding a panel reads back is the same fact the
// registry counts.
func TestRunRecordCarriesPattern(t *testing.T) {
	t.Parallel()
	st, _ := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-pattern-read-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")

	labeled := baseFinding("F1", 0)
	labeled.Pattern = "restyled-row-loses-its-handler"
	if _, _, err := st.UpsertFinding(ctx, projectKey, "kan-1", labeled); err != nil {
		t.Fatalf("UpsertFinding labeled: %v", err)
	}
	plain := baseFinding("F2", 0)
	if _, _, err := st.UpsertFinding(ctx, projectKey, "kan-1", plain); err != nil {
		t.Fatalf("UpsertFinding unlabeled: %v", err)
	}

	rec, err := st.RunRecord(ctx, projectKey, "kan-1")
	if err != nil {
		t.Fatalf("RunRecord: %v", err)
	}
	if len(rec.Findings) != 2 {
		t.Fatalf("RunRecord returned %d findings, want 2", len(rec.Findings))
	}
	if rec.Findings[0].Ref != "F1" || rec.Findings[0].Pattern != "restyled-row-loses-its-handler" {
		t.Errorf("F1 read back as ref %q pattern %q, want the labeled pattern", rec.Findings[0].Ref, rec.Findings[0].Pattern)
	}
	if rec.Findings[1].Ref != "F2" || rec.Findings[1].Pattern != "" {
		t.Errorf("F2 read back as ref %q pattern %q, want an empty pattern", rec.Findings[1].Ref, rec.Findings[1].Pattern)
	}
}

// TestListFindingPatternsSummarizesRecurrence pins the registry summary:
// occurrences counted across every change of the project, distinct change
// names counted once, first and last seen bracketing them, and the rows
// ordered most-recurring first -- the answer to "is this a fourth
// instance" a panel queries instead of recalling.
func TestListFindingPatternsSummarizesRecurrence(t *testing.T) {
	t.Parallel()
	st := newTestStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-pattern-registry-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")
	seedChange(t, st, projectKey, "kan-2")
	other := fmt.Sprintf("proj-pattern-registry-other-%d", time.Now().UnixNano())
	seedChange(t, st, other, "kan-9")

	label := func(project, change, ref, pattern string) {
		t.Helper()
		f := baseFinding(ref, 0)
		f.Pattern = pattern
		if _, _, err := st.UpsertFinding(ctx, project, change, records.Finding(f)); err != nil {
			t.Fatalf("UpsertFinding %s/%s %s with pattern %s: %v", project, change, ref, pattern, err)
		}
	}
	// restyled-row-loses-its-handler: three occurrences across two
	// changes; shared-decode-swallow: one; the other project: one the
	// summary must never count.
	label(projectKey, "kan-1", "F1", "Restyled Row Loses its Handler!")
	label(projectKey, "kan-1", "F2", "restyled-row-loses-its-handler")
	label(projectKey, "kan-2", "F1", "restyled row loses its handler")
	label(projectKey, "kan-2", "F2", "shared-decode-swallow")
	label(other, "kan-9", "F1", "restyled-row-loses-its-handler")

	got, err := st.ListFindingPatterns(ctx, projectKey)
	if err != nil {
		t.Fatalf("ListFindingPatterns: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("ListFindingPatterns returned %d rows, want 2", len(got))
	}
	if got[0].Pattern != "restyled-row-loses-its-handler" {
		t.Errorf("first row = %q, want the most-recurring pattern", got[0].Pattern)
	}
	if got[0].Occurrences != 3 {
		t.Errorf("occurrences = %d, want 3 -- three spellings are one pattern", got[0].Occurrences)
	}
	if got[0].Changes != 2 {
		t.Errorf("changes = %d, want 2 -- kan-1 and kan-2, counted once each", got[0].Changes)
	}
	if got[0].FirstSeen.After(got[0].LastSeen) {
		t.Errorf("first seen %v after last seen %v", got[0].FirstSeen, got[0].LastSeen)
	}
	if got[1].Pattern != "shared-decode-swallow" || got[1].Occurrences != 1 || got[1].Changes != 1 {
		t.Errorf("second row = %+v, want shared-decode-swallow once in one change", got[1])
	}

	empty, err := st.ListFindingPatterns(ctx, fmt.Sprintf("proj-pattern-none-%d", time.Now().UnixNano()))
	if err != nil {
		t.Fatalf("ListFindingPatterns on a project with no patterns: %v", err)
	}
	if len(empty) != 0 {
		t.Errorf("ListFindingPatterns on an unlabeled project = %d rows, want 0", len(empty))
	}
}

// TestListFindingPatternOccurrencesListsPastFindings pins the detail read:
// every past finding behind one pattern, joined with its change and
// finding identity, oldest labeling first -- the recurrence evidence
// itself, not a count of it.
func TestListFindingPatternOccurrencesListsPastFindings(t *testing.T) {
	t.Parallel()
	st := newTestStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-pattern-occur-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")
	seedChange(t, st, projectKey, "kan-2")

	raised := baseFinding("F1", 0)
	raised.Pattern = "restyled-row-loses-its-handler"
	if _, _, err := st.UpsertFinding(ctx, projectKey, "kan-1", raised); err != nil {
		t.Fatalf("first occurrence: %v", err)
	}
	again := raised
	again.Status = "fixed"
	if _, _, err := st.UpsertFinding(ctx, projectKey, "kan-2", again); err != nil {
		t.Fatalf("second occurrence: %v", err)
	}

	got, err := st.ListFindingPatternOccurrences(ctx, projectKey, "Restyled Row Loses its Handler")
	if err != nil {
		t.Fatalf("ListFindingPatternOccurrences: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("ListFindingPatternOccurrences returned %d rows, want 2", len(got))
	}
	if got[0].Change != "kan-1" || got[0].Ref != "F1" {
		t.Errorf("first occurrence = %s/%s, want kan-1/F1 -- ordered oldest labeling first", got[0].Change, got[0].Ref)
	}
	if got[0].Severity != raised.Severity || got[0].Note != raised.Note {
		t.Errorf("first occurrence carries severity %q note %q, want the finding's own", got[0].Severity, got[0].Note)
	}
	if got[1].Change != "kan-2" || got[1].Status != "fixed" {
		t.Errorf("second occurrence = %s/%s status %q, want kan-2/F1 at its current status", got[1].Change, got[1].Ref, got[1].Status)
	}

	// A name nothing carries is an empty list, not an error -- the read
	// contract every findings query shares.
	none, err := st.ListFindingPatternOccurrences(ctx, projectKey, "pattern-nobody-labeled")
	if err != nil {
		t.Fatalf("ListFindingPatternOccurrences on an unknown pattern: %v", err)
	}
	if len(none) != 0 {
		t.Errorf("unknown pattern returned %d rows, want 0", len(none))
	}
}

// TestListFindingPatternOccurrencesRefusesSeparatorsOnly pins the read
// path's refusal (KAN-416 panel F6): a name that normalizes to nothing is
// ErrFindingPatternInvalid, symmetric with the write path -- never a
// silent empty list a caller would read as "no recurrence".
func TestListFindingPatternOccurrencesRefusesSeparatorsOnly(t *testing.T) {
	t.Parallel()
	st := newTestStore(t)
	_, err := st.ListFindingPatternOccurrences(context.Background(), "proj-pattern-refuse", "!!! --- !!!")
	if !errors.Is(err, store.ErrFindingPatternInvalid) {
		t.Fatalf("err = %v, want store.ErrFindingPatternInvalid", err)
	}
	// The message quotes the caller's own spelling, not the normalized
	// (empty) name -- an identifier-dropping refusal tells the caller
	// nothing about what it refused (round-1 F11).
	if !strings.Contains(err.Error(), `"!!! --- !!!"`) {
		t.Errorf("err = %v, want it to quote the caller input verbatim", err)
	}
}

func TestEndDispatchRefusesTokensOnAHarvestedSession(t *testing.T) {
	t.Parallel()
	st, _ := newRecordStore(t)
	ctx := context.Background()

	projectKey := fmt.Sprintf("proj-end-tokens-harvested-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")
	const token, key = "mf-k1026r1", "full-suite-fix-1"
	begin := baseBeginInput(projectKey, "kan-1", "/flow", "implementation")
	begin.SessionToken = ptr(token)
	if _, err := st.BeginStage(ctx, begin); err != nil {
		t.Fatalf("BeginStage: %v", err)
	}
	dispatch := baseDispatch("implementer", "opus")
	dispatch.SessionToken, dispatch.Key, dispatch.AgentID = token, key, "inline"
	if _, err := st.RecordDispatch(ctx, projectKey, "kan-1", dispatch); err != nil {
		t.Fatalf("RecordDispatch: %v", err)
	}

	_, err := st.EndDispatch(ctx, projectKey, "kan-1", records.DispatchEnd{
		SessionToken: token,
		Key:          key,
		Outcome:      "completed",
		EndedAt:      dispatch.StartedAt,
		Tokens:       &records.TokenReport{Input: 1, Output: 1},
	})
	if !errors.Is(err, store.ErrTokensOnHarvestedSession) {
		t.Fatalf("EndDispatch with -tokens on a claude-code session = %v, want ErrTokensOnHarvestedSession", err)
	}
	if !strings.Contains(err.Error(), "flow record dispatch backfill -agent-id inline -commit") {
		t.Errorf("refusal names no sanctioned route: %v", err)
	}
}

// TestEndDispatchWritesReportedTokensIntoBag pins the KAN-525 write end to
// end against a real database: an end carrying a caller's TokenReport
// stores it under the bag's "tokens.main" and stamps the row "reported" --
// the two facts the ledger's caller-reported qualifier and CostStatusOf's
// counted-as-measured rule both read.
func TestEndDispatchWritesReportedTokensIntoBag(t *testing.T) {
	t.Parallel()
	st, _ := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-end-dispatch-tokens-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")

	const (
		token = "ff-kan525-end-tokens"
		key   = "inline-implementer"
	)
	begin := baseBeginInput(projectKey, "kan-1", "/flow-fast", "inline implementation")
	begin.SessionToken = ptr(token)
	// A harness whose transcript the harvester never reads: -tokens is its
	// only measurement (ErrTokensOnHarvestedSession).
	begin.Harness = "no-transcript-harness"
	if _, err := st.BeginStage(ctx, begin); err != nil {
		t.Fatalf("BeginStage: %v", err)
	}

	dispatch := baseDispatch("implementer", "sonnet")
	dispatch.SessionToken = token
	dispatch.Key = key
	if _, err := st.RecordDispatch(ctx, projectKey, "kan-1", dispatch); err != nil {
		t.Fatalf("RecordDispatch: %v", err)
	}

	if _, err := st.EndDispatch(ctx, projectKey, "kan-1", records.DispatchEnd{
		SessionToken: token,
		Key:          key,
		Outcome:      "completed",
		EndedAt:      dispatch.StartedAt.Add(time.Minute),
		Tokens:       &records.TokenReport{Input: 1234, Output: 567, CacheRead: 89, CacheCreation: 12},
	}); err != nil {
		t.Fatalf("EndDispatch: %v", err)
	}

	rec, err := st.RunRecord(ctx, projectKey, "kan-1")
	if err != nil {
		t.Fatalf("RunRecord: %v", err)
	}
	if len(rec.Dispatches) != 1 {
		t.Fatalf("RunRecord returned %d dispatches, want 1", len(rec.Dispatches))
	}
	var bag map[string]json.RawMessage
	if err := json.Unmarshal(rec.Dispatches[0].Metrics, &bag); err != nil {
		t.Fatalf("decode metrics bag: %v\nbag: %s", err, rec.Dispatches[0].Metrics)
	}
	main, ok := bag["tokens"]
	if !ok {
		t.Fatalf("bag carries no tokens key after a reported end: %s", rec.Dispatches[0].Metrics)
	}
	// Decoded, never byte-for-byte: the jsonb round trip reorders keys.
	var tokens struct {
		Main map[string]float64 `json:"main"`
	}
	if err := json.Unmarshal(main, &tokens); err != nil {
		t.Fatalf("decode tokens: %v\nbag: %s", err, main)
	}
	wantMain := map[string]float64{"input": 1234, "output": 567, "cache_read": 89, "cache_creation": 12}
	if !reflect.DeepEqual(tokens.Main, wantMain) {
		t.Errorf("tokens.main = %v, want %v", tokens.Main, wantMain)
	}
	var reported bool
	if err := json.Unmarshal(bag["reported"], &reported); err != nil {
		t.Fatalf("decode reported: %v\nbag: %s", err, rec.Dispatches[0].Metrics)
	}
	if !reported {
		t.Errorf("reported = %v, want true -- the stamp is what tells the ledger whose statement the figures are", reported)
	}
}

// TestEndDispatchTokenReplayIsIdempotent pins WHY the report is written as
// a replace and never a deep-add: a journalled end whose response was lost
// is replayed carrying the identical report, and an add would sum it onto
// itself, doubling the one figure the whole change exists to record. The
// test also merges a harvest-shaped sidechain batch before the ends and
// pins it unchanged through them -- the replace is scoped to tokens.main,
// because the harvester's own figures must never be a casualty of the
// caller's.
func TestEndDispatchTokenReplayIsIdempotent(t *testing.T) {
	t.Parallel()
	st, _ := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-end-dispatch-tokens-replay-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")

	const (
		token = "ff-kan525-end-tokens-replay"
		key   = "inline-verifier"
	)
	begin := baseBeginInput(projectKey, "kan-1", "/flow-fast", "inline implementation")
	begin.SessionToken = ptr(token)
	// A harness whose transcript the harvester never reads: -tokens is its
	// only measurement (ErrTokensOnHarvestedSession).
	begin.Harness = "no-transcript-harness"
	if _, err := st.BeginStage(ctx, begin); err != nil {
		t.Fatalf("BeginStage: %v", err)
	}

	dispatch := baseDispatch("verifier", "sonnet")
	dispatch.SessionToken = token
	dispatch.Key = key
	row, err := st.RecordDispatch(ctx, projectKey, "kan-1", dispatch)
	if err != nil {
		t.Fatalf("RecordDispatch: %v", err)
	}

	// A harvest batch the way internal/harvest's second attribution pass
	// sends one: a sidechain delta that jsonb_deep_add sums into the bag.
	sidechain := `{"tokens":{"sidechain":{"input":10,"output":5,"cache_creation":0,"cache_read":0,"thinking":0}}}`
	if err := st.MergeDispatchMetrics(ctx, row.ID, json.RawMessage(sidechain)); err != nil {
		t.Fatalf("MergeDispatchMetrics: %v", err)
	}

	report := &records.TokenReport{Input: 500, Output: 200, CacheRead: 30, CacheCreation: 0}
	end := records.DispatchEnd{
		SessionToken: token,
		Key:          key,
		Outcome:      "completed",
		EndedAt:      dispatch.StartedAt.Add(time.Minute),
		Tokens:       report,
	}
	if _, err := st.EndDispatch(ctx, projectKey, "kan-1", end); err != nil {
		t.Fatalf("EndDispatch: %v", err)
	}
	// The replay: the same end, the same report, the same key.
	if _, err := st.EndDispatch(ctx, projectKey, "kan-1", end); err != nil {
		t.Fatalf("replayed EndDispatch: %v", err)
	}

	rec, err := st.RunRecord(ctx, projectKey, "kan-1")
	if err != nil {
		t.Fatalf("RunRecord: %v", err)
	}
	// Both buckets compared decoded, never byte-for-byte: the jsonb round
	// trip reorders keys, and the fact pinned here is the value, not
	// Postgres's formatting of it.
	var bag struct {
		Tokens struct {
			Main      map[string]float64 `json:"main"`
			Sidechain map[string]float64 `json:"sidechain"`
		} `json:"tokens"`
		Reported bool `json:"reported"`
	}
	if err := json.Unmarshal(rec.Dispatches[0].Metrics, &bag); err != nil {
		t.Fatalf("decode metrics bag: %v\nbag: %s", err, rec.Dispatches[0].Metrics)
	}
	wantMain := map[string]float64{"input": 500, "output": 200, "cache_read": 30, "cache_creation": 0}
	if !reflect.DeepEqual(bag.Tokens.Main, wantMain) {
		t.Errorf("tokens.main = %v, want %v -- a replayed end must replace, never add, or the replay doubles the report", bag.Tokens.Main, wantMain)
	}
	wantSidechain := map[string]float64{"input": 10, "output": 5, "cache_creation": 0, "cache_read": 0, "thinking": 0}
	if !reflect.DeepEqual(bag.Tokens.Sidechain, wantSidechain) {
		t.Errorf("tokens.sidechain = %v, want %v -- the caller's report must never overwrite what the harvester measured", bag.Tokens.Sidechain, wantSidechain)
	}
	if !bag.Reported {
		t.Errorf("reported = false, want true after the replay too")
	}
}

// TestEndDispatchWithoutTokensLeavesBagUntouched pins the guard on the
// jsonb_set chain: an end that carries no report writes the metrics column
// not at all, so the ordinary subagent dispatch's bag -- whatever the
// harvester has made of it by close time -- survives the end verbatim.
func TestEndDispatchWithoutTokensLeavesBagUntouched(t *testing.T) {
	t.Parallel()
	st, _ := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-end-dispatch-no-tokens-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")

	const (
		token = "ff-kan525-end-no-tokens"
		key   = "panel-primary"
	)
	begin := baseBeginInput(projectKey, "kan-1", "/flow", "SDD + TDD per task")
	begin.SessionToken = ptr(token)
	if _, err := st.BeginStage(ctx, begin); err != nil {
		t.Fatalf("BeginStage: %v", err)
	}

	dispatch := baseDispatch("reviewer", "opus")
	dispatch.SessionToken = token
	dispatch.Key = key
	row, err := st.RecordDispatch(ctx, projectKey, "kan-1", dispatch)
	if err != nil {
		t.Fatalf("RecordDispatch: %v", err)
	}
	harvested := `{"tokens":{"sidechain":{"input":7,"output":3,"cache_creation":0,"cache_read":0,"thinking":0}}}`
	if err := st.MergeDispatchMetrics(ctx, row.ID, json.RawMessage(harvested)); err != nil {
		t.Fatalf("MergeDispatchMetrics: %v", err)
	}

	if _, err := st.EndDispatch(ctx, projectKey, "kan-1", records.DispatchEnd{
		SessionToken: token,
		Key:          key,
		Outcome:      "completed",
		EndedAt:      dispatch.StartedAt.Add(time.Minute),
	}); err != nil {
		t.Fatalf("EndDispatch: %v", err)
	}

	rec, err := st.RunRecord(ctx, projectKey, "kan-1")
	if err != nil {
		t.Fatalf("RunRecord: %v", err)
	}
	// Compared decoded, never byte-for-byte: the jsonb round trip reorders
	// keys, and the fact this test pins is that the bag holds the same
	// value, not that Postgres formats it the way the test does.
	var got, want any
	if err := json.Unmarshal(rec.Dispatches[0].Metrics, &got); err != nil {
		t.Fatalf("decode stored bag: %v\nbag: %s", err, rec.Dispatches[0].Metrics)
	}
	if err := json.Unmarshal([]byte(harvested), &want); err != nil {
		t.Fatalf("decode expected bag: %v", err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("metrics = %s, want %s -- an end without a report must leave the bag verbatim", rec.Dispatches[0].Metrics, harvested)
	}
}

// TestSlotsAreCanonicalised pins canonical_slot (0028_canonical_slots.sql):
// every historical spelling of a role collapses to the roster's own
// lower-kebab name, on the way in for dispatches and findings alike, so
// the reviewers view shows one row per role instead of one per casing.
func TestSlotsAreCanonicalised(t *testing.T) {
	t.Parallel()
	st, pool := newRecordStore(t)
	ctx := context.Background()

	cases := map[string]string{
		"primary":                            "primary",
		"Primary":                            "primary",
		"Primary primary":                    "primary",
		"agents-Primary":                     "primary",
		"gymie-CodeReviewLow":                "code-review-low",
		"Code review (low)":                  "code-review-low",
		"Code-review-low":                    "code-review-low",
		"codereview":                         "code-review-low",
		"primary a580c6aba41590858":          "primary",
		"mutation ae79592cfd705c374":         "mutation",
		"Visual verification":                "visual-verify",
		"VisualVerify":                       "visual-verify",
		"PanelFix":                           "panel-fix",
		"Go audit — correctness":             "go-audit-correctness",
		"per-task review (tasks 9-10)":       "per-task-review-tasks-9-10",
		"primary+principles+Code-review-low": "primary+principles+code-review-low",
		"exp-failure-modes":                  "exp-failure-modes",
	}
	for in, want := range cases {
		var got string
		if err := pool.QueryRow(ctx, "SELECT canonical_slot($1)", in).Scan(&got); err != nil {
			t.Fatalf("canonical_slot(%q): %v", in, err)
		}
		if got != want {
			t.Errorf("canonical_slot(%q) = %q, want %q", in, got, want)
		}
	}

	projectKey := fmt.Sprintf("proj-slots-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")
	d := baseDispatch("reviewer", "sonnet")
	d.Slot = "Code review (low)"
	disp, err := st.RecordDispatch(ctx, projectKey, "kan-1", d)
	if err != nil {
		t.Fatalf("RecordDispatch: %v", err)
	}
	if disp.Slot != "code-review-low" {
		t.Errorf("dispatch slot = %q, want code-review-low", disp.Slot)
	}
	f := baseFinding("F1", 1)
	f.Slot = "Bugbot"
	got, _, err := st.UpsertFinding(ctx, projectKey, "kan-1", f)
	if err != nil {
		t.Fatalf("UpsertFinding: %v", err)
	}
	if got.Slot != "bugbot" {
		t.Errorf("finding slot = %q, want bugbot", got.Slot)
	}
}

// --- the agent-id shape rule (KAN-560) ---

// TestRecordDispatchRejectsInvalidAgentID pins KAN-560's write-time rule
// against the opening half. KAN-469 recorded `flow record dispatch begin
// -agent-id pending` before the Agent tool had returned a real identifier,
// and because the daemon stamps a launch id only onto a row whose
// agent_id is empty, the placeholder would have poisoned the row for the
// whole run. The refusal must therefore be the store's, on every
// dispatcher-typed path, before any SQL runs.
func TestRecordDispatchRejectsInvalidAgentID(t *testing.T) {
	t.Parallel()
	st, _ := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-record-agentid-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")

	// The placeholder words are the stand-ins a dispatcher types when it
	// does not hold the harness's identifier yet; the malformed shapes are
	// strings no identifier this pipeline records -- agent_<uuid>,
	// Claude Code's bare launch hex, the pipeline's own inline -- could
	// ever carry, since every one of them is ASCII letters, digits and the
	// '-' '_' '.' separators.
	refused := []string{
		"pending", "Pending", "PENDING", "placeholder", "none", "unknown",
		"tbd", "todo", "null", "nil", "n/a", "temp", "temporary",
		"agent pending", "agent/1", "agént", "pending\n",
	}
	for _, agentID := range refused {
		in := baseDispatch("implementer", "opus")
		in.AgentID = agentID
		if _, err := st.RecordDispatch(ctx, projectKey, "kan-1", in); !errors.Is(err, store.ErrAgentIDInvalid) {
			t.Errorf("RecordDispatch with agent id %q: err = %v, want store.ErrAgentIDInvalid", agentID, err)
		}
	}

	// Nothing leaked past the refusals: the next valid write allocates
	// seq 1, proving a refusal never consumed an append position.
	in := baseDispatch("implementer", "opus")
	in.AgentID = "agent_541a9582-890b-417e-a3c3-419047bb4ee6"
	got, err := st.RecordDispatch(ctx, projectKey, "kan-1", in)
	if err != nil {
		t.Fatalf("RecordDispatch with a real harness id: %v", err)
	}
	if got.Seq != 1 {
		t.Errorf("seq after %d refused writes = %d, want 1 (a refusal must not consume an append position)", len(refused), got.Seq)
	}
	if got.AgentID != in.AgentID {
		t.Errorf("AgentID = %q, want %q round-tripped", got.AgentID, in.AgentID)
	}
}

// TestEndDispatchRejectsInvalidAgentID carries the same rule to the
// closing half, where Claude Code reports the identifier only once the
// dispatch has actually launched -- the same temptation to type a
// stand-in, refused the same way. The refusal must also leave the row it
// names exactly as begin wrote it, so the daemon's stamp can still fill
// the identifier later.
func TestEndDispatchRejectsInvalidAgentID(t *testing.T) {
	t.Parallel()
	st, pool := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-record-end-agentid-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")

	begin := baseDispatch("implementer", "opus")
	begin.Key = "task-1"
	begin.SessionToken = "mf-end-agentid"
	if _, err := st.RecordDispatch(ctx, projectKey, "kan-1", begin); err != nil {
		t.Fatalf("RecordDispatch: %v", err)
	}

	end := records.DispatchEnd{
		SessionToken: "mf-end-agentid",
		Key:          "task-1",
		CommitSHA:    "abc1234",
		Outcome:      "completed",
		EndedAt:      time.Date(2026, 8, 22, 9, 30, 0, 0, time.UTC),
		AgentID:      "pending",
	}
	if _, err := st.EndDispatch(ctx, projectKey, "kan-1", end); !errors.Is(err, store.ErrAgentIDInvalid) {
		t.Fatalf("EndDispatch with a placeholder agent id: err = %v, want store.ErrAgentIDInvalid", err)
	}

	// The refusal closed nothing: the row is still an open window, with
	// its empty identifier intact for the daemon's stamp.
	var agentID *string
	var endedAt *time.Time
	if err := pool.QueryRow(ctx,
		`SELECT agent_id, ended_at FROM dispatches WHERE session_token = $1 AND dispatch_key = $2`,
		"mf-end-agentid", "task-1",
	).Scan(&agentID, &endedAt); err != nil {
		t.Fatalf("read the row a refused end names: %v", err)
	}
	if agentID != nil {
		t.Errorf("agent_id = %q after a refused end, want NULL", *agentID)
	}
	if endedAt != nil {
		t.Errorf("ended_at = %v after a refused end, want NULL (the window must stay open)", *endedAt)
	}
}

// TestEndDispatchRefusesAZeroWidthInlineRow pins the inline window floor:
// an inline row closed one second after its begin, with no token report, is
// refused and stays open; closed seven seconds later -- a cached docs-only
// verify (kan-960) -- it closes.
func TestEndDispatchRefusesAZeroWidthInlineRow(t *testing.T) {
	t.Parallel()
	st, _ := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-record-end-inline-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")

	begin := baseDispatch("implementer", "opus")
	begin.Key = "task-1-implementer"
	begin.SessionToken = "mf-end-inline"
	begin.AgentID = "inline"
	if _, err := st.RecordDispatch(ctx, projectKey, "kan-1", begin); err != nil {
		t.Fatalf("RecordDispatch: %v", err)
	}
	end := records.DispatchEnd{
		SessionToken: "mf-end-inline",
		Key:          "task-1-implementer",
		Outcome:      "completed",
		EndedAt:      begin.StartedAt.Add(time.Second),
	}
	if _, err := st.EndDispatch(ctx, projectKey, "kan-1", end); !errors.Is(err, store.ErrInlineWindowTooShort) {
		t.Fatalf("EndDispatch one second after an inline begin: err = %v, want store.ErrInlineWindowTooShort", err)
	}
	other := begin
	other.Key = "visual-verify"
	if _, err := st.RecordDispatch(ctx, projectKey, "kan-1", other); err != nil {
		t.Fatalf("RecordDispatch: %v", err)
	}
	blocked := end
	blocked.Key = "visual-verify"
	blocked.Outcome = "blocked"
	if _, err := st.EndDispatch(ctx, projectKey, "kan-1", blocked); err != nil {
		t.Fatalf("EndDispatch a blocked inline row one second after its begin: %v", err)
	}
	end.EndedAt = begin.StartedAt.Add(7 * time.Second)
	end.CommitSHA = "abc1234"
	if _, err := st.EndDispatch(ctx, projectKey, "kan-1", end); err != nil {
		t.Fatalf("EndDispatch seven seconds after an inline begin: %v", err)
	}
}

// TestEndDispatchRefusesAnInlineTaskRowWithNoCommit pins kan-1003's first
// refusal: a completed inline row on a task's implementer key must name its
// commit, while a non-task key, or a blocked task row, need none.
func TestEndDispatchRefusesAnInlineTaskRowWithNoCommit(t *testing.T) {
	t.Parallel()
	st, _ := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-record-end-nocommit-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")

	begin := func(key string) records.Dispatch {
		d := baseDispatch("implementer", "opus")
		d.Key = key
		d.SessionToken = "mf-end-nocommit"
		d.AgentID = "inline"
		if _, err := st.RecordDispatch(ctx, projectKey, "kan-1", d); err != nil {
			t.Fatalf("RecordDispatch %s: %v", key, err)
		}
		return d
	}
	b := begin("task-3-implementer")
	end := records.DispatchEnd{SessionToken: "mf-end-nocommit", Key: "task-3-implementer", Outcome: "completed", EndedAt: b.StartedAt.Add(10 * time.Second)}
	if _, err := st.EndDispatch(ctx, projectKey, "kan-1", end); !errors.Is(err, store.ErrInlineCommitMissing) {
		t.Fatalf("EndDispatch an inline task row with no commit: err = %v, want store.ErrInlineCommitMissing", err)
	}
	end.CommitSHA = "abc1234"
	if _, err := st.EndDispatch(ctx, projectKey, "kan-1", end); err != nil {
		t.Fatalf("EndDispatch an inline task row with a commit: %v", err)
	}
	begin("verify-gymie")
	if _, err := st.EndDispatch(ctx, projectKey, "kan-1", records.DispatchEnd{SessionToken: "mf-end-nocommit", Key: "verify-gymie", Outcome: "completed", EndedAt: b.StartedAt.Add(10 * time.Second)}); err != nil {
		t.Fatalf("EndDispatch an inline non-task row with no commit: %v", err)
	}
	begin("task-4-implementer")
	if _, err := st.EndDispatch(ctx, projectKey, "kan-1", records.DispatchEnd{SessionToken: "mf-end-nocommit", Key: "task-4-implementer", Outcome: "blocked", EndedAt: b.StartedAt.Add(10 * time.Second)}); err != nil {
		t.Fatalf("EndDispatch a blocked inline task row with no commit: %v", err)
	}
}

// TestEndDispatchRefusesAnInlineRowBegunAfterItsCommit pins kan-1003's
// second refusal: an inline row whose commit predates its begin was opened
// after the work. A row that is not inline is pinned by
// TestEndDispatchRefusesAnyRowBegunAfterItsCommit.
func TestEndDispatchRefusesAnInlineRowBegunAfterItsCommit(t *testing.T) {
	t.Parallel()
	st, _ := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-record-end-aftercommit-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")

	b := baseDispatch("implementer", "opus")
	b.Key = "task-1-implementer"
	b.SessionToken = "mf-end-aftercommit"
	b.AgentID = "inline"
	if _, err := st.RecordDispatch(ctx, projectKey, "kan-1", b); err != nil {
		t.Fatalf("RecordDispatch: %v", err)
	}
	before := b.StartedAt.Add(-time.Minute)
	after := b.StartedAt.Add(time.Minute)
	end := records.DispatchEnd{SessionToken: b.SessionToken, Key: b.Key, CommitSHA: "abc1234", Outcome: "completed", EndedAt: b.StartedAt.Add(2 * time.Minute), CommitAt: &before}
	if _, err := st.EndDispatch(ctx, projectKey, "kan-1", end); !errors.Is(err, store.ErrInlineBegunAfterCommit) {
		t.Fatalf("EndDispatch with a commit before the begin: err = %v, want store.ErrInlineBegunAfterCommit", err)
	}
	end.CommitAt = &after
	if _, err := st.EndDispatch(ctx, projectKey, "kan-1", end); err != nil {
		t.Fatalf("EndDispatch with a commit after the begin: %v", err)
	}
	// %cI has whole seconds: a commit 500 ms after a sub-second begin reads as its whole second
	s := baseDispatch("implementer", "opus")
	s.Key = "task-3-implementer"
	s.SessionToken = b.SessionToken
	s.AgentID = "inline"
	s.StartedAt = s.StartedAt.Add(300 * time.Millisecond)
	if _, err := st.RecordDispatch(ctx, projectKey, "kan-1", s); err != nil {
		t.Fatalf("RecordDispatch sub-second: %v", err)
	}
	sameSecond := s.StartedAt.Add(500 * time.Millisecond).Truncate(time.Second)
	if _, err := st.EndDispatch(ctx, projectKey, "kan-1", records.DispatchEnd{SessionToken: s.SessionToken, Key: s.Key, CommitSHA: "abc1234", Outcome: "completed", EndedAt: s.StartedAt.Add(time.Minute), CommitAt: &sameSecond}); err != nil {
		t.Fatalf("EndDispatch with a commit in the begin's second: %v", err)
	}
}

// TestEndDispatchRefusesAnyRowBegunAfterItsCommit: the commit-before-begin
// refusal holds for a row that is not inline at its end too -- row 9825 of
// kan-1083 was begun with no -agent-id and ended with a commit 1m36s older
// than its begin, and nothing refused it (kan-1083 self-review, F13).
func TestEndDispatchRefusesAnyRowBegunAfterItsCommit(t *testing.T) {
	t.Parallel()
	st, _ := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-record-end-anyaftercommit-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")

	b := baseDispatch("implementer", "opus")
	b.Key = "task-1-implementer"
	b.SessionToken = "mf-end-anyaftercommit"
	if _, err := st.RecordDispatch(ctx, projectKey, "kan-1", b); err != nil {
		t.Fatalf("RecordDispatch: %v", err)
	}
	before := b.StartedAt.Add(-time.Minute)
	after := b.StartedAt.Add(time.Minute)
	end := records.DispatchEnd{SessionToken: b.SessionToken, Key: b.Key, CommitSHA: "abc1234", Outcome: "completed", EndedAt: b.StartedAt.Add(2 * time.Minute), CommitAt: &before}
	if _, err := st.EndDispatch(ctx, projectKey, "kan-1", end); !errors.Is(err, store.ErrInlineBegunAfterCommit) {
		t.Fatalf("EndDispatch a row with no agent id and a commit before its begin: err = %v, want store.ErrInlineBegunAfterCommit", err)
	}
	end.CommitAt = &after
	if _, err := st.EndDispatch(ctx, projectKey, "kan-1", end); err != nil {
		t.Fatalf("EndDispatch with a commit after the begin: %v", err)
	}
	// %cI has whole seconds: a commit in a sub-second begin's own second is not before it
	s := baseDispatch("implementer", "opus")
	s.Key = "task-2-implementer"
	s.SessionToken = b.SessionToken
	s.StartedAt = s.StartedAt.Add(300 * time.Millisecond)
	if _, err := st.RecordDispatch(ctx, projectKey, "kan-1", s); err != nil {
		t.Fatalf("RecordDispatch sub-second: %v", err)
	}
	sameSecond := s.StartedAt.Add(500 * time.Millisecond).Truncate(time.Second)
	if _, err := st.EndDispatch(ctx, projectKey, "kan-1", records.DispatchEnd{SessionToken: s.SessionToken, Key: s.Key, CommitSHA: "abc1234", Outcome: "completed", EndedAt: s.StartedAt.Add(time.Minute), CommitAt: &sameSecond}); err != nil {
		t.Fatalf("EndDispatch with a commit in the begin's second: %v", err)
	}
}

// TestRetimeDispatchKeepsTheOriginalInstants pins `flow record dispatch
// retime`'s store half (decision retime-jsonb-drop-old): a retime moves the
// instants and commit and records its reason with the instants it replaced;
// a later retime keeps those first originals and takes its own reason; an
// empty commit keeps the stored one.
func TestRetimeDispatchKeepsTheOriginalInstants(t *testing.T) {
	t.Parallel()
	st, _ := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-record-retime-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")

	begun := time.Date(2026, 11, 16, 10, 0, 0, 0, time.UTC)
	ended := time.Date(2026, 11, 16, 10, 30, 0, 0, time.UTC)
	row := recordRetimeFixture(t, st, projectKey, begun, ended)

	early := time.Date(2026, 11, 16, 9, 40, 0, 0, time.UTC)
	got, err := st.RetimeDispatch(ctx, projectKey, "kan-1", records.DispatchRetime{
		ID: row.ID, StartedAt: early, EndedAt: ended, CommitSHA: "abc1234", Reason: "begin recorded after the work",
	})
	if err != nil {
		t.Fatalf("RetimeDispatch: %v", err)
	}
	if !got.StartedAt.Equal(early) || got.EndedAt == nil || !got.EndedAt.Equal(ended) || got.CommitSHA != "abc1234" {
		t.Fatalf("row = %v %v %q, want %v %v abc1234", got.StartedAt, got.EndedAt, got.CommitSHA, early, ended)
	}
	assertRetimed(t, got, "begin recorded after the work", begun, ended)

	later := time.Date(2026, 11, 16, 9, 50, 0, 0, time.UTC)
	laterEnd := time.Date(2026, 11, 16, 10, 20, 0, 0, time.UTC)
	got, err = st.RetimeDispatch(ctx, projectKey, "kan-1", records.DispatchRetime{
		ID: row.ID, StartedAt: later, EndedAt: laterEnd, Reason: "second look",
	})
	if err != nil {
		t.Fatalf("second RetimeDispatch: %v", err)
	}
	if !got.StartedAt.Equal(later) || !got.EndedAt.Equal(laterEnd) || got.CommitSHA != "abc1234" {
		t.Fatalf("second retime row = %v %v %q, want %v %v abc1234 (an empty commit keeps the stored one)", got.StartedAt, got.EndedAt, got.CommitSHA, later, laterEnd)
	}
	assertRetimed(t, got, "second look", begun, ended)

	run, err := st.RunRecord(ctx, projectKey, "kan-1")
	if err != nil {
		t.Fatalf("RunRecord: %v", err)
	}
	if len(run.Dispatches) != 1 {
		t.Fatalf("RunRecord dispatches = %d, want 1", len(run.Dispatches))
	}
	assertRetimed(t, run.Dispatches[0], "second look", begun, ended)
}

// TestRetimeDispatchRefusesBadInput pins the refusals: an empty reason,
// started after ended, an unknown id and another change's id each refuse
// and leave the row as it was.
func TestRetimeDispatchRefusesBadInput(t *testing.T) {
	t.Parallel()
	st, _ := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-record-retime-bad-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")
	seedChange(t, st, projectKey, "kan-2")

	begun := time.Date(2026, 11, 16, 10, 0, 0, 0, time.UTC)
	ended := time.Date(2026, 11, 16, 10, 30, 0, 0, time.UTC)
	row := recordRetimeFixture(t, st, projectKey, begun, ended)
	early := begun.Add(-20 * time.Minute)

	for _, c := range []struct {
		name   string
		change string
		in     records.DispatchRetime
		want   error
	}{
		{"empty reason", "kan-1", records.DispatchRetime{ID: row.ID, StartedAt: early, EndedAt: ended}, store.ErrInvalidRetime},
		{"started after ended", "kan-1", records.DispatchRetime{ID: row.ID, StartedAt: ended, EndedAt: early, Reason: "x"}, store.ErrInvalidRetime},
		{"unknown id", "kan-1", records.DispatchRetime{ID: 1 << 62, StartedAt: early, EndedAt: ended, Reason: "x"}, store.ErrDispatchNotFound},
		{"another change's id", "kan-2", records.DispatchRetime{ID: row.ID, StartedAt: early, EndedAt: ended, Reason: "x"}, store.ErrDispatchNotFound},
	} {
		if _, err := st.RetimeDispatch(ctx, projectKey, c.change, c.in); !errors.Is(err, c.want) {
			t.Errorf("%s: err = %v, want %v", c.name, err, c.want)
		}
	}
	run, err := st.RunRecord(ctx, projectKey, "kan-1")
	if err != nil {
		t.Fatalf("RunRecord: %v", err)
	}
	d := run.Dispatches[0]
	if !d.StartedAt.Equal(begun) || d.EndedAt == nil || !d.EndedAt.Equal(ended) || d.Retimed != nil {
		t.Fatalf("refused retimes changed the row: %v %v %+v", d.StartedAt, d.EndedAt, d.Retimed)
	}
}

// recordRetimeFixture records one inline row of kan-1 begun at begun and
// moved to end at ended, the shape a retime corrects.
func recordRetimeFixture(t *testing.T, st *store.Store, projectKey string, begun, ended time.Time) records.Dispatch {
	t.Helper()
	ctx := context.Background()
	b := baseDispatch("implementer", "opus")
	b.Key = "task-1-implementer"
	b.SessionToken = "mf-retime"
	b.AgentID = "inline"
	b.StartedAt = begun
	row, err := st.RecordDispatch(ctx, projectKey, "kan-1", b)
	if err != nil {
		t.Fatalf("RecordDispatch: %v", err)
	}
	if _, err := st.EndDispatch(ctx, projectKey, "kan-1", records.DispatchEnd{SessionToken: b.SessionToken, Key: b.Key, Outcome: "blocked", EndedAt: ended}); err != nil {
		t.Fatalf("EndDispatch: %v", err)
	}
	return row
}

func assertRetimed(t *testing.T, d records.Dispatch, reason string, started, ended time.Time) {
	t.Helper()
	r := d.Retimed
	if r == nil {
		t.Fatalf("row %d: retimed = nil, want {%s %v %v}", d.ID, reason, started, ended)
	}
	if r.Reason != reason || !r.StartedAt.Equal(started) || r.EndedAt == nil || !r.EndedAt.Equal(ended) || r.At.IsZero() {
		t.Fatalf("row %d: retimed = %+v, want reason %q startedAt %v endedAt %v and an at", d.ID, *r, reason, started, ended)
	}
}

// TestRekeyDispatchSetsTheKey pins flowd rekey-dispatch's store half: the
// repair for a row whose key's suffix expanded to nothing (kan-1009's
// self-review). A key another row of the run holds is refused and changes
// neither row; an unknown id is ErrDispatchNotFound.
func TestRekeyDispatchSetsTheKey(t *testing.T) {
	t.Parallel()
	st, pool := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-record-rekey-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")

	record := func(key string) int64 {
		b := baseDispatch("verifier", "opus")
		b.Key = key
		b.SessionToken = "mf-rekey"
		b.AgentID = "inline"
		row, err := st.RecordDispatch(ctx, projectKey, "kan-1", b)
		if err != nil {
			t.Fatalf("RecordDispatch %s: %v", key, err)
		}
		return row.ID
	}
	keyOf := func(id int64) string {
		var k string
		if err := pool.QueryRow(ctx, `SELECT dispatch_key FROM dispatches WHERE id = $1`, id).Scan(&k); err != nil {
			t.Fatalf("read row %d: %v", id, err)
		}
		return k
	}
	a, b := record("verify-"), record("verify-fix-1-gymie")
	if err := st.RekeyDispatch(ctx, a, "verify-gymie"); err != nil {
		t.Fatalf("RekeyDispatch: %v", err)
	}
	if got := keyOf(a); got != "verify-gymie" {
		t.Fatalf("key = %q, want verify-gymie", got)
	}
	if err := st.RekeyDispatch(ctx, a, "verify-fix-1-gymie"); err == nil {
		t.Fatal("RekeyDispatch onto a held key: err = nil")
	}
	if ka, kb := keyOf(a), keyOf(b); ka != "verify-gymie" || kb != "verify-fix-1-gymie" {
		t.Fatalf("refused rekey changed the rows: %q %q", ka, kb)
	}
	if err := st.RekeyDispatch(ctx, 1<<62, "x"); !errors.Is(err, store.ErrDispatchNotFound) {
		t.Fatalf("RekeyDispatch unknown id: err = %v, want store.ErrDispatchNotFound", err)
	}
}

// TestStampDispatchAgentStillAcceptsHarnessShapes pins the boundary
// KAN-560 draws: the validation covers the dispatcher-typed paths, and the
// daemon's stamp stays verbatim (its own doc comment records why). Both
// shapes -- agent_<uuid> and Claude Code's bare launch hex -- must stamp
// onto an unclaimed row.
func TestStampDispatchAgentStillAcceptsHarnessShapes(t *testing.T) {
	t.Parallel()
	st, _ := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-record-stamp-agentid-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")

	for _, agentID := range []string{
		"agent_541a9582-890b-417e-a3c3-419047bb4ee6",
		"a68cee7239419a7e7",
	} {
		begin := baseDispatch("implementer", "opus")
		begin.Key = "task-" + agentID
		begin.SessionToken = "mf-stamp-agentid"
		if _, err := st.RecordDispatch(ctx, projectKey, "kan-1", begin); err != nil {
			t.Fatalf("RecordDispatch: %v", err)
		}
		stamped, err := st.StampDispatchAgent(ctx, "mf-stamp-agentid", begin.Key, agentID)
		if err != nil {
			t.Fatalf("StampDispatchAgent with %q: %v", agentID, err)
		}
		if !stamped {
			t.Errorf("StampDispatchAgent with %q reported no rows affected, want the begin's row stamped", agentID)
		}
	}
}

// TestRecordChangeSummaryUpsertsLastWriteWins asserts the per-change
// identity the change_summaries table states: recording twice for one
// change leaves exactly one row, the second call's summary is the one that
// survives, and the created flag reports the update -- the fix run's
// summary replacing the first run's is the designed outcome, never an
// accumulation of two.
func TestRecordChangeSummaryUpsertsLastWriteWins(t *testing.T) {
	t.Parallel()
	st, _ := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-summary-upsert-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")

	first, created, err := st.RecordChangeSummary(ctx, projectKey, "kan-1", "first run's summary")
	if err != nil {
		t.Fatalf("first RecordChangeSummary: %v", err)
	}
	if !created {
		t.Errorf("first RecordChangeSummary created = false, want true")
	}
	if first.Summary != "first run's summary" {
		t.Errorf("first RecordChangeSummary summary = %q, want the recorded text", first.Summary)
	}

	second, created, err := st.RecordChangeSummary(ctx, projectKey, "kan-1", "fix run's summary")
	if err != nil {
		t.Fatalf("second RecordChangeSummary: %v", err)
	}
	if created {
		t.Errorf("second RecordChangeSummary created = true, want false (same change row updated)")
	}
	if second.ID != first.ID {
		t.Errorf("second RecordChangeSummary ID = %d, want %d (same row, updated)", second.ID, first.ID)
	}

	got, err := st.ChangeSummary(ctx, projectKey, "kan-1")
	if err != nil {
		t.Fatalf("ChangeSummary: %v", err)
	}
	if got.Summary != "fix run's summary" {
		t.Errorf("ChangeSummary summary = %q, want the last write's text", got.Summary)
	}
	if got.ID != first.ID {
		t.Errorf("ChangeSummary ID = %d, want %d", got.ID, first.ID)
	}
	if got.RecordedAt.IsZero() {
		t.Errorf("ChangeSummary RecordedAt = zero, want the row's stamp")
	}
}

// TestRecordChangeSummaryRequiresNonEmpty asserts the store refuses an
// empty or whitespace-only summary with ErrInvalidChangeSummary: a row
// that says nothing is not a summary, and a recorded blank would read in
// the bundle as the change having said so.
func TestRecordChangeSummaryRequiresNonEmpty(t *testing.T) {
	t.Parallel()
	st, _ := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-summary-empty-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")

	for _, body := range []string{"", "   \n\t  "} {
		if _, _, err := st.RecordChangeSummary(ctx, projectKey, "kan-1", body); !errors.Is(err, store.ErrInvalidChangeSummary) {
			t.Errorf("RecordChangeSummary(%q) = %v, want ErrInvalidChangeSummary", body, err)
		}
	}
	if _, _, err := st.RecordChangeSummary(ctx, "proj-summary-none", "kan-1", "a summary"); !errors.Is(err, store.ErrChangeNotFound) {
		t.Errorf("RecordChangeSummary for an unknown change = %v, want ErrChangeNotFound", err)
	}
}

// TestChangeSummaryNotFoundWithoutRow asserts the read's missing-source
// shape: a change the store knows but no run ever summarised, and an
// unknown change, both answer ErrChangeNotFound rather than an empty row
// -- the bundle's "a missing source is never fatal" case reads this
// sentinel, never a guessed blank.
func TestChangeSummaryNotFoundWithoutRow(t *testing.T) {
	t.Parallel()
	st, _ := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-summary-missing-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")

	if _, err := st.ChangeSummary(ctx, projectKey, "kan-1"); !errors.Is(err, store.ErrChangeNotFound) {
		t.Errorf("ChangeSummary with no row = %v, want ErrChangeNotFound", err)
	}
	if _, err := st.ChangeSummary(ctx, projectKey, "kan-does-not-exist"); !errors.Is(err, store.ErrChangeNotFound) {
		t.Errorf("ChangeSummary for an unknown change = %v, want ErrChangeNotFound", err)
	}
}

// TestRecordDispatchReopensAnAbortedKey pins that a begin replayed onto a key
// whose row ended aborted reopens it: ended_at and outcome cleared, started_at
// the re-run's, so the OPEN check and the window see the re-dispatch.
func TestRecordDispatchReopensAnAbortedKey(t *testing.T) {
	t.Parallel()
	st, _ := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-reopen-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")
	d := baseDispatch("implementer", "opus")
	d.SessionToken = "tok"
	d.Key = "pipeline-fix-1-fix"
	if _, err := st.RecordDispatch(ctx, projectKey, "kan-1", d); err != nil {
		t.Fatalf("RecordDispatch: %v", err)
	}
	if _, err := st.EndDispatch(ctx, projectKey, "kan-1", records.DispatchEnd{
		SessionToken: "tok", Key: d.Key, Outcome: "aborted", EndedAt: d.StartedAt.Add(time.Minute),
	}); err != nil {
		t.Fatalf("EndDispatch: %v", err)
	}
	d.StartedAt = d.StartedAt.Add(time.Hour)
	got, err := st.RecordDispatch(ctx, projectKey, "kan-1", d)
	if err != nil {
		t.Fatalf("re-begin: %v", err)
	}
	if got.EndedAt != nil || got.Outcome != "" || !got.StartedAt.Equal(d.StartedAt) {
		t.Errorf("re-begin after aborted = ended %v outcome %q started %v, want open at %v",
			got.EndedAt, got.Outcome, got.StartedAt, d.StartedAt)
	}
}

// TestRecordDispatchReopensACompletedKeyBegunLater pins that a begin of key K
// started after K's row ended completed reopens it with the new diff base: K
// begun with diff_base A, ended completed, then begun again later with B
// leaves the row open on B.
func TestRecordDispatchReopensACompletedKeyBegunLater(t *testing.T) {
	t.Parallel()
	st, _ := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-reopen-done-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")
	d := baseDispatch("implementer", "opus")
	d.SessionToken, d.Key, d.DiffBase = "tok", "task-1-implementer", "aaaaaaa"
	if _, err := st.RecordDispatch(ctx, projectKey, "kan-1", d); err != nil {
		t.Fatalf("RecordDispatch: %v", err)
	}
	if _, err := st.EndDispatch(ctx, projectKey, "kan-1", records.DispatchEnd{
		SessionToken: "tok", Key: d.Key, Outcome: "completed", EndedAt: d.StartedAt.Add(time.Minute),
	}); err != nil {
		t.Fatalf("EndDispatch: %v", err)
	}
	d.StartedAt, d.DiffBase = d.StartedAt.Add(time.Hour), "bbbbbbb"
	got, err := st.RecordDispatch(ctx, projectKey, "kan-1", d)
	if err != nil {
		t.Fatalf("re-begin: %v", err)
	}
	if got.EndedAt != nil || got.Outcome != "" || got.DiffBase != "bbbbbbb" {
		t.Errorf("re-begin after completed = ended %v outcome %q diff_base %q, want open on bbbbbbb", got.EndedAt, got.Outcome, got.DiffBase)
	}
}

// rebeginSlotModelEffort begins panel-1-primary on primary/opus/high,
// optionally ends it aborted, begins it again on principles/sonnet/medium,
// and asserts the row -- returned and as RunRecord reads it -- carries the
// second begin's three values, the same ID and seq, still open (KAN-912).
func rebeginSlotModelEffort(t *testing.T, abort bool) {
	st, _ := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-rebegin-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")
	d := baseDispatch("reviewer", "opus")
	d.SessionToken, d.Key, d.Slot, d.Effort = "tok", "panel-1-primary", "primary", "high"
	first, err := st.RecordDispatch(ctx, projectKey, "kan-1", d)
	if err != nil {
		t.Fatalf("RecordDispatch: %v", err)
	}
	if abort {
		if _, err := st.EndDispatch(ctx, projectKey, "kan-1", records.DispatchEnd{
			SessionToken: "tok", Key: d.Key, Outcome: "aborted", EndedAt: d.StartedAt.Add(time.Minute),
		}); err != nil {
			t.Fatalf("EndDispatch: %v", err)
		}
	}
	d.Slot, d.Model, d.Effort = "principles", "sonnet", "medium"
	got, err := st.RecordDispatch(ctx, projectKey, "kan-1", d)
	if err != nil {
		t.Fatalf("re-begin: %v", err)
	}
	rec, err := st.RunRecord(ctx, projectKey, "kan-1")
	if err != nil {
		t.Fatalf("RunRecord: %v", err)
	}
	if len(rec.Dispatches) != 1 {
		t.Fatalf("RunRecord has %d dispatches, want 1", len(rec.Dispatches))
	}
	for _, r := range []records.Dispatch{got, rec.Dispatches[0]} {
		if r.Slot != "principles" || r.Model != "sonnet" || r.Effort != "medium" ||
			r.ID != first.ID || r.Seq != first.Seq || r.EndedAt != nil || r.Outcome != "" {
			t.Errorf("re-begun row = slot %q model %q effort %q id %d seq %d ended %v outcome %q, want principles/sonnet/medium id %d seq %d open",
				r.Slot, r.Model, r.Effort, r.ID, r.Seq, r.EndedAt, r.Outcome, first.ID, first.Seq)
		}
	}
}

func TestRecordDispatchReBeginUpdatesSlotModelAndEffort(t *testing.T) {
	t.Parallel()
	rebeginSlotModelEffort(t, false)
}

func TestRecordDispatchReBeginOfAnAbortedKeyUpdatesSlotModelAndEffort(t *testing.T) {
	t.Parallel()
	rebeginSlotModelEffort(t, true)
}

// TestStampLoopDispatchAgentRestampsAReBegunAbortedKey pins that the
// re-dispatch of an aborted loop key clears the dead attempt's agent id, so
// the stamp names the re-run's agent rather than leaving the row on the first.
func TestStampLoopDispatchAgentRestampsAReBegunAbortedKey(t *testing.T) {
	t.Parallel()
	st, _ := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-restamp-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")
	d := baseDispatch("fixer", "opus")
	d.SessionToken = "tok"
	d.Key = "self-review-kan-1-fix-1"
	if _, err := st.RecordDispatch(ctx, projectKey, "kan-1", d); err != nil {
		t.Fatalf("RecordDispatch: %v", err)
	}
	if ok, err := st.StampLoopDispatchAgent(ctx, d.Key, "afirst"); err != nil || !ok {
		t.Fatalf("first stamp = (%v, %v), want (true, nil)", ok, err)
	}
	if _, err := st.EndDispatch(ctx, projectKey, "kan-1", records.DispatchEnd{
		SessionToken: "tok", Key: d.Key, Outcome: "aborted", EndedAt: d.StartedAt.Add(time.Minute),
	}); err != nil {
		t.Fatalf("EndDispatch: %v", err)
	}
	d.StartedAt = d.StartedAt.Add(time.Hour)
	if _, err := st.RecordDispatch(ctx, projectKey, "kan-1", d); err != nil {
		t.Fatalf("re-begin: %v", err)
	}
	ok, err := st.StampLoopDispatchAgent(ctx, d.Key, "asecond")
	if err != nil || !ok {
		t.Fatalf("stamp after re-begin = (%v, %v), want (true, nil)", ok, err)
	}
	windows, err := st.DispatchWindowsForAgent(ctx, "asecond")
	if err != nil || len(windows) != 1 {
		t.Fatalf("windows for the re-run's agent = %+v (%v), want one", windows, err)
	}
}

// TestDispatchWindowsForSessionCapsAStagelessOpenRowAtTheNextInlineBegin pins
// the cap for a row with no stage run: a never-ended inline row closes at the
// next inline begin in the same session rather than taking every later record.
func TestDispatchWindowsForSessionCapsAStagelessOpenRowAtTheNextInlineBegin(t *testing.T) {
	t.Parallel()
	st, _ := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-stageless-cap-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")

	const sessionID = "session-stageless-cap"
	first := baseDispatch("implementer", "opus")
	first.SessionToken = "tok-a"
	first.SessionID = sessionID
	first.AgentID = "inline"
	if _, err := st.RecordDispatch(ctx, projectKey, "kan-1", first); err != nil {
		t.Fatalf("RecordDispatch: %v", err)
	}
	next := first
	next.SessionToken = "tok-b"
	next.StartedAt = first.StartedAt.Add(time.Hour)
	if _, err := st.RecordDispatch(ctx, projectKey, "kan-1", next); err != nil {
		t.Fatalf("RecordDispatch: %v", err)
	}

	windows, err := st.DispatchWindowsForSession(ctx, sessionID)
	if err != nil {
		t.Fatalf("DispatchWindowsForSession: %v", err)
	}
	if len(windows) != 2 || windows[0].EndedAt == nil || !windows[0].EndedAt.Equal(next.StartedAt) || windows[1].EndedAt != nil {
		t.Fatalf("windows = %+v, want the first capped at %v and the latest open", windows, next.StartedAt)
	}
}

// TestDispatchWindowsForSessionLeavesAConcurrentInlineSiblingOpen pins the
// parallel per-worktree verifier rows: an inline begin under minInlineWindow
// after another is a sibling running beside it, never its successor, so it
// does not cap the earlier row's open window.
func TestDispatchWindowsForSessionLeavesAConcurrentInlineSiblingOpen(t *testing.T) {
	t.Parallel()
	st, _ := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-inline-sibling-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")

	const sessionID = "session-inline-sibling"
	first := baseDispatch("verifier", "opus")
	first.SessionToken = "tok-a"
	first.SessionID = sessionID
	first.AgentID = "inline"
	if _, err := st.RecordDispatch(ctx, projectKey, "kan-1", first); err != nil {
		t.Fatalf("RecordDispatch: %v", err)
	}
	sibling := first
	sibling.SessionToken = "tok-b"
	sibling.StartedAt = first.StartedAt.Add(30 * time.Millisecond)
	if _, err := st.RecordDispatch(ctx, projectKey, "kan-1", sibling); err != nil {
		t.Fatalf("RecordDispatch: %v", err)
	}

	windows, err := st.DispatchWindowsForSession(ctx, sessionID)
	if err != nil {
		t.Fatalf("DispatchWindowsForSession: %v", err)
	}
	if len(windows) != 2 || windows[0].EndedAt != nil || windows[1].EndedAt != nil {
		t.Fatalf("windows = %+v, want both siblings open", windows)
	}
}

// TestRestampDispatchReplacesAgentAndFigures pins the wrong-agent repair:
// an already-named row takes the new agent id, its harvested tokens and
// signals are replaced rather than added to, and other bag keys survive.
func TestRestampDispatchReplacesAgentAndFigures(t *testing.T) {
	t.Parallel()
	st, _ := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-record-restamp-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")

	in := baseDispatch("reviewer", "opus")
	in.AgentID = "wrong-agent"
	recorded, err := st.RecordDispatch(ctx, projectKey, "kan-1", in)
	if err != nil {
		t.Fatalf("RecordDispatch: %v", err)
	}
	if err := st.MergeDispatchMetrics(ctx, recorded.ID, json.RawMessage(`{"tokens":{"sidechain":{"input":99}},"signals":{"sidechain":{"tool_calls_total":9}},"reported":true}`)); err != nil {
		t.Fatalf("MergeDispatchMetrics: %v", err)
	}
	if err := st.RestampDispatch(ctx, recorded.ID, "right-agent", json.RawMessage(`{"tokens":{"sidechain":{"input":3}}}`)); err != nil {
		t.Fatalf("RestampDispatch: %v", err)
	}

	rec, err := st.RunRecord(ctx, projectKey, "kan-1")
	if err != nil {
		t.Fatalf("RunRecord: %v", err)
	}
	got := rec.Dispatches[0]
	if got.AgentID != "right-agent" {
		t.Errorf("agent id = %q, want right-agent", got.AgentID)
	}
	if !jsonEqual(t, got.Metrics, json.RawMessage(`{"tokens":{"sidechain":{"input":3}},"reported":true}`)) {
		t.Errorf("metrics = %s, want the patch replacing tokens and signals, reported kept", got.Metrics)
	}
	if err := st.RestampDispatch(ctx, recorded.ID+9999, "x", json.RawMessage(`{}`)); !errors.Is(err, store.ErrDispatchNotFound) {
		t.Errorf("RestampDispatch on an unknown id = %v, want ErrDispatchNotFound", err)
	}
}

// TestInlineDispatchIDAndRestampInlineDispatch pins the back-filled inline
// row's repair seam: the lookup finds the latest inline row under a token
// and key, and the restamp replaces an inline row's figures only.
func TestInlineDispatchIDAndRestampInlineDispatch(t *testing.T) {
	t.Parallel()
	st, _ := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-record-inline-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")

	record := func(key, agentID string, at time.Time) int64 {
		in := baseDispatch("implementer", "opus")
		in.SessionToken, in.Key, in.AgentID, in.StartedAt = "mf-x", key, agentID, at
		got, err := st.RecordDispatch(ctx, projectKey, "kan-1", in)
		if err != nil {
			t.Fatalf("RecordDispatch: %v", err)
		}
		return got.ID
	}
	base := time.Date(2026, 8, 22, 9, 0, 0, 0, time.UTC)
	inline := record("task-1-implementer-fix-1", "inline", base)
	agent := record("task-2-implementer", "a1", base)

	id, found, err := st.InlineDispatchID(ctx, "mf-x", "task-1-implementer-fix-1")
	if err != nil || !found || id != inline {
		t.Errorf("InlineDispatchID = (%d, %v, %v), want (%d, true, nil)", id, found, err, inline)
	}
	if _, found, err := st.InlineDispatchID(ctx, "mf-x", "task-2-implementer"); err != nil || found {
		t.Errorf("InlineDispatchID on an agent row = (%v, %v), want (false, nil)", found, err)
	}

	if err := st.MergeDispatchMetrics(ctx, inline, json.RawMessage(`{"tokens":{"main":{"output":99}},"signals":{"main":{"x":1}},"reported":true}`)); err != nil {
		t.Fatalf("MergeDispatchMetrics: %v", err)
	}
	if err := st.RestampInlineDispatch(ctx, inline, json.RawMessage(`{"tokens":{"main":{"output":7}}}`)); err != nil {
		t.Fatalf("RestampInlineDispatch: %v", err)
	}
	if err := st.MergeDispatchMetrics(ctx, agent, json.RawMessage(`{"tokens":{"sidechain":{"output":5}}}`)); err != nil {
		t.Fatalf("MergeDispatchMetrics: %v", err)
	}
	if err := st.RestampInlineDispatch(ctx, agent, json.RawMessage(`{}`)); !errors.Is(err, store.ErrDispatchNotFound) {
		t.Errorf("RestampInlineDispatch on an agent row = %v, want ErrDispatchNotFound", err)
	}
	if err := st.RestampInlineDispatch(ctx, inline, nil); !errors.Is(err, store.ErrNilMetricsPatch) {
		t.Errorf("RestampInlineDispatch with a nil patch = %v, want ErrNilMetricsPatch", err)
	}

	rec, err := st.RunRecord(ctx, projectKey, "kan-1")
	if err != nil {
		t.Fatalf("RunRecord: %v", err)
	}
	want := map[int64]string{
		inline: `{"tokens":{"main":{"output":7}},"reported":true}`,
		agent:  `{"tokens":{"sidechain":{"output":5}}}`,
	}
	for _, d := range rec.Dispatches {
		if d.AgentID != map[int64]string{inline: "inline", agent: "a1"}[d.ID] {
			t.Errorf("dispatch %d agent = %q", d.ID, d.AgentID)
		}
		if !jsonEqual(t, d.Metrics, json.RawMessage(want[d.ID])) {
			t.Errorf("dispatch %d metrics = %s, want %s", d.ID, d.Metrics, want[d.ID])
		}
	}
}

// TestEndDispatchCorrectsDiffBase pins `dispatch end -diff-base`'s store
// half: a given base replaces begin's, an omitted one leaves it (kan-1008's
// self-review: the correction took a second, agentless row).
func TestEndDispatchCorrectsDiffBase(t *testing.T) {
	t.Parallel()
	st, _ := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-end-diff-base-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")

	d := baseDispatch("verifier", "opus")
	d.SessionToken = "mf-diff-base"
	d.Key = "visual-verify-fix-3-full-gymie"
	d.DiffBase = "aa758b6a"
	if _, err := st.RecordDispatch(ctx, projectKey, "kan-1", d); err != nil {
		t.Fatalf("RecordDispatch: %v", err)
	}
	end := records.DispatchEnd{SessionToken: d.SessionToken, Key: d.Key, Outcome: "completed", EndedAt: d.StartedAt.Add(time.Minute)}
	if out, err := st.EndDispatch(ctx, projectKey, "kan-1", end); err != nil || out.DiffBase != "aa758b6a" {
		t.Fatalf("end with no diff base: DiffBase = %q, err = %v; want begin's aa758b6a kept", out.DiffBase, err)
	}
	end.DiffBase = "aa758b6a,79c0541d"
	if out, err := st.EndDispatch(ctx, projectKey, "kan-1", end); err != nil || out.DiffBase != "aa758b6a,79c0541d" {
		t.Fatalf("end with a diff base: DiffBase = %q, err = %v; want aa758b6a,79c0541d", out.DiffBase, err)
	}
}

// TestFoldDispatchMovesTheDiffBaseAndDropsTheRow pins flowd
// fold-dispatch's store half: the agentless row's base lands on the kept
// row and the agentless row is gone; a row with an agent id, or another
// session's, is ErrDispatchNotFound and changes nothing.
func TestFoldDispatchMovesTheDiffBaseAndDropsTheRow(t *testing.T) {
	t.Parallel()
	st, pool := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-fold-dispatch-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")

	record := func(key, agent, token, base string) int64 {
		t.Helper()
		d := baseDispatch("verifier", "opus")
		d.Key, d.AgentID, d.SessionToken, d.DiffBase = key, agent, token, base
		row, err := st.RecordDispatch(ctx, projectKey, "kan-1", d)
		if err != nil {
			t.Fatalf("RecordDispatch %s: %v", key, err)
		}
		return row.ID
	}
	keep := record("visual-verify-fix-3-full-gymie", "a9a8709ccc39e1f2f", "mf-fold", "aa758b6a")
	drop := record("visual-verify-fix-3-full-gymie-heads", "", "mf-fold", "aa758b6a,79c0541d")
	agent := record("visual-verify-2", "a1b2c3d4e5f6a7b8c", "mf-fold", "bb")
	other := record("visual-verify-3", "", "mf-other", "cc")

	for _, bad := range [][2]int64{{keep, agent}, {keep, other}, {keep, keep}, {keep, 1 << 62}} {
		if err := st.FoldDispatch(ctx, bad[0], bad[1]); !errors.Is(err, store.ErrDispatchNotFound) {
			t.Fatalf("FoldDispatch(%d, %d): err = %v, want store.ErrDispatchNotFound", bad[0], bad[1], err)
		}
	}
	if err := st.FoldDispatch(ctx, keep, drop); err != nil {
		t.Fatalf("FoldDispatch: %v", err)
	}
	var base string
	if err := pool.QueryRow(ctx, `SELECT diff_base FROM dispatches WHERE id = $1`, keep).Scan(&base); err != nil || base != "aa758b6a,79c0541d" {
		t.Fatalf("kept row diff_base = %q, err = %v; want aa758b6a,79c0541d", base, err)
	}
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM dispatches WHERE id IN ($1, $2, $3)`, drop, agent, other).Scan(&n); err != nil || n != 2 {
		t.Fatalf("rows left of drop, agent, other = %d, err = %v; want 2 (drop gone)", n, err)
	}
}

// TestDispatchEndedAtReadsTheLatestRow pins the settle pass's read: the
// latest row's ended_at and agent id, zero for an open row, not found for
// no row.
func TestDispatchEndedAtReadsTheLatestRow(t *testing.T) {
	t.Parallel()
	st, _ := newRecordStore(t)
	ctx := context.Background()

	projectKey := fmt.Sprintf("proj-ended-at-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")
	seedChange(t, st, projectKey, "kan-2")
	base := time.Date(2026, 8, 22, 9, 0, 0, 0, time.UTC)
	ended := base.Add(2 * time.Minute)
	// A key is unique per change, so the older row sharing it is kan-2's.
	seed := func(change, key, agentID string, at time.Time, end *time.Time) {
		in := baseDispatch("implementer", "opus")
		in.SessionToken, in.Key, in.AgentID, in.StartedAt, in.EndedAt = "mf-e", key, agentID, at, end
		if _, err := st.RecordDispatch(ctx, projectKey, change, in); err != nil {
			t.Fatalf("RecordDispatch: %v", err)
		}
	}
	early := base.Add(time.Minute)
	seed("kan-2", "k", "aold", base, &early)
	seed("kan-1", "k", "inline", base.Add(time.Minute), &ended)
	seed("kan-1", "open", "", base, nil)

	if _, got, agent, found, err := st.DispatchEndedAt(ctx, "mf-e", "k"); err != nil || !found || !got.Equal(ended) || agent != "inline" {
		t.Errorf("DispatchEndedAt(k) = (%v, %q, %v, %v), want (%v, inline, true, nil)", got, agent, found, err, ended)
	}
	if _, got, _, found, err := st.DispatchEndedAt(ctx, "mf-e", "open"); err != nil || !found || !got.IsZero() {
		t.Errorf("DispatchEndedAt(open) = (%v, %v, %v), want (zero, true, nil)", got, found, err)
	}
	if _, _, _, found, err := st.DispatchEndedAt(ctx, "mf-e", "none"); err != nil || found {
		t.Errorf("DispatchEndedAt(none) = (%v, %v), want (false, nil)", found, err)
	}
}

// TestMarkDispatchInlineFillsOnlyAnEmptyID pins the restamp repair's
// first step: an agentless row becomes inline, a row naming an agent is
// left alone.
func TestMarkDispatchInlineFillsOnlyAnEmptyID(t *testing.T) {
	t.Parallel()
	st, pool := newRecordStore(t)
	ctx := context.Background()

	projectKey := fmt.Sprintf("proj-mark-inline-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")
	ids := map[string]int64{}
	for _, agentID := range []string{"", "a1"} {
		in := baseDispatch("implementer", "opus")
		in.SessionToken, in.Key, in.AgentID = "mf-m", "k-"+agentID, agentID
		rec, err := st.RecordDispatch(ctx, projectKey, "kan-1", in)
		if err != nil {
			t.Fatalf("RecordDispatch: %v", err)
		}
		ids[agentID] = rec.ID
	}
	if ok, err := st.MarkDispatchInline(ctx, ids[""]); err != nil || !ok {
		t.Errorf("MarkDispatchInline(agentless) = (%v, %v), want (true, nil)", ok, err)
	}
	if ok, err := st.MarkDispatchInline(ctx, ids["a1"]); err != nil || ok {
		t.Errorf("MarkDispatchInline(named) = (%v, %v), want (false, nil)", ok, err)
	}
	for agentID, want := range map[string]string{"": "inline", "a1": "a1"} {
		var got string
		if err := pool.QueryRow(ctx, "SELECT COALESCE(agent_id, '') FROM dispatches WHERE id = $1", ids[agentID]).Scan(&got); err != nil {
			t.Fatalf("read back: %v", err)
		}
		if got != want {
			t.Errorf("row %d agent_id = %q, want %q", ids[agentID], got, want)
		}
	}
}

// TestEndDispatchRefusesShortWindowOnHarvestedSession pins the subagent
// window floor: a subagent row on a harvested session closed completed one
// second after its begin, with no token report, is refused; four seconds
// later, aborted, carrying a token report, or on a session no harvester
// reads, it is not refused for its window.
func TestEndDispatchRefusesShortWindowOnHarvestedSession(t *testing.T) {
	t.Parallel()
	st, _ := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-end-subagent-window-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")
	for token, harness := range map[string]string{"mf-harvested": "claude-code", "mf-unharvested": "cursor"} {
		begin := baseBeginInput(projectKey, "kan-1", "/flow", "implementation")
		begin.SessionToken = ptr(token)
		begin.Harness = harness
		if _, err := st.BeginStage(ctx, begin); err != nil {
			t.Fatalf("BeginStage: %v", err)
		}
	}
	n := 0
	end := func(token string, after time.Duration, outcome string, tokens *records.TokenReport) error {
		n++
		d := baseDispatch("explorer", "opus")
		d.SessionToken, d.Key = token, fmt.Sprintf("explore-%d", n)
		if _, err := st.RecordDispatch(ctx, projectKey, "kan-1", d); err != nil {
			t.Fatalf("RecordDispatch: %v", err)
		}
		_, err := st.EndDispatch(ctx, projectKey, "kan-1", records.DispatchEnd{
			SessionToken: token, Key: d.Key, Outcome: outcome, EndedAt: d.StartedAt.Add(after), Tokens: tokens,
		})
		return err
	}
	if err := end("mf-harvested", time.Second, "completed", nil); !errors.Is(err, store.ErrDispatchWindowTooShort) {
		t.Fatalf("one second on a harvested session: err = %v, want ErrDispatchWindowTooShort", err)
	}
	if err := end("mf-harvested", 4*time.Second, "completed", nil); err != nil {
		t.Errorf("four seconds: %v", err)
	}
	if err := end("mf-harvested", time.Second, "completed", &records.TokenReport{Input: 1, Output: 1}); errors.Is(err, store.ErrDispatchWindowTooShort) {
		t.Errorf("with a token report: refused for its window: %v", err)
	}
	if err := end("mf-harvested", time.Second, "aborted", nil); err != nil {
		t.Errorf("aborted: %v", err)
	}
	if err := end("mf-unharvested", time.Second, "completed", nil); err != nil {
		t.Errorf("non-harvested session: %v", err)
	}
}

// TestEndDispatchAdmitsAShortSkippedInlineRow pins that the inline floor
// binds a completed end only: run-verify-list's all-skipped list ends its
// row a second after begin with outcome skipped (kan-1017's self-review).
func TestEndDispatchAdmitsAShortSkippedInlineRow(t *testing.T) {
	t.Parallel()
	st, _ := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-record-end-skipped-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")

	for _, key := range []string{"verify", "verify-2"} {
		b := baseDispatch("verifier", "opus")
		b.Key = key
		b.SessionToken = "mf-end-skipped"
		b.AgentID = "inline"
		if _, err := st.RecordDispatch(ctx, projectKey, "kan-1", b); err != nil {
			t.Fatalf("RecordDispatch: %v", err)
		}
		end := records.DispatchEnd{SessionToken: "mf-end-skipped", Key: key, Outcome: "skipped", EndedAt: b.StartedAt.Add(time.Second)}
		if key == "verify-2" {
			end.Outcome = "completed"
			if _, err := st.EndDispatch(ctx, projectKey, "kan-1", end); !errors.Is(err, store.ErrInlineWindowTooShort) {
				t.Fatalf("a 1 s completed inline end: err = %v, want store.ErrInlineWindowTooShort", err)
			}
			continue
		}
		if _, err := st.EndDispatch(ctx, projectKey, "kan-1", end); err != nil {
			t.Fatalf("a 1 s skipped inline end: %v", err)
		}
	}
}

// TestSetDispatchOutcome pins flowd reoutcome-dispatch's store method: it
// sets the outcome and cause, clears the cause for a non-blocked outcome,
// and answers ErrDispatchNotFound on an unknown id.
func TestSetDispatchOutcome(t *testing.T) {
	t.Parallel()
	st, pool := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-record-reoutcome-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")

	b := baseDispatch("verifier", "opus")
	b.Key = "verify"
	b.SessionToken = "mf-reoutcome"
	row, err := st.RecordDispatch(ctx, projectKey, "kan-1", b)
	if err != nil {
		t.Fatalf("RecordDispatch: %v", err)
	}
	read := func() (*string, *string) {
		var o, c *string
		if err := pool.QueryRow(ctx, `SELECT outcome, cause FROM dispatches WHERE id = $1`, row.ID).Scan(&o, &c); err != nil {
			t.Fatalf("read row: %v", err)
		}
		return o, c
	}
	if err := st.SetDispatchOutcome(ctx, row.ID, "blocked", "test-failure"); err != nil {
		t.Fatalf("SetDispatchOutcome blocked: %v", err)
	}
	if o, c := read(); o == nil || *o != "blocked" || c == nil || *c != "test-failure" {
		t.Fatalf("row = %v %v, want blocked test-failure", o, c)
	}
	if err := st.SetDispatchOutcome(ctx, row.ID, "skipped", ""); err != nil {
		t.Fatalf("SetDispatchOutcome skipped: %v", err)
	}
	if o, c := read(); o == nil || *o != "skipped" || c != nil {
		t.Fatalf("row = %v %v, want skipped and no cause", o, c)
	}
	if err := st.SetDispatchOutcome(ctx, 1<<62, "skipped", ""); !errors.Is(err, store.ErrDispatchNotFound) {
		t.Fatalf("unknown id: err = %v, want store.ErrDispatchNotFound", err)
	}
}

// TestBeginDispatchMovesAnOpenRowsBeginEarlier pins kan-1018's self-review:
// backfill is begin-then-end, so a re-begin with an earlier instant on an open
// row moves its begin back and the end no longer refuses; a later re-begin
// leaves started_at alone.
func TestBeginDispatchMovesAnOpenRowsBeginEarlier(t *testing.T) {
	t.Parallel()
	st, _ := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-record-begin-earlier-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")

	b := baseDispatch("implementer", "opus")
	b.Key = "task-1-implementer"
	b.SessionToken = "mf-begin-earlier"
	b.AgentID = "inline"
	if _, err := st.RecordDispatch(ctx, projectKey, "kan-1", b); err != nil {
		t.Fatalf("RecordDispatch: %v", err)
	}
	t0 := b.StartedAt
	early := b
	early.StartedAt = t0.Add(-6 * time.Second)
	if _, err := st.RecordDispatch(ctx, projectKey, "kan-1", early); err != nil {
		t.Fatalf("RecordDispatch earlier: %v", err)
	}
	commitAt := t0.Add(-3 * time.Second)
	end := records.DispatchEnd{SessionToken: b.SessionToken, Key: b.Key, CommitSHA: "abc1234", Outcome: "completed", EndedAt: t0.Add(10 * time.Second), CommitAt: &commitAt}
	got, err := st.EndDispatch(ctx, projectKey, "kan-1", end)
	if err != nil {
		t.Fatalf("EndDispatch after an earlier re-begin: %v", err)
	}
	if !got.StartedAt.Equal(early.StartedAt) {
		t.Errorf("started_at = %v, want %v", got.StartedAt, early.StartedAt)
	}

	b2 := b
	b2.Key = "task-2-implementer"
	if _, err := st.RecordDispatch(ctx, projectKey, "kan-1", b2); err != nil {
		t.Fatalf("RecordDispatch K2: %v", err)
	}
	late := b2
	late.StartedAt = t0.Add(5 * time.Second)
	got2, err := st.RecordDispatch(ctx, projectKey, "kan-1", late)
	if err != nil {
		t.Fatalf("RecordDispatch K2 later: %v", err)
	}
	if !got2.StartedAt.Equal(t0) {
		t.Errorf("K2 started_at = %v, want %v", got2.StartedAt, t0)
	}
}

// endBeforeStartFixture begins one dispatch per key at …:25.8 and returns
// the store, project key and start instant.
func endBeforeStartFixture(t *testing.T, keys ...string) (*store.Store, string, time.Time) {
	t.Helper()
	st, _ := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-end-before-start-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")
	begin := baseBeginInput(projectKey, "kan-1", "/flow", "SDD + TDD per task")
	begin.SessionToken = ptr("mf-end-before-start")
	if _, err := st.BeginStage(ctx, begin); err != nil {
		t.Fatalf("BeginStage: %v", err)
	}
	start := time.Date(2026, 10, 28, 0, 11, 25, 800000000, time.UTC)
	for _, key := range keys {
		d := baseDispatch("implementer", "opus")
		d.SessionToken = "mf-end-before-start"
		d.Key = key
		d.StartedAt = start
		if _, err := st.RecordDispatch(ctx, projectKey, "kan-1", d); err != nil {
			t.Fatalf("RecordDispatch(%s): %v", key, err)
		}
	}
	return st, projectKey, start
}

func TestEndDispatchClampsSameSecondEnd(t *testing.T) {
	t.Parallel()
	st, projectKey, start := endBeforeStartFixture(t, "task-1-implementer")
	got, err := st.EndDispatch(context.Background(), projectKey, "kan-1", records.DispatchEnd{
		SessionToken: "mf-end-before-start", Key: "task-1-implementer", Outcome: "aborted",
		EndedAt: start.Truncate(time.Second),
	})
	if err != nil {
		t.Fatalf("EndDispatch: %v", err)
	}
	if got.EndedAt == nil || !got.EndedAt.Equal(start) {
		t.Errorf("same-second end stored as %v, want the start %v", got.EndedAt, start)
	}
}

func TestEndDispatchRefusesEndBeforeStart(t *testing.T) {
	t.Parallel()
	outcomes := []string{"completed", "aborted", "blocked"}
	st, projectKey, start := endBeforeStartFixture(t, outcomes...)
	ctx := context.Background()
	for _, outcome := range outcomes {
		end := records.DispatchEnd{SessionToken: "mf-end-before-start", Key: outcome, Outcome: outcome,
			EndedAt: start.Truncate(time.Second).Add(-time.Second)}
		if outcome == "blocked" {
			end.Cause = "environment"
		}
		if _, err := st.EndDispatch(ctx, projectKey, "kan-1", end); !errors.Is(err, store.ErrDispatchEndsBeforeStart) {
			t.Errorf("%s: err = %v, want ErrDispatchEndsBeforeStart", outcome, err)
		}
	}
	rec, err := st.RunRecord(ctx, projectKey, "kan-1")
	if err != nil {
		t.Fatalf("RunRecord: %v", err)
	}
	for _, d := range rec.Dispatches {
		if d.EndedAt != nil {
			t.Errorf("%s: row closed at %v, want it open", d.Key, d.EndedAt)
		}
	}
}

func TestEndDispatchKeepsClosedRowEnd(t *testing.T) {
	t.Parallel()
	st, projectKey, start := endBeforeStartFixture(t, "panel-fix-4")
	ctx := context.Background()
	t1 := start.Add(10 * time.Minute)
	if _, err := st.EndDispatch(ctx, projectKey, "kan-1", records.DispatchEnd{
		SessionToken: "mf-end-before-start", Key: "panel-fix-4", Outcome: "completed",
		CommitSHA: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", EndedAt: t1,
	}); err != nil {
		t.Fatalf("first EndDispatch: %v", err)
	}
	got, err := st.EndDispatch(ctx, projectKey, "kan-1", records.DispatchEnd{
		SessionToken: "mf-end-before-start", Key: "panel-fix-4", Outcome: "completed",
		CommitSHA: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", EndedAt: t1.Add(15 * time.Minute),
	})
	if err != nil {
		t.Fatalf("re-end EndDispatch: %v", err)
	}
	if got.EndedAt == nil || !got.EndedAt.Equal(t1) {
		t.Errorf("re-end moved ended_at to %v, want the first end %v", got.EndedAt, t1)
	}
	if got.CommitSHA != "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb" {
		t.Errorf("re-end commit = %v, want the re-pointed commit", got.CommitSHA)
	}
}

// A resumed agent stops again after its first end: an end naming the row's own agent moves
// ended_at on to that later stop (kan-1169 self-review, F16).
func TestEndDispatchByTheSameAgentExtendsTheEnd(t *testing.T) {
	t.Parallel()
	st, projectKey, start := endBeforeStartFixture(t, "panel-fix-4")
	t1 := start.Add(10 * time.Minute)
	var got records.Dispatch
	for _, at := range []time.Time{t1, t1.Add(time.Hour), t1} {
		var err error
		got, err = st.EndDispatch(context.Background(), projectKey, "kan-1", records.DispatchEnd{
			SessionToken: "mf-end-before-start", Key: "panel-fix-4", Outcome: "completed",
			AgentID: "af643dd6e23672f5f", EndedAt: at,
		})
		if err != nil {
			t.Fatalf("EndDispatch: %v", err)
		}
	}
	if want := t1.Add(time.Hour); got.EndedAt == nil || !got.EndedAt.Equal(want) {
		t.Errorf("ended_at = %v, want the latest stop %v", got.EndedAt, want)
	}
}

// TestDropMutation pins flowd drop-mutation's store half (kan-1046
// self-review, 1d): a recorded mutation is gone after DropMutation, and a
// second drop of the same id is an error.
func TestDropMutation(t *testing.T) {
	t.Parallel()
	st, _ := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-dropmutation-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")
	m, err := st.RecordMutation(ctx, projectKey, "kan-1", records.Mutation{Round: 1, Path: "p", Mutated: "x", Test: "y"})
	if err != nil {
		t.Fatalf("RecordMutation: %v", err)
	}
	if err := st.DropMutation(ctx, m.ID); err != nil {
		t.Fatalf("DropMutation: %v", err)
	}
	run, err := st.RunRecord(ctx, projectKey, "kan-1")
	if err != nil {
		t.Fatalf("RunRecord: %v", err)
	}
	if len(run.Mutations) != 0 {
		t.Errorf("mutations = %+v, want none", run.Mutations)
	}
	if err := st.DropMutation(ctx, m.ID); err == nil || !strings.Contains(err.Error(), "no such mutation") {
		t.Errorf("second DropMutation = %v, want no such mutation", err)
	}
}

// TestApplyDispatchEndAtRestampsOnTheStore pins the transcript restamp
// against the real store (kan-1044 self-review, F1-a): an end the daemon
// stamped is moved to the agent's last transcript write, though the first
// call already closed the row.
func TestApplyDispatchEndAtRestampsOnTheStore(t *testing.T) {
	t.Parallel()
	st, pool := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-record-restamp-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")
	d := baseDispatch("reviewer", "opus")
	d.Key = "panel-10-primary"
	d.SessionToken = "mf-restamp"
	d.AgentID = "agent-restamp"
	d.StartedAt = time.Now().Add(-time.Hour).UTC().Truncate(time.Millisecond)
	row, err := st.RecordDispatch(ctx, projectKey, "kan-1", d)
	if err != nil {
		t.Fatalf("RecordDispatch: %v", err)
	}
	last := d.StartedAt.Add(20 * time.Minute)
	if _, err := api.ApplyDispatchEndAt(ctx, st, projectKey, "kan-1", records.DispatchEnd{
		SessionToken: "mf-restamp", Key: d.Key, Outcome: "clean",
	}, func(string) (time.Time, bool) { return last, true }); err != nil {
		t.Fatalf("ApplyDispatchEndAt: %v", err)
	}
	var ended time.Time
	if err := pool.QueryRow(ctx, `SELECT ended_at FROM dispatches WHERE id = $1`, row.ID).Scan(&ended); err != nil {
		t.Fatalf("read row: %v", err)
	}
	if !ended.Equal(last) {
		t.Errorf("ended_at = %v, want the agent's last write %v", ended, last)
	}
}

// TestRestampStampedEnds pins flowd restamp-ends' store half (kan-1044
// self-review, F1-a): only a non-inline row whose end carries
// sub-millisecond digits, whose agent end falls inside its window, moves.
func TestRestampStampedEnds(t *testing.T) {
	t.Parallel()
	st, pool := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-record-restamp-ends-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")
	start := time.Date(2026, 10, 28, 16, 0, 0, 0, time.UTC)
	agentEnds := map[string]time.Time{}
	ids := map[string]int64{}
	for _, c := range []struct {
		agent string
		end   time.Time
		agEnd time.Time
	}{
		{"micro", start.Add(30*time.Minute + 123456*time.Microsecond), start.Add(10 * time.Minute)},
		{"milli", start.Add(30*time.Minute + 123*time.Millisecond), start.Add(10 * time.Minute)},
		{"second", start.Add(30 * time.Minute), start.Add(10 * time.Minute)},
		{"inline", start.Add(30*time.Minute + 123456*time.Microsecond), start.Add(10 * time.Minute)},
		{"early", start.Add(30*time.Minute + 123456*time.Microsecond), start.Add(-time.Minute)},
	} {
		d := baseDispatch("reviewer", "opus")
		d.Key = "panel-1-" + c.agent
		d.SessionToken = "mf-restamp-ends"
		d.AgentID = c.agent
		d.StartedAt = start
		row, err := st.RecordDispatch(ctx, projectKey, "kan-1", d)
		if err != nil {
			t.Fatalf("RecordDispatch(%s): %v", c.agent, err)
		}
		if _, err := st.RetimeDispatch(ctx, projectKey, "kan-1", records.DispatchRetime{ID: row.ID, StartedAt: start, EndedAt: c.end, Reason: "fixture"}); err != nil {
			t.Fatalf("RetimeDispatch(%s): %v", c.agent, err)
		}
		agentEnds[c.agent] = c.agEnd
		ids[c.agent] = row.ID
	}
	n, err := st.RestampStampedEnds(ctx, start, func(id string) (time.Time, bool) {
		at, ok := agentEnds[id]
		return at, ok
	})
	if err != nil {
		t.Fatalf("RestampStampedEnds: %v", err)
	}
	if n != 1 {
		t.Errorf("restamped %d, want 1", n)
	}
	for agent, id := range ids {
		var ended time.Time
		if err := pool.QueryRow(ctx, `SELECT ended_at FROM dispatches WHERE id = $1`, id).Scan(&ended); err != nil {
			t.Fatalf("read %s: %v", agent, err)
		}
		moved := ended.Equal(agentEnds[agent])
		if moved != (agent == "micro") {
			t.Errorf("%s: ended_at = %v, moved = %v", agent, ended, moved)
		}
	}
}

// TestEndDispatchTakesAnEarlierStart pins kan-1044 self-review F1-b's store
// half: an inline end carrying a start before the row's moves it there, one
// after leaves it.
func TestEndDispatchTakesAnEarlierStart(t *testing.T) {
	t.Parallel()
	st, _ := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-record-earlier-start-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")
	start := time.Date(2026, 10, 28, 16, 9, 21, 0, time.UTC)
	commit := start.Add(5 * time.Second)
	for _, tc := range []struct {
		key        string
		sent, want time.Time
	}{
		{"task-9-implementer", start.Add(-12 * time.Minute), start.Add(-12 * time.Minute)},
		{"task-10-implementer", start.Add(time.Minute), start},
	} {
		d := baseDispatch("implementer", "opus")
		d.Key = tc.key
		d.SessionToken = "mf-earlier-start"
		d.AgentID = "inline"
		d.StartedAt = start
		if _, err := st.RecordDispatch(ctx, projectKey, "kan-1", d); err != nil {
			t.Fatalf("RecordDispatch(%s): %v", tc.key, err)
		}
		sent := tc.sent
		got, err := st.EndDispatch(ctx, projectKey, "kan-1", records.DispatchEnd{
			SessionToken: "mf-earlier-start", Key: tc.key, Outcome: "completed",
			CommitSHA: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", EndedAt: commit.Add(time.Second),
			CommitAt: &commit, StartedAt: &sent,
		})
		if err != nil {
			t.Fatalf("EndDispatch(%s): %v", tc.key, err)
		}
		if !got.StartedAt.Equal(tc.want) {
			t.Errorf("%s: started_at = %v, want %v", tc.key, got.StartedAt, tc.want)
		}
	}
}

// TestDropDispatchMovesTokensToTheKeptRow pins flowd drop-dispatch's store
// half (kan-1044 self-review, F1-b).
func TestDropDispatchMovesTokensToTheKeptRow(t *testing.T) {
	t.Parallel()
	st, pool := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-record-drop-dispatch-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")
	seedChange(t, st, projectKey, "kan-2")
	rec := func(change, key string) int64 {
		d := baseDispatch("implementer", "opus")
		d.Key = key
		d.SessionToken = "mf-drop-dispatch"
		d.AgentID = "inline"
		row, err := st.RecordDispatch(ctx, projectKey, change, d)
		if err != nil {
			t.Fatalf("RecordDispatch(%s): %v", key, err)
		}
		return row.ID
	}
	drop, keep, other := rec("kan-1", "task-7-implementer"), rec("kan-1", "task-7-implementer-retry"), rec("kan-2", "task-7-implementer")
	if _, err := pool.Exec(ctx, `UPDATE dispatches SET metrics = '{"tokens":{"main":{"input":5}}}' WHERE id = $1`, drop); err != nil {
		t.Fatalf("seed tokens: %v", err)
	}
	if err := st.DropDispatch(ctx, other, keep); err == nil {
		t.Fatal("DropDispatch across changes: err = nil")
	}
	if err := st.DropDispatch(ctx, drop, keep); err != nil {
		t.Fatalf("DropDispatch: %v", err)
	}
	var n int
	var tokens *string
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM dispatches WHERE id = $1`, drop).Scan(&n); err != nil || n != 0 {
		t.Errorf("drop row count = %d (%v), want 0", n, err)
	}
	if err := pool.QueryRow(ctx, `SELECT metrics->'tokens'->'main'->>'input' FROM dispatches WHERE id = $1`, keep).Scan(&tokens); err != nil || tokens == nil || *tokens != "5" {
		t.Errorf("keep tokens = %v (%v), want 5", tokens, err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM dispatches WHERE id = $1`, other).Scan(&n); err != nil || n != 1 {
		t.Errorf("other change's row count = %d (%v), want 1", n, err)
	}
}

// TestSetDispatchSlot pins kan-1061's self-review repair: a reviewer row's
// slot is set to one its key names, a slot the key does not name is refused,
// and an unknown id or a non-reviewer row is ErrDispatchNotFound.
func TestSetDispatchSlot(t *testing.T) {
	t.Parallel()
	st, pool := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-record-reslot-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")

	b := baseDispatch("reviewer", "opus")
	b.Key = "panel-3-test-sanity+performance"
	b.Slot = "test-sanity"
	b.SessionToken = "mf-reslot"
	row, err := st.RecordDispatch(ctx, projectKey, "kan-1", b)
	if err != nil {
		t.Fatalf("RecordDispatch: %v", err)
	}
	read := func() string {
		var s string
		if err := pool.QueryRow(ctx, `SELECT slot FROM dispatches WHERE id = $1`, row.ID).Scan(&s); err != nil {
			t.Fatalf("read row: %v", err)
		}
		return s
	}
	if err := st.SetDispatchSlot(ctx, row.ID, "mutation"); err == nil {
		t.Fatal("SetDispatchSlot accepted a slot the key does not name")
	}
	if err := st.SetDispatchSlot(ctx, row.ID, "test-sanity+performance"); err != nil {
		t.Fatalf("SetDispatchSlot: %v", err)
	}
	if s := read(); s != "test-sanity+performance" {
		t.Fatalf("slot = %q, want test-sanity+performance", s)
	}
	if err := st.SetDispatchSlot(ctx, 1<<62, "primary"); !errors.Is(err, store.ErrDispatchNotFound) {
		t.Fatalf("unknown id: err = %v, want store.ErrDispatchNotFound", err)
	}
	v := baseDispatch("verifier", "opus")
	v.Key = "verify"
	v.SessionToken = "mf-reslot"
	vrow, err := st.RecordDispatch(ctx, projectKey, "kan-1", v)
	if err != nil {
		t.Fatalf("RecordDispatch verifier: %v", err)
	}
	if err := st.SetDispatchSlot(ctx, vrow.ID, "primary"); !errors.Is(err, store.ErrDispatchNotFound) {
		t.Fatalf("non-reviewer row: err = %v, want store.ErrDispatchNotFound", err)
	}
}

// TestRecordDispatchRefusesOutOfSequencePlannerKey pins that a /flow
// planner begin must take its run's next plan-<n> key (kan-1075
// self-review, F2): a skipped number is refused naming the expected key,
// while a replayed key and another session token's plan-1 pass.
func TestRecordDispatchRefusesOutOfSequencePlannerKey(t *testing.T) {
	t.Parallel()
	st, _ := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-planner-key-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")

	begin := func(token, key string) error {
		in := baseDispatch("planner", "opus")
		in.SessionToken = token
		in.Key = key
		_, err := st.RecordDispatch(ctx, projectKey, "kan-1", in)
		return err
	}
	for _, tc := range []struct {
		token, key string
		want       string
	}{
		{"mf-a", "plan-1", ""},
		{"mf-a", "plan-4", "plan-2"},
		{"mf-a", "plan-2", ""},
		{"mf-a", "plan-1", ""},
		{"mf-b", "plan-1", ""},
		{"mf-b", "plan-3", "plan-2"},
	} {
		err := begin(tc.token, tc.key)
		switch {
		case tc.want == "" && err != nil:
			t.Errorf("%s %s: %v, want accepted", tc.token, tc.key, err)
		case tc.want != "" && (!errors.Is(err, store.ErrPlannerKeyOutOfSequence) || !strings.Contains(err.Error(), tc.want)):
			t.Errorf("%s %s: %v, want ErrPlannerKeyOutOfSequence naming %s", tc.token, tc.key, err, tc.want)
		}
	}
}

// TestEndDispatchLaterVerifyGroupExtendsInlineVerifierRow pins that the
// test group's end moves an inline verifier row's finish past the lint
// group's (kan-1075 self-review, F4), and that an earlier end never pulls
// it back.
func TestEndDispatchLaterVerifyGroupExtendsInlineVerifierRow(t *testing.T) {
	t.Parallel()
	st, _ := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-verify-groups-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")

	in := baseDispatch("verifier", "sonnet")
	in.SessionToken = "mf-verify"
	in.Key = "verify"
	in.AgentID = "inline"
	start := in.StartedAt
	lintEnd, testEnd := start.Add(5*time.Second), start.Add(30*time.Second)
	for _, step := range []struct{ end, want time.Time }{
		{lintEnd, lintEnd}, {testEnd, testEnd}, {lintEnd, testEnd},
	} {
		if _, err := st.RecordDispatch(ctx, projectKey, "kan-1", in); err != nil {
			t.Fatalf("RecordDispatch: %v", err)
		}
		out, err := st.EndDispatch(ctx, projectKey, "kan-1", records.DispatchEnd{
			SessionToken: in.SessionToken, Key: in.Key, Outcome: "completed", EndedAt: step.end,
		})
		if err != nil {
			t.Fatalf("EndDispatch at %s: %v", step.end, err)
		}
		if out.EndedAt == nil || !out.EndedAt.Equal(step.want) {
			t.Errorf("end at %s: ended_at = %v, want %s", step.end, out.EndedAt, step.want)
		}
	}
}

// TestRecordDispatchKeepsRequest pins the request column (kan-1081
// self-review, F5): an operator-asked row records the /flow-interactive
// request it ran for, and a re-begin that names none keeps the stored one
// and leaves an ended row ended.
func TestRecordDispatchKeepsRequest(t *testing.T) {
	t.Parallel()
	st, _ := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-dispatch-request-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")

	const token = "fi-dispatch-request"
	twelve, thirteen := 12, 13
	begin := func(req *int) records.Dispatch {
		t.Helper()
		d := baseDispatch("implementer", "opus")
		d.SessionToken = token
		d.Key = "operator-1"
		d.Request = req
		out, err := st.RecordDispatch(ctx, projectKey, "kan-1", d)
		if err != nil {
			t.Fatalf("RecordDispatch: %v", err)
		}
		return out
	}

	if got := begin(&twelve); got.Request == nil || *got.Request != 12 {
		t.Fatalf("begin with request 12: Request = %v, want 12", got.Request)
	}
	ended, err := st.EndDispatch(ctx, projectKey, "kan-1", records.DispatchEnd{
		SessionToken: token,
		Key:          "operator-1",
		Outcome:      "completed",
		EndedAt:      time.Date(2026, 8, 22, 9, 5, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatalf("EndDispatch: %v", err)
	}

	got := begin(nil)
	if got.Request == nil || *got.Request != 12 {
		t.Errorf("re-begin with no request: Request = %v, want the stored 12", got.Request)
	}
	if got.Outcome != "completed" {
		t.Errorf("re-begin with no request: Outcome = %q, want completed", got.Outcome)
	}
	if got.EndedAt == nil || !got.EndedAt.Equal(*ended.EndedAt) {
		t.Errorf("re-begin with no request: EndedAt = %v, want %v unchanged", got.EndedAt, ended.EndedAt)
	}

	if got := begin(&thirteen); got.Request == nil || *got.Request != 13 {
		t.Errorf("re-begin with request 13: Request = %v, want 13", got.Request)
	}

	none := baseDispatch("reviewer", "opus")
	none.SessionToken = token
	none.Key = "operator-2"
	if _, err := st.RecordDispatch(ctx, projectKey, "kan-1", none); err != nil {
		t.Fatalf("RecordDispatch with no request: %v", err)
	}
	rec, err := st.RunRecord(ctx, projectKey, "kan-1")
	if err != nil {
		t.Fatalf("RunRecord: %v", err)
	}
	for _, d := range rec.Dispatches {
		switch d.Key {
		case "operator-1":
			if d.Request == nil || *d.Request != 13 {
				t.Errorf("stored operator-1: Request = %v, want 13", d.Request)
			}
		case "operator-2":
			if d.Request != nil {
				t.Errorf("stored operator-2: Request = %d, want nil", *d.Request)
			}
		}
	}
}

// TestRecordDispatchRefusesOperatorKeyReuseAndMissingRequest pins that an
// operator-asked begin refuses a key held under another session token (naming
// the next free key) and a first begin with no request, while a same-token
// replay passes.
func TestRecordDispatchRefusesOperatorKeyReuseAndMissingRequest(t *testing.T) {
	t.Parallel()
	st, _ := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-operator-key-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")

	one := 1
	begin := func(token, key string, req *int) error {
		in := baseDispatch("implementer", "opus")
		in.SessionToken = token
		in.Key = key
		in.Request = req
		_, err := st.RecordDispatch(ctx, projectKey, "kan-1", in)
		return err
	}
	if err := begin("fi-a", "operator-1", &one); err != nil {
		t.Fatalf("first begin: %v", err)
	}
	if err := begin("fi-a", "operator-1", nil); err != nil {
		t.Errorf("same-token replay: %v, want accepted", err)
	}
	if err := begin("fi-b", "operator-1", &one); !errors.Is(err, store.ErrOperatorKeyReused) || !strings.Contains(err.Error(), "operator-2") {
		t.Errorf("reused key: %v, want ErrOperatorKeyReused naming operator-2", err)
	}
	if err := begin("fi-a", "operator-2", nil); !errors.Is(err, store.ErrOperatorAskedNoRequest) {
		t.Errorf("no request: %v, want ErrOperatorAskedNoRequest", err)
	}
}

// TestRestampDispatchEnd pins kan-1099 self-review F11: a closed row's
// ended_at moves to a given instant; an open row, an unknown id and an
// instant before started_at are refused; and the inline restamp drops a
// stale apportioned key.
func TestRestampDispatchEnd(t *testing.T) {
	t.Parallel()
	st, _ := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-record-restamp-end-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")
	base := time.Date(2026, 11, 16, 11, 0, 0, 0, time.UTC)
	record := func(key string) int64 {
		in := baseDispatch("verifier", "opus")
		in.SessionToken, in.Key, in.AgentID, in.StartedAt = "mf-x", key, "inline", base
		got, err := st.RecordDispatch(ctx, projectKey, "kan-1", in)
		if err != nil {
			t.Fatalf("RecordDispatch: %v", err)
		}
		return got.ID
	}
	closed, open := record("verify-a"), record("verify-b")
	if _, err := st.EndDispatch(ctx, projectKey, "kan-1", records.DispatchEnd{SessionToken: "mf-x", Key: "verify-a", Outcome: "blocked", EndedAt: base.Add(30 * time.Hour)}); err != nil {
		t.Fatalf("EndDispatch: %v", err)
	}
	at := base.Add(2 * time.Hour)
	if err := st.RestampDispatchEnd(ctx, closed, at); err != nil {
		t.Fatalf("RestampDispatchEnd: %v", err)
	}
	for name, c := range map[string]struct {
		id int64
		t  time.Time
	}{"an open row": {open, at}, "an unknown id": {closed + 1000, at}, "an end before the start": {closed, base.Add(-time.Minute)}} {
		if err := st.RestampDispatchEnd(ctx, c.id, c.t); !errors.Is(err, store.ErrDispatchNotFound) {
			t.Errorf("%s: RestampDispatchEnd = %v, want ErrDispatchNotFound", name, err)
		}
	}
	if err := st.MergeDispatchMetrics(ctx, closed, json.RawMessage(`{"apportioned":{"records":153}}`)); err != nil {
		t.Fatalf("MergeDispatchMetrics: %v", err)
	}
	if err := st.RestampInlineDispatch(ctx, closed, json.RawMessage(`{"tokens":{"main":{"output":7}}}`)); err != nil {
		t.Fatalf("RestampInlineDispatch: %v", err)
	}
	rec, err := st.RunRecord(ctx, projectKey, "kan-1")
	if err != nil {
		t.Fatalf("RunRecord: %v", err)
	}
	for _, d := range rec.Dispatches {
		switch d.ID {
		case closed:
			if d.EndedAt == nil || !d.EndedAt.Equal(at) {
				t.Errorf("closed row ended_at = %v, want %v", d.EndedAt, at)
			}
			if strings.Contains(string(d.Metrics), "apportioned") {
				t.Errorf("closed row metrics keep apportioned: %s", d.Metrics)
			}
		case open:
			if d.EndedAt != nil {
				t.Errorf("open row ended_at = %v, want nil", d.EndedAt)
			}
		}
	}
}

// linkDay is the day every stage-link case below is set on.
func linkDay(h, m int) time.Time { return time.Date(2026, 8, 22, h, m, 0, 0, time.UTC) }

// seedLinkRun inserts one stage run of projectKey's kan-1 directly, so a case
// can hold several runs open at once -- BeginStage supersedes the open run.
// A nil end leaves the run open; it returns the run's id.
func seedLinkRun(t *testing.T, pool *pgxpool.Pool, projectKey, token string, attempt int, start time.Time, end *time.Time) int64 {
	t.Helper()
	var id int64
	if err := pool.QueryRow(context.Background(), `
		INSERT INTO stage_runs (change_id, harness, command, stage, attempt, started_at, ended_at, session_token, metrics)
		SELECT id, 'claude-code', '/flow', 'flow.sdd-tdd', $2, $3, $4, $5, '{}'::jsonb
		FROM changes WHERE project_key = $1 AND name = 'kan-1'
		RETURNING id`, projectKey, attempt, start, end, token).Scan(&id); err != nil {
		t.Fatalf("seed stage run: %v", err)
	}
	return id
}

func linkDispatch(token, key string, at time.Time) records.Dispatch {
	d := baseDispatch("implementer", "opus")
	d.SessionToken = token
	d.Key = key
	d.StartedAt = at
	return d
}

// TestDispatchBegunInsideAStageRunIsLinked pins that a begin landing inside a
// marked stage run carries that run's id (kan-1091: almost every row was
// unlinked), opening no auto run, while one begun before every run behaves
// as it did.
func TestDispatchBegunInsideAStageRunIsLinked(t *testing.T) {
	t.Parallel()
	st, pool := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-link-inside-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")
	run := seedLinkRun(t, pool, projectKey, "t1", 1, linkDay(10, 0), nil)

	got, err := st.RecordDispatch(ctx, projectKey, "kan-1", linkDispatch("t1", "task-1-implementer", linkDay(10, 5)))
	if err != nil {
		t.Fatalf("RecordDispatch: %v", err)
	}
	if got.StageRunID == nil || *got.StageRunID != run {
		t.Fatalf("stage_run_id = %v, want %d", got.StageRunID, run)
	}
	early, err := st.RecordDispatch(ctx, projectKey, "kan-1", linkDispatch("t1", "task-2-implementer", linkDay(9, 59)))
	if err != nil {
		t.Fatalf("RecordDispatch early: %v", err)
	}
	if early.StageRunID != nil {
		t.Fatalf("early stage_run_id = %v, want nil", *early.StageRunID)
	}
	if runs := autoRuns(t, st, projectKey); len(runs) != 0 {
		t.Fatalf("auto runs = %+v, want none", runs)
	}
}

// TestDispatchLinkPrefersTheSameSessionToken pins that among concurrent runs
// holding the begin, the one of the dispatch's own session wins.
func TestDispatchLinkPrefersTheSameSessionToken(t *testing.T) {
	t.Parallel()
	st, pool := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-link-token-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")
	seedLinkRun(t, pool, projectKey, "t1", 1, linkDay(10, 0), nil)
	t2 := seedLinkRun(t, pool, projectKey, "t2", 2, linkDay(10, 1), nil)

	got, err := st.RecordDispatch(ctx, projectKey, "kan-1", linkDispatch("t2", "task-1-implementer", linkDay(10, 5)))
	if err != nil {
		t.Fatalf("RecordDispatch: %v", err)
	}
	if got.StageRunID == nil || *got.StageRunID != t2 {
		t.Fatalf("stage_run_id = %v, want the t2 run %d", got.StageRunID, t2)
	}
}

// TestDispatchLinkLeavesAnAmbiguousBeginUnlinked pins that a tie -- among
// same-token runs, or among all runs when none shares the token -- is never
// guessed onto a run, and opens no auto run while a run is open.
func TestDispatchLinkLeavesAnAmbiguousBeginUnlinked(t *testing.T) {
	t.Parallel()
	st, pool := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-link-ambiguous-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")
	seedLinkRun(t, pool, projectKey, "t3", 1, linkDay(10, 0), nil)
	seedLinkRun(t, pool, projectKey, "t3", 2, linkDay(10, 1), nil)

	for _, token := range []string{"t3", "t4"} {
		got, err := st.RecordDispatch(ctx, projectKey, "kan-1", linkDispatch(token, "task-1-implementer-"+token, linkDay(10, 5)))
		if err != nil {
			t.Fatalf("RecordDispatch %s: %v", token, err)
		}
		if got.StageRunID != nil {
			t.Errorf("%s: stage_run_id = %d, want nil", token, *got.StageRunID)
		}
	}
	if runs := autoRuns(t, st, projectKey); len(runs) != 0 {
		t.Fatalf("auto runs = %+v, want none", runs)
	}
}

// TestDispatchLinkUsesTheBeginInstantOnReplay pins that a journal replay
// recorded after its run ended links to the run holding its begin, never
// the run open at replay time.
func TestDispatchLinkUsesTheBeginInstantOnReplay(t *testing.T) {
	t.Parallel()
	st, pool := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-link-replay-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")
	end := linkDay(10, 10)
	a := seedLinkRun(t, pool, projectKey, "t1", 1, linkDay(10, 0), &end)
	seedLinkRun(t, pool, projectKey, "t1", 2, end, nil)

	got, err := st.RecordDispatch(ctx, projectKey, "kan-1", linkDispatch("t1", "task-1-implementer", linkDay(10, 5)))
	if err != nil {
		t.Fatalf("RecordDispatch: %v", err)
	}
	if got.StageRunID == nil || *got.StageRunID != a {
		t.Fatalf("stage_run_id = %v, want run A %d", got.StageRunID, a)
	}
}

// TestStageLinkBackfillLinksOnlyUnambiguousRows pins 0069's back-fill: it
// links a NULL row inside a unique window, leaves an ambiguous or uncovered
// one NULL, and a second run changes nothing.
func TestStageLinkBackfillLinksOnlyUnambiguousRows(t *testing.T) {
	t.Parallel()
	st, pool := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-link-backfill-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")
	aEnd, bEnd := linkDay(8, 30), linkDay(9, 30)
	a := seedLinkRun(t, pool, projectKey, "x", 1, linkDay(8, 0), &aEnd)
	seedLinkRun(t, pool, projectKey, "y", 2, linkDay(9, 0), &bEnd)
	seedLinkRun(t, pool, projectKey, "y", 3, linkDay(9, 0), &bEnd)

	keys := map[string]time.Time{"unique": linkDay(8, 10), "ambiguous": linkDay(9, 10), "before": linkDay(7, 0)}
	for key, at := range keys {
		if _, err := st.RecordDispatch(ctx, projectKey, "kan-1", linkDispatch("y", key, at)); err != nil {
			t.Fatalf("RecordDispatch %s: %v", key, err)
		}
	}
	if _, err := pool.Exec(ctx, `UPDATE dispatches SET stage_run_id = NULL
		WHERE change_id = (SELECT id FROM changes WHERE project_key = $1)`, projectKey); err != nil {
		t.Fatalf("unlink: %v", err)
	}
	sql, err := os.ReadFile("migrations/0069_dispatch_stage_run.sql")
	if err != nil {
		t.Fatalf("read migration: %v", err)
	}
	if _, err := pool.Exec(ctx, string(sql)); err != nil {
		t.Fatalf("run migration: %v", err)
	}
	links := func() map[string]*int64 {
		t.Helper()
		rows, err := pool.Query(ctx, `SELECT d.dispatch_key, d.stage_run_id FROM dispatches d
			JOIN changes c ON c.id = d.change_id WHERE c.project_key = $1`, projectKey)
		if err != nil {
			t.Fatalf("read links: %v", err)
		}
		defer rows.Close()
		out := map[string]*int64{}
		for rows.Next() {
			var k string
			var id *int64
			if err := rows.Scan(&k, &id); err != nil {
				t.Fatalf("scan link: %v", err)
			}
			out[k] = id
		}
		return out
	}
	got := links()
	if got["unique"] == nil || *got["unique"] != a || got["ambiguous"] != nil || got["before"] != nil {
		t.Fatalf("links after back-fill = unique %v, ambiguous %v, before %v; want %d, nil, nil",
			got["unique"], got["ambiguous"], got["before"], a)
	}
	tag, err := pool.Exec(ctx, string(sql))
	if err != nil {
		t.Fatalf("re-run migration: %v", err)
	}
	if tag.RowsAffected() != 0 || !reflect.DeepEqual(links(), got) {
		t.Fatalf("re-run changed links: %d rows affected", tag.RowsAffected())
	}
}

// TestLinkedOpenDispatchKeepsItsNextBeginCap pins that an inline row now
// linked to a still-open marked run is still capped at the next inline begin
// of its session, so it never takes every later main-thread record.
func TestLinkedOpenDispatchKeepsItsNextBeginCap(t *testing.T) {
	t.Parallel()
	st, pool := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-link-cap-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")
	const sessionID = "session-link-cap"
	run := seedLinkRun(t, pool, projectKey, "t1", 1, linkDay(10, 0), nil)

	first := linkDispatch("t1", "verify-1", linkDay(10, 5))
	first.SessionID = sessionID
	first.AgentID = "inline"
	got, err := st.RecordDispatch(ctx, projectKey, "kan-1", first)
	if err != nil {
		t.Fatalf("RecordDispatch: %v", err)
	}
	if got.StageRunID == nil || *got.StageRunID != run {
		t.Fatalf("first stage_run_id = %v, want %d", got.StageRunID, run)
	}
	next := first
	next.Key = "verify-2"
	next.StartedAt = linkDay(11, 0)
	if _, err := st.RecordDispatch(ctx, projectKey, "kan-1", next); err != nil {
		t.Fatalf("RecordDispatch next: %v", err)
	}
	windows, err := st.DispatchWindowsForSession(ctx, sessionID)
	if err != nil {
		t.Fatalf("DispatchWindowsForSession: %v", err)
	}
	if len(windows) != 2 || windows[0].EndedAt == nil || !windows[0].EndedAt.Equal(next.StartedAt) {
		t.Fatalf("windows = %+v, want the first capped at %v", windows, next.StartedAt)
	}
}

// TestMarkDispatchUnattributedStampsOneRow pins the per-row twin of
// MarkDispatchesUnattributed: the named row gets the reason, a sibling under
// the same token is untouched, and a row carrying tokens is never stamped.
func TestMarkDispatchUnattributedStampsOneRow(t *testing.T) {
	t.Parallel()
	st, _ := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-unattributed-one-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")

	record := func(role string) records.Dispatch {
		t.Helper()
		in := baseDispatch(role, "opus")
		in.SessionToken = "mf-unattributed-one"
		out, err := st.RecordDispatch(ctx, projectKey, "kan-1", in)
		if err != nil {
			t.Fatalf("RecordDispatch %s: %v", role, err)
		}
		return out
	}
	target, sibling, measured := record("implementer"), record("reviewer"), record("panel-fix")
	if err := st.MergeDispatchMetrics(ctx, measured.ID, json.RawMessage(`{"tokens":{"input":10}}`)); err != nil {
		t.Fatalf("MergeDispatchMetrics: %v", err)
	}

	for _, id := range []int64{target.ID, measured.ID} {
		if err := st.MarkDispatchUnattributed(ctx, id, "settle candidates overflowed"); err != nil {
			t.Fatalf("MarkDispatchUnattributed %d: %v", id, err)
		}
	}

	rec, err := st.RunRecord(ctx, projectKey, "kan-1")
	if err != nil {
		t.Fatalf("RunRecord: %v", err)
	}
	want := map[int64]string{
		target.ID:   `{"unattributed":{"reason":"settle candidates overflowed"}}`,
		sibling.ID:  `{}`,
		measured.ID: `{"tokens":{"input":10}}`,
	}
	for _, d := range rec.Dispatches {
		if !jsonEqual(t, d.Metrics, json.RawMessage(want[d.ID])) {
			t.Errorf("dispatch %d metrics = %s, want %s", d.ID, d.Metrics, want[d.ID])
		}
	}
}

// TestClosedUnmeasuredInlineRows pins the settle pass's store-derived
// candidates: the session's closed inline rows ended at or before the
// cut-off with neither tokens nor an unattributed stamp, and nothing else.
func TestClosedUnmeasuredInlineRows(t *testing.T) {
	t.Parallel()
	st, _ := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-closed-inline-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")

	const sessionID = "session-closed-inline"
	start := time.Date(2026, 8, 22, 9, 0, 0, 0, time.UTC)
	before := start.Add(10 * time.Minute)
	record := func(key, agent, session string, ended *time.Time) records.Dispatch {
		t.Helper()
		in := baseDispatch("verifier", "opus")
		in.Key = key
		in.SessionToken = "mf-closed-" + key
		in.SessionID = session
		in.AgentID = agent
		in.EndedAt = ended
		if ended != nil {
			in.Outcome = "completed"
		}
		out, err := st.RecordDispatch(ctx, projectKey, "kan-1", in)
		if err != nil {
			t.Fatalf("RecordDispatch %s: %v", key, err)
		}
		return out
	}
	at := func(d time.Duration) *time.Time { v := start.Add(d); return &v }

	want := record("verify-fix-1-a", "inline", sessionID, at(time.Minute))
	record("verify-open", "inline", sessionID, nil)
	measured := record("verify-measured", "inline", sessionID, at(time.Minute))
	stamped := record("verify-stamped", "inline", sessionID, at(time.Minute))
	record("task-1-implementer", "a68cee7239419a7e7", sessionID, at(time.Minute))
	record("verify-later", "inline", sessionID, at(time.Hour))
	record("verify-elsewhere", "inline", "session-someone-else", at(time.Minute))
	if err := st.MergeDispatchMetrics(ctx, measured.ID, json.RawMessage(`{"tokens":{"input":1}}`)); err != nil {
		t.Fatalf("MergeDispatchMetrics: %v", err)
	}
	if err := st.MarkDispatchUnattributed(ctx, stamped.ID, "settle candidates overflowed"); err != nil {
		t.Fatalf("MarkDispatchUnattributed: %v", err)
	}

	rows, err := st.ClosedUnmeasuredInlineRows(ctx, sessionID, before)
	if err != nil {
		t.Fatalf("ClosedUnmeasuredInlineRows: %v", err)
	}
	if len(rows) != 1 || rows[0].ID != want.ID || rows[0].Key != "verify-fix-1-a" || rows[0].SessionToken != "mf-closed-verify-fix-1-a" ||
		!rows[0].StartedAt.Equal(start) || !rows[0].EndedAt.Equal(*at(time.Minute)) {
		t.Fatalf("rows = %+v, want only row %d", rows, want.ID)
	}
}

// TestRecordVerifyRunKeepsTheFlakyCount pins the flaky column: a count given
// reads back, and a run recorded without one reads back nil.
func TestRecordVerifyRunKeepsTheFlakyCount(t *testing.T) {
	t.Parallel()
	st, _ := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-verify-flaky-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")
	three := 3
	at := time.Date(2026, 11, 18, 10, 0, 0, 0, time.UTC)
	for _, in := range []records.VerifyRun{
		{Kind: "run-verify-list", Label: "visual", Flaky: &three, RecordedAt: at},
		{Kind: "run-verify-list", Label: "test", RecordedAt: at.Add(time.Minute)},
	} {
		if _, err := st.RecordVerifyRun(ctx, projectKey, "kan-1", in); err != nil {
			t.Fatalf("RecordVerifyRun: %v", err)
		}
	}
	list, err := st.ListVerifyRuns(ctx, projectKey, "kan-1")
	if err != nil || len(list) != 2 {
		t.Fatalf("ListVerifyRuns = %d rows, %v; want 2", len(list), err)
	}
	if list[0].Flaky == nil || *list[0].Flaky != 3 {
		t.Errorf("flaky = %v, want 3", list[0].Flaky)
	}
	if list[1].Flaky != nil {
		t.Errorf("flaky = %d, want nil when not recorded", *list[1].Flaky)
	}
}

// TestEndDispatchRefusesAReplayedEndOlderThanTheRowsEnd pins that a journal
// replay never overwrites newer data: an end replayed onto a row a later end
// already closed is ErrDispatchEndSuperseded and leaves the row as it is,
// while a replayed end onto an open row closes it as a live end does.
func TestEndDispatchRefusesAReplayedEndOlderThanTheRowsEnd(t *testing.T) {
	t.Parallel()
	st, projectKey, start := endBeforeStartFixture(t, "task-1-implementer", "task-2-implementer")
	ctx := context.Background()
	const newer = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	if _, err := st.EndDispatch(ctx, projectKey, "kan-1", records.DispatchEnd{
		SessionToken: "mf-end-before-start", Key: "task-1-implementer", Outcome: "completed",
		CommitSHA: newer, EndedAt: start.Add(20 * time.Minute),
	}); err != nil {
		t.Fatalf("live EndDispatch: %v", err)
	}
	_, err := st.EndDispatch(ctx, projectKey, "kan-1", records.DispatchEnd{
		SessionToken: "mf-end-before-start", Key: "task-1-implementer", Outcome: "aborted",
		CommitSHA: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", EndedAt: start.Add(10 * time.Minute), JournalledAt: time.Now().Add(-time.Minute),
	})
	if !errors.Is(err, store.ErrDispatchEndSuperseded) {
		t.Fatalf("replayed older end err = %v, want ErrDispatchEndSuperseded", err)
	}
	if _, err := st.EndDispatch(ctx, projectKey, "kan-1", records.DispatchEnd{
		SessionToken: "mf-end-before-start", Key: "task-2-implementer", Outcome: "completed",
		EndedAt: start.Add(10 * time.Minute), JournalledAt: time.Now().Add(-time.Minute),
	}); err != nil {
		t.Fatalf("replayed end onto an open row: %v", err)
	}
	rec, err := st.RunRecord(ctx, projectKey, "kan-1")
	if err != nil {
		t.Fatalf("RunRecord: %v", err)
	}
	for _, d := range rec.Dispatches {
		switch d.Key {
		case "task-1-implementer":
			if d.CommitSHA != newer || d.Outcome != "completed" {
				t.Errorf("superseded row = commit %q outcome %q, want the later end's %q completed", d.CommitSHA, d.Outcome, newer)
			}
		case "task-2-implementer":
			if d.EndedAt == nil {
				t.Errorf("open row not closed by its replayed end")
			}
		}
	}
}

// TestEndDispatchRefusesAReplayedRePointALaterLiveOneSuperseded pins that a
// journalled re-point of a closed row, replayed after a later live re-point,
// is ErrDispatchEndSuperseded: a re-point leaves ended_at where it was, so
// only the row's end-written stamp tells the later write apart.
func TestEndDispatchRefusesAReplayedRePointALaterLiveOneSuperseded(t *testing.T) {
	t.Parallel()
	st, projectKey, start := endBeforeStartFixture(t, "task-1-implementer")
	ctx := context.Background()
	const newer = "cccccccccccccccccccccccccccccccccccccccc"
	journalled := time.Now().Add(-time.Minute)
	for _, end := range []records.DispatchEnd{
		{SessionToken: "mf-end-before-start", Key: "task-1-implementer", Outcome: "completed",
			CommitSHA: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", EndedAt: start.Add(10 * time.Minute)},
		{SessionToken: "mf-end-before-start", Key: "task-1-implementer", Outcome: "completed",
			CommitSHA: newer, EndedAt: start.Add(30 * time.Minute)},
	} {
		if _, err := st.EndDispatch(ctx, projectKey, "kan-1", end); err != nil {
			t.Fatalf("live EndDispatch: %v", err)
		}
	}
	_, err := st.EndDispatch(ctx, projectKey, "kan-1", records.DispatchEnd{
		SessionToken: "mf-end-before-start", Key: "task-1-implementer", Outcome: "completed",
		CommitSHA: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", EndedAt: start.Add(20 * time.Minute), JournalledAt: journalled,
	})
	if !errors.Is(err, store.ErrDispatchEndSuperseded) {
		t.Fatalf("replayed re-point journalled %s err = %v, want ErrDispatchEndSuperseded", journalled, err)
	}
	rec, err := st.RunRecord(ctx, projectKey, "kan-1")
	if err != nil {
		t.Fatalf("RunRecord: %v", err)
	}
	if len(rec.Dispatches) != 1 || rec.Dispatches[0].CommitSHA != newer {
		t.Errorf("dispatches = %+v, want the live re-point's commit %q kept", rec.Dispatches, newer)
	}
}
