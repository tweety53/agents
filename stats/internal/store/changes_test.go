package store_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tweety53/agents/stats/internal/store"
)

func ptr[T any](v T) *T { return &v }

// jsonEqual reports whether a and b encode the same JSON value. PostgreSQL's
// JSONB type reformats whitespace and key order on storage, so a byte-exact
// comparison of round-tripped JSON is the wrong check.
func jsonEqual(t *testing.T, a, b json.RawMessage) bool {
	t.Helper()
	var va, vb any
	if err := json.Unmarshal(a, &va); err != nil {
		t.Fatalf("unmarshal %s: %v", a, err)
	}
	if err := json.Unmarshal(b, &vb); err != nil {
		t.Fatalf("unmarshal %s: %v", b, err)
	}
	return reflect.DeepEqual(va, vb)
}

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

// smoke: core — a change record round-trips every field
func TestPutChangeRoundTripsEveryField(t *testing.T) {
	t.Parallel()
	st := newTestStore(t)
	ctx := context.Background()

	want := baseChange("agents", "kan-16-flow-stats-app")
	if err := st.PutChange(ctx, want); err != nil {
		t.Fatalf("PutChange: %v", err)
	}

	got, err := st.GetChange(ctx, want.ProjectKey, want.Name)
	if err != nil {
		t.Fatalf("GetChange: %v", err)
	}

	if got.ProjectKey != want.ProjectKey {
		t.Errorf("ProjectKey = %q, want %q", got.ProjectKey, want.ProjectKey)
	}
	if got.Name != want.Name {
		t.Errorf("Name = %q, want %q", got.Name, want.Name)
	}
	if got.State != want.State {
		t.Errorf("State = %q, want %q", got.State, want.State)
	}
	if got.Branch == nil || *got.Branch != *want.Branch {
		t.Errorf("Branch = %v, want %v", got.Branch, want.Branch)
	}
	if !jsonEqual(t, got.Worktrees, want.Worktrees) {
		t.Errorf("Worktrees = %s, want %s", got.Worktrees, want.Worktrees)
	}
	if got.ArtifactURL == nil || *got.ArtifactURL != *want.ArtifactURL {
		t.Errorf("ArtifactURL = %v, want %v", got.ArtifactURL, want.ArtifactURL)
	}
	if got.JiraIssue == nil || *got.JiraIssue != *want.JiraIssue {
		t.Errorf("JiraIssue = %v, want %v", got.JiraIssue, want.JiraIssue)
	}
	if got.PlanningEffort == nil || *got.PlanningEffort != *want.PlanningEffort {
		t.Errorf("PlanningEffort = %v, want %v", got.PlanningEffort, want.PlanningEffort)
	}
	if !jsonEqual(t, got.Models, want.Models) {
		t.Errorf("Models = %s, want %s", got.Models, want.Models)
	}
	if got.ReviewPanelRoster == nil || *got.ReviewPanelRoster != *want.ReviewPanelRoster {
		t.Errorf("ReviewPanelRoster = %v, want %v", got.ReviewPanelRoster, want.ReviewPanelRoster)
	}
	if got.PRURL == nil || *got.PRURL != *want.PRURL {
		t.Errorf("PRURL = %v, want %v", got.PRURL, want.PRURL)
	}
	if !got.UpdatedAt.Equal(want.UpdatedAt) {
		t.Errorf("UpdatedAt = %v, want %v", got.UpdatedAt, want.UpdatedAt)
	}
	if got.UpdatedBy != want.UpdatedBy {
		t.Errorf("UpdatedBy = %q, want %q", got.UpdatedBy, want.UpdatedBy)
	}
}

func TestPutChangeWithdrawnRoundTrip(t *testing.T) {
	t.Parallel()
	st := newTestStore(t)
	ctx := context.Background()

	want := baseChange("agents", "withdraw-rt")
	want.State = store.StateFinished
	want.Withdrawn = true
	if err := st.PutChange(ctx, want); err != nil {
		t.Fatalf("PutChange: %v", err)
	}

	got, err := st.GetChange(ctx, want.ProjectKey, want.Name)
	if err != nil {
		t.Fatalf("GetChange: %v", err)
	}
	if !got.Withdrawn {
		t.Errorf("Withdrawn = false, want true")
	}

	plain := baseChange("agents", "withdraw-rt-plain")
	plain.State = store.StateFinished
	if err := st.PutChange(ctx, plain); err != nil {
		t.Fatalf("PutChange plain: %v", err)
	}
	gotPlain, err := st.GetChange(ctx, plain.ProjectKey, plain.Name)
	if err != nil {
		t.Fatalf("GetChange plain: %v", err)
	}
	if gotPlain.Withdrawn {
		t.Errorf("Withdrawn = true, want false")
	}
}

func TestPutChangeRefusesWithdrawnOutsideFinished(t *testing.T) {
	t.Parallel()
	st := newTestStore(t)
	ctx := context.Background()

	c := baseChange("agents", "withdraw-refused")
	c.Withdrawn = true
	err := st.PutChange(ctx, c)
	if !errors.Is(err, store.ErrInvalidState) {
		t.Fatalf("PutChange STARTED+withdrawn err = %v, want ErrInvalidState", err)
	}
	if !strings.Contains(err.Error(), "STARTED") {
		t.Errorf("refusal message %q does not name the actual state", err)
	}
	if _, getErr := st.GetChange(ctx, c.ProjectKey, c.Name); !errors.Is(getErr, store.ErrChangeNotFound) {
		t.Fatalf("GetChange after refusal err = %v, want ErrChangeNotFound", getErr)
	}
}

func TestPutChangeRefusesMonotonicViolation(t *testing.T) {
	t.Parallel()
	st := newTestStore(t)
	ctx := context.Background()

	c := baseChange("agents", "kan-16-monotonic")
	c.State = store.StateFinished
	if err := st.PutChange(ctx, c); err != nil {
		t.Fatalf("PutChange(FINISHED): %v", err)
	}

	regressed := c
	regressed.State = store.StateInProgress
	regressed.UpdatedAt = c.UpdatedAt.Add(time.Hour) // later timestamp must not matter

	err := st.PutChange(ctx, regressed)
	if !errors.Is(err, store.ErrMonotonicViolation) {
		t.Fatalf("PutChange(regressed) error = %v, want errors.Is(_, store.ErrMonotonicViolation)", err)
	}

	got, err := st.GetChange(ctx, c.ProjectKey, c.Name)
	if err != nil {
		t.Fatalf("GetChange after refused write: %v", err)
	}
	if got.State != store.StateFinished {
		t.Fatalf("stored state = %q after a refused write, want %q unchanged", got.State, store.StateFinished)
	}
}

// A withdrawn record is a dropped loop: a later STARTED write restarts it
// (pipeline-fix drop, then start under the same name), an older one stays
// refused.
func TestPutChangeRestartsAWithdrawnChange(t *testing.T) {
	t.Parallel()
	st := newTestStore(t)
	ctx := context.Background()

	c := baseChange("agents", "self-review-restart")
	c.State, c.Withdrawn = store.StateFinished, true
	if err := st.PutChange(ctx, c); err != nil {
		t.Fatalf("PutChange(withdrawn): %v", err)
	}

	restart := c
	restart.State, restart.Withdrawn = store.StateStarted, false
	restart.UpdatedAt = c.UpdatedAt.Add(-time.Hour)
	if err := st.PutChange(ctx, restart); !errors.Is(err, store.ErrMonotonicViolation) {
		t.Fatalf("an older STARTED over a withdrawn record: err = %v, want ErrMonotonicViolation", err)
	}
	restart.UpdatedAt = c.UpdatedAt.Add(time.Hour)
	if err := st.PutChange(ctx, restart); err != nil {
		t.Fatalf("a later STARTED over a withdrawn record: %v", err)
	}
	got, err := st.GetChange(ctx, c.ProjectKey, c.Name)
	if err != nil {
		t.Fatalf("GetChange: %v", err)
	}
	if got.State != store.StateStarted || got.Withdrawn {
		t.Fatalf("stored state = %q withdrawn = %v, want STARTED, false", got.State, got.Withdrawn)
	}
}

// TestPutChangeRefusesOutOfOrderWriteAtSameState is F4: design.md and the
// spec's "An out-of-order write at the same state is refused" scenario
// both require the recorded instant, not just the pipeline state, to order
// same-state writes -- a state-rank-only guard would let the
// chronologically older of two same-state writes silently overwrite the
// newer record's fields, which is exactly what task 6's journal replay (it
// applies writes that can arrive out of order) would trip over.
//
// Mutation check performed by hand: reverting PutChange's WHERE clause to
// `state_rank(changes.state) <= state_rank(EXCLUDED.state)` (state rank
// only) makes this test fail -- the older write applies and UpdatedBy
// becomes "older-writer" -- confirming the test actually exercises the new
// clause rather than passing regardless of it.
func TestPutChangeRefusesOutOfOrderWriteAtSameState(t *testing.T) {
	t.Parallel()
	st := newTestStore(t)
	ctx := context.Background()

	c := baseChange("agents", "kan-16-same-state-order")
	c.State = store.StateInProgress
	c.UpdatedAt = time.Date(2026, 8, 13, 12, 0, 0, 0, time.UTC)
	c.UpdatedBy = "newer-writer"
	if err := st.PutChange(ctx, c); err != nil {
		t.Fatalf("PutChange(newer): %v", err)
	}

	older := c
	older.UpdatedAt = c.UpdatedAt.Add(-time.Hour)
	older.UpdatedBy = "older-writer"

	err := st.PutChange(ctx, older)
	if !errors.Is(err, store.ErrMonotonicViolation) {
		t.Fatalf("PutChange(older, same state) error = %v, want errors.Is(_, store.ErrMonotonicViolation)", err)
	}

	got, err := st.GetChange(ctx, c.ProjectKey, c.Name)
	if err != nil {
		t.Fatalf("GetChange after refused write: %v", err)
	}
	if got.UpdatedBy != "newer-writer" {
		t.Fatalf("stored UpdatedBy = %q after a refused out-of-order write, want %q unchanged", got.UpdatedBy, "newer-writer")
	}
	if !got.UpdatedAt.Equal(c.UpdatedAt) {
		t.Fatalf("stored UpdatedAt = %v after a refused out-of-order write, want %v unchanged", got.UpdatedAt, c.UpdatedAt)
	}
}

// TestPutChangeRefusesIdenticalRetry pins F7's guarantee: a byte-identical
// retry of a Change already stored -- same state, same UpdatedAt -- is
// refused with ErrMonotonicViolation, not silently re-applied. The strict
// `>` on UpdatedAt in PutChange's WHERE clause (added for F4, to close the
// same-state-out-of-order defect) means an identical retry no longer
// matches EXCLUDED.updated_at > changes.updated_at and so falls to the
// same refusal path a genuinely superseded write takes.
//
// This is deliberately safe, not a regression: task 6's journal
// reconciliation retires an entry once the store has accepted *or
// explicitly refused* it, so a refused retry -- caused by a lost response
// to a write that actually landed, or by replaying an entry already
// applied -- is retired exactly as an accepted one would be. See put()'s
// doc comment in internal/api/changes.go for the fuller reconciliation
// story this test exists to keep honest: if a future change flips this
// WHERE clause's `>` to `>=` (reopening the boundary-timestamp collision
// F4 closed), this test fails on the name
// TestPutChangeRefusesIdenticalRetry, naming the exact guarantee that
// broke rather than leaving it to a comment no one re-reads.
func TestPutChangeRefusesIdenticalRetry(t *testing.T) {
	t.Parallel()
	st := newTestStore(t)
	ctx := context.Background()

	c := baseChange("agents", "kan-16-identical-retry")
	c.State = store.StateInProgress
	c.UpdatedAt = time.Date(2026, 8, 13, 12, 0, 0, 0, time.UTC)
	c.UpdatedBy = "flow-do"
	if err := st.PutChange(ctx, c); err != nil {
		t.Fatalf("PutChange(first): %v", err)
	}

	// A second, byte-identical application of c -- the shape a lost-ack
	// retry or a journal replay of an already-applied entry takes.
	err := st.PutChange(ctx, c)
	if !errors.Is(err, store.ErrMonotonicViolation) {
		t.Fatalf("PutChange(identical retry) error = %v, want errors.Is(_, store.ErrMonotonicViolation)", err)
	}

	got, err := st.GetChange(ctx, c.ProjectKey, c.Name)
	if err != nil {
		t.Fatalf("GetChange after refused retry: %v", err)
	}
	if got.UpdatedBy != c.UpdatedBy || !got.UpdatedAt.Equal(c.UpdatedAt) || got.State != c.State {
		t.Fatalf("stored record changed after a refused identical retry: got %+v, want it unchanged from the first write", got)
	}
}

// TestPutChangeAppliesInOrderWriteAtSameState is the positive counterpart
// to the refusal above: a same-state write carrying a strictly later
// UpdatedAt than the one stored must still apply -- this is not a blanket
// refusal of every same-state write, only of the backwards ones.
func TestPutChangeAppliesInOrderWriteAtSameState(t *testing.T) {
	t.Parallel()
	st := newTestStore(t)
	ctx := context.Background()

	c := baseChange("agents", "kan-16-same-state-forward")
	c.State = store.StateInProgress
	c.UpdatedAt = time.Date(2026, 8, 13, 12, 0, 0, 0, time.UTC)
	c.UpdatedBy = "first-writer"
	if err := st.PutChange(ctx, c); err != nil {
		t.Fatalf("PutChange(first): %v", err)
	}

	newer := c
	newer.UpdatedAt = c.UpdatedAt.Add(time.Hour)
	newer.UpdatedBy = "second-writer"
	if err := st.PutChange(ctx, newer); err != nil {
		t.Fatalf("PutChange(newer, same state) unexpectedly refused: %v", err)
	}

	got, err := st.GetChange(ctx, c.ProjectKey, c.Name)
	if err != nil {
		t.Fatalf("GetChange: %v", err)
	}
	if got.UpdatedBy != "second-writer" {
		t.Fatalf("stored UpdatedBy = %q, want %q", got.UpdatedBy, "second-writer")
	}
}

// TestPutChangeStrictlyLaterStateAppliesRegardlessOfInstant confirms the
// pipeline state remains the primary signal a strictly-forward write is
// judged on: an earlier UpdatedAt must not block a genuine state advance,
// only an equal-state regression in time.
func TestPutChangeStrictlyLaterStateAppliesRegardlessOfInstant(t *testing.T) {
	t.Parallel()
	st := newTestStore(t)
	ctx := context.Background()

	c := baseChange("agents", "kan-16-state-advance-old-timestamp")
	c.State = store.StateStarted
	c.UpdatedAt = time.Date(2026, 8, 13, 12, 0, 0, 0, time.UTC)
	if err := st.PutChange(ctx, c); err != nil {
		t.Fatalf("PutChange(STARTED): %v", err)
	}

	advanced := c
	advanced.State = store.StateInProgress
	advanced.UpdatedAt = c.UpdatedAt.Add(-time.Hour) // earlier instant, later state
	advanced.UpdatedBy = "advancer"
	if err := st.PutChange(ctx, advanced); err != nil {
		t.Fatalf("PutChange(IN_PROGRESS, earlier instant) unexpectedly refused: %v", err)
	}

	got, err := st.GetChange(ctx, c.ProjectKey, c.Name)
	if err != nil {
		t.Fatalf("GetChange: %v", err)
	}
	if got.State != store.StateInProgress {
		t.Fatalf("stored State = %q, want %q", got.State, store.StateInProgress)
	}
}

func TestPutChangeIsWholeObject(t *testing.T) {
	t.Parallel()
	st := newTestStore(t)
	ctx := context.Background()

	c := baseChange("agents", "kan-16-whole-object")
	if err := st.PutChange(ctx, c); err != nil {
		t.Fatalf("first PutChange: %v", err)
	}

	// A second write that omits fields the first write set (nil pointers,
	// empty JSON) must still overwrite them, because PutChange renders the
	// whole record rather than merging. The caller is responsible for
	// carrying forward fields it does not own; the store must not "help"
	// by preserving what a payload leaves out.
	overwrite := store.Change{
		ProjectKey: c.ProjectKey,
		Name:       c.Name,
		State:      store.StateInProgress,
		Worktrees:  json.RawMessage(`{}`),
		UpdatedAt:  c.UpdatedAt.Add(time.Minute),
		UpdatedBy:  "flow-finish",
	}
	if err := st.PutChange(ctx, overwrite); err != nil {
		t.Fatalf("second PutChange: %v", err)
	}

	got, err := st.GetChange(ctx, c.ProjectKey, c.Name)
	if err != nil {
		t.Fatalf("GetChange: %v", err)
	}
	if got.Branch != nil {
		t.Errorf("Branch = %v after an omitting write, want nil (whole-object write must clear it)", *got.Branch)
	}
	if got.ArtifactURL != nil {
		t.Errorf("ArtifactURL = %v after an omitting write, want nil", *got.ArtifactURL)
	}
	if got.JiraIssue != nil {
		t.Errorf("JiraIssue = %v after an omitting write, want nil", *got.JiraIssue)
	}
	if got.PRURL != nil {
		t.Errorf("PRURL = %v after an omitting write, want nil", *got.PRURL)
	}
	if got.UpdatedBy != "flow-finish" {
		t.Errorf("UpdatedBy = %q, want %q", got.UpdatedBy, "flow-finish")
	}
}

func TestListChangesFiltersByProject(t *testing.T) {
	t.Parallel()
	st := newTestStore(t)
	ctx := context.Background()

	a1 := baseChange("proj-a", "change-1")
	a2 := baseChange("proj-a", "change-2")
	b1 := baseChange("proj-b", "change-1")

	for _, c := range []store.Change{a1, a2, b1} {
		if err := st.PutChange(ctx, c); err != nil {
			t.Fatalf("PutChange(%s/%s): %v", c.ProjectKey, c.Name, err)
		}
	}

	got, err := st.ListChanges(ctx, "proj-a")
	if err != nil {
		t.Fatalf("ListChanges: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("ListChanges(proj-a) returned %d changes, want 2", len(got))
	}
	for _, c := range got {
		if c.ProjectKey != "proj-a" {
			t.Errorf("ListChanges(proj-a) returned a change from project %q", c.ProjectKey)
		}
	}
}

func TestSameNameInTwoProjectsCoexist(t *testing.T) {
	t.Parallel()
	st := newTestStore(t)
	ctx := context.Background()

	a := baseChange("proj-x", "shared-name")
	b := baseChange("proj-y", "shared-name")
	b.State = store.StateInProgress

	if err := st.PutChange(ctx, a); err != nil {
		t.Fatalf("PutChange(proj-x): %v", err)
	}
	if err := st.PutChange(ctx, b); err != nil {
		t.Fatalf("PutChange(proj-y): %v", err)
	}

	gotA, err := st.GetChange(ctx, "proj-x", "shared-name")
	if err != nil {
		t.Fatalf("GetChange(proj-x): %v", err)
	}
	gotB, err := st.GetChange(ctx, "proj-y", "shared-name")
	if err != nil {
		t.Fatalf("GetChange(proj-y): %v", err)
	}

	if gotA.State != store.StateStarted {
		t.Errorf("proj-x state = %q, want %q", gotA.State, store.StateStarted)
	}
	if gotB.State != store.StateInProgress {
		t.Errorf("proj-y state = %q, want %q", gotB.State, store.StateInProgress)
	}
}

func TestGetChangeUnknownReturnsNotFound(t *testing.T) {
	t.Parallel()
	st := newTestStore(t)
	ctx := context.Background()

	_, err := st.GetChange(ctx, "no-such-project", "no-such-change")
	if !errors.Is(err, store.ErrChangeNotFound) {
		t.Fatalf("GetChange error = %v, want errors.Is(_, store.ErrChangeNotFound)", err)
	}
}

// TestPutChangeRejectsInvalidState asserts that a state outside the three
// canonical values (STARTED, IN_PROGRESS, FINISHED) is refused with
// ErrInvalidState rather than silently persisted. Before this check, a
// first-time insert bypasses the ON CONFLICT ... WHERE guard entirely — the
// monotonic rule only fires on a conflict — so state_rank's -1 for an
// unknown value never gets a chance to refuse anything.
func TestPutChangeRejectsInvalidState(t *testing.T) {
	t.Parallel()
	st := newTestStore(t)
	ctx := context.Background()

	c := baseChange("agents", "kan-16-invalid-state")
	c.State = store.State("BOGUS_STATE")

	err := st.PutChange(ctx, c)
	if !errors.Is(err, store.ErrInvalidState) {
		t.Fatalf("PutChange(BOGUS_STATE) error = %v, want errors.Is(_, store.ErrInvalidState)", err)
	}

	if _, getErr := st.GetChange(ctx, c.ProjectKey, c.Name); !errors.Is(getErr, store.ErrChangeNotFound) {
		t.Fatalf("GetChange after a rejected write = %v, want errors.Is(_, store.ErrChangeNotFound) (nothing should have been persisted)", getErr)
	}
}

// TestPutChangeRejectsEmptyMainCheckoutPathForNewProject asserts the chosen
// resolution of F3: bootstrapping a project row for the first time requires
// a non-empty MainCheckoutPath, refused with ErrInvalidMainCheckoutPath
// rather than silently accepting an empty string that permanently poisons
// the row (main_checkout_path is NOT NULL but not checked non-empty).
func TestPutChangeRejectsEmptyMainCheckoutPathForNewProject(t *testing.T) {
	t.Parallel()
	st := newTestStore(t)
	ctx := context.Background()

	c := baseChange("brand-new-project", "kan-16-empty-checkout-path")
	c.MainCheckoutPath = ""

	err := st.PutChange(ctx, c)
	if !errors.Is(err, store.ErrInvalidMainCheckoutPath) {
		t.Fatalf("PutChange(empty MainCheckoutPath, new project) error = %v, want errors.Is(_, store.ErrInvalidMainCheckoutPath)", err)
	}

	if _, getErr := st.GetChange(ctx, c.ProjectKey, c.Name); !errors.Is(getErr, store.ErrChangeNotFound) {
		t.Fatalf("GetChange after a rejected write = %v, want errors.Is(_, store.ErrChangeNotFound) (nothing should have been persisted)", getErr)
	}
}

// TestPutChangeAllowsEmptyMainCheckoutPathForExistingProject confirms the
// empty-path guard is scoped to bootstrapping: once a project row exists, a
// write that leaves MainCheckoutPath at its zero value (because the caller
// isn't the one that owns that field) must not be refused.
func TestPutChangeAllowsEmptyMainCheckoutPathForExistingProject(t *testing.T) {
	t.Parallel()
	st := newTestStore(t)
	ctx := context.Background()

	first := baseChange("agents", "kan-16-existing-project")
	if err := st.PutChange(ctx, first); err != nil {
		t.Fatalf("first PutChange: %v", err)
	}

	second := first
	second.MainCheckoutPath = ""
	second.State = store.StateInProgress
	second.UpdatedAt = first.UpdatedAt.Add(time.Minute)
	if err := st.PutChange(ctx, second); err != nil {
		t.Fatalf("PutChange with empty MainCheckoutPath against an existing project: %v", err)
	}
}

// TestPutChangeInvalidStateIsNotConflatedWithMonotonicViolation is F5: a
// caller sending a malformed state (wrong case, typo) against a change that
// already has a stored state must get ErrInvalidState, never
// ErrMonotonicViolation — the two mean different things to the caller and
// errors.Is must be able to tell them apart.
func TestPutChangeInvalidStateIsNotConflatedWithMonotonicViolation(t *testing.T) {
	t.Parallel()
	st := newTestStore(t)
	ctx := context.Background()

	c := baseChange("agents", "kan-16-case-mismatch")
	if err := st.PutChange(ctx, c); err != nil {
		t.Fatalf("first PutChange: %v", err)
	}

	malformed := c
	malformed.State = store.State("in_progress") // wrong case
	malformed.UpdatedAt = c.UpdatedAt.Add(time.Minute)

	err := st.PutChange(ctx, malformed)
	if !errors.Is(err, store.ErrInvalidState) {
		t.Errorf("PutChange(wrong-case state) error = %v, want errors.Is(_, store.ErrInvalidState)", err)
	}
	if errors.Is(err, store.ErrMonotonicViolation) {
		t.Errorf("PutChange(wrong-case state) error = %v, must not also satisfy errors.Is(_, store.ErrMonotonicViolation)", err)
	}
}

// TestConcurrentPutChangeBootstrapsNewProjectWithoutRace is F9: several
// goroutines call PutChange for the same brand-new project key at once,
// each with a distinct change name and a valid MainCheckoutPath. A
// check-then-insert bootstrap (SELECT EXISTS, then a conditional INSERT)
// lets every goroutine observe "absent" before any of them commits, so all
// but one INSERT the same project_key and the losers get a bare
// unique-violation instead of a successful write. The bootstrap must be a
// single atomic statement so every concurrent first-writer either succeeds
// outright or defers cleanly to whichever writer actually created the row.
func TestConcurrentPutChangeBootstrapsNewProjectWithoutRace(t *testing.T) {
	t.Parallel()
	st := newTestStore(t)

	const writers = 5
	projectKey := fmt.Sprintf("brand-new-concurrent-%d", time.Now().UnixNano())

	var wg sync.WaitGroup
	errs := make([]error, writers)

	for i := range writers {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()

			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()

			c := baseChange(projectKey, fmt.Sprintf("change-%d", i))
			errs[i] = st.PutChange(ctx, c)
		}(i)
	}
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Errorf("writer %d: PutChange: %v", i, err)
		}
	}

	ctx := context.Background()
	got, err := st.ListChanges(ctx, projectKey)
	if err != nil {
		t.Fatalf("ListChanges: %v", err)
	}
	if len(got) != writers {
		t.Fatalf("ListChanges(%s) returned %d changes, want %d (one per concurrent writer)", projectKey, len(got), writers)
	}
}

// --- ProjectKeysByDisplayName -------------------------------------------
//
// ProjectKeysByDisplayName is the server-side twin of
// stats/web/src/lib/projectLabel.ts: it derives a display name from
// project_key in SQL by trimming the same documented suffix -- a trailing
// "-" plus exactly eight lowercase hex characters -- so the two sides
// agree on what a key "displays as" by construction rather than by
// comment. These tests seed real project rows through PutChange (the only
// way a project row is created) and read them back by display name.

func TestProjectKeysByDisplayNameReturnsBothKeysForSharedDisplayName(t *testing.T) {
	t.Parallel()
	st := newTestStore(t)
	ctx := context.Background()

	base := fmt.Sprintf("proj-shared-%d", time.Now().UnixNano())
	keyA := base + "-a740d89c"
	keyB := base + "-7c1f238a"

	if err := st.PutChange(ctx, baseChange(keyA, "kan-1")); err != nil {
		t.Fatalf("PutChange %s: %v", keyA, err)
	}
	if err := st.PutChange(ctx, baseChange(keyB, "kan-1")); err != nil {
		t.Fatalf("PutChange %s: %v", keyB, err)
	}

	got, err := st.ProjectKeysByDisplayName(ctx, base)
	if err != nil {
		t.Fatalf("ProjectKeysByDisplayName(%s): %v", base, err)
	}
	sort.Strings(got)
	want := []string{keyA, keyB}
	sort.Strings(want)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ProjectKeysByDisplayName(%s) = %v, want %v", base, got, want)
	}
}

func TestProjectKeysByDisplayNameReturnsOneKeyForUniqueDisplayName(t *testing.T) {
	t.Parallel()
	st := newTestStore(t)
	ctx := context.Background()

	base := fmt.Sprintf("proj-unique-%d", time.Now().UnixNano())
	key := base + "-a740d89c"

	if err := st.PutChange(ctx, baseChange(key, "kan-1")); err != nil {
		t.Fatalf("PutChange %s: %v", key, err)
	}

	got, err := st.ProjectKeysByDisplayName(ctx, base)
	if err != nil {
		t.Fatalf("ProjectKeysByDisplayName(%s): %v", base, err)
	}
	want := []string{key}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ProjectKeysByDisplayName(%s) = %v, want %v", base, got, want)
	}
}

func TestProjectKeysByDisplayNameReturnsNoneForUnknownName(t *testing.T) {
	t.Parallel()
	st := newTestStore(t)
	ctx := context.Background()

	base := fmt.Sprintf("proj-unknown-%d", time.Now().UnixNano())

	got, err := st.ProjectKeysByDisplayName(ctx, base)
	if err != nil {
		t.Fatalf("ProjectKeysByDisplayName(%s): %v", base, err)
	}
	if len(got) != 0 {
		t.Fatalf("ProjectKeysByDisplayName(%s) = %v, want none", base, got)
	}
}

// TestPutChangeRefusesMalformedMergeBase covers the store half of the
// merge-base value constraint. The CLI already refuses these four shapes
// before the store is touched, so for a live write this refusal is
// unreachable; it exists for the one path that bypasses the CLI entirely
// -- internal/reconcile replaying a hand-edited fallback file, which the
// change record contract (skills/flow-contracts/core.md) already
// names as a real case.
//
// The four cases are the shapes a merge base is not: a worktree path
// written into the merge-base position (the value KAN-265 recorded and
// could not correct), a short sha, an uppercase sha, and an empty string.
// The refusal must name both the repo root and the rejected value, since
// a change spanning several repositories gives the reader nothing to act
// on otherwise, and it must leave nothing behind: the check runs before
// the transaction opens, so there is no partial write to roll back.
func TestPutChangeRefusesMalformedMergeBase(t *testing.T) {
	t.Parallel()
	st := newTestStore(t)
	ctx := context.Background()

	for name, value := range map[string]string{
		"worktree path": "/Users/x/Projects/agents-worktrees/kan-265",
		"short sha":     "0123456",
		"uppercase sha": "0123456789ABCDEF0123456789ABCDEF01234567",
		"empty string":  "",
	} {
		t.Run(name, func(t *testing.T) {
			c := baseChange("agents", "kan-284-malformed-"+strings.ReplaceAll(name, " ", "-"))
			c.Repos = []store.Repo{
				{RepoRoot: "/repo-ok", MergeBase: ptr("0123456789abcdef0123456789abcdef01234567")},
				{RepoRoot: "/repo-bad", MergeBase: ptr(value)},
			}

			err := st.PutChange(ctx, c)
			if !errors.Is(err, store.ErrInvalidMergeBase) {
				t.Fatalf("PutChange(merge base %q) error = %v, want errors.Is(_, store.ErrInvalidMergeBase)", value, err)
			}
			if !strings.Contains(err.Error(), "/repo-bad") {
				t.Errorf("refusal does not name the offending repo root: %v", err)
			}
			// Quoted, so the empty string is legible as a rejected value
			// rather than invisible in the middle of the sentence.
			if !strings.Contains(err.Error(), strconv.Quote(value)) {
				t.Errorf("refusal does not name the rejected value %q: %v", value, err)
			}

			if _, getErr := st.GetChange(ctx, c.ProjectKey, c.Name); !errors.Is(getErr, store.ErrChangeNotFound) {
				t.Fatalf("GetChange after a refused write = %v, want errors.Is(_, store.ErrChangeNotFound) (the check runs before the transaction opens, so nothing should have been persisted)", getErr)
			}
		})
	}
}

// TestPutChangeMergeBaseErrorIsDistinctFromInvalidState is the merge-base
// twin of TestPutChangeInvalidStateIsNotConflatedWithMonotonicViolation:
// a caller must be able to tell a malformed value apart from a malformed
// state and from a correct backwards-write refusal, because the three ask
// for three different responses.
//
// The second write below would be refused as a monotonic violation on its
// own -- same state, an earlier instant than the stored record -- so it
// also pins the order: the value check runs before the transaction opens,
// and reports the caller's content fault rather than the ordering one it
// never got far enough to hit.
func TestPutChangeMergeBaseErrorIsDistinctFromInvalidState(t *testing.T) {
	t.Parallel()
	st := newTestStore(t)
	ctx := context.Background()

	first := baseChange("agents", "kan-284-distinct-errors")
	if err := st.PutChange(ctx, first); err != nil {
		t.Fatalf("first PutChange: %v", err)
	}

	malformed := first
	malformed.UpdatedAt = first.UpdatedAt.Add(-time.Minute)
	malformed.Repos = []store.Repo{{RepoRoot: "/repo-a", MergeBase: ptr("not-a-sha")}}

	err := st.PutChange(ctx, malformed)
	if !errors.Is(err, store.ErrInvalidMergeBase) {
		t.Fatalf("PutChange(malformed merge base) error = %v, want errors.Is(_, store.ErrInvalidMergeBase)", err)
	}
	if errors.Is(err, store.ErrInvalidState) {
		t.Errorf("PutChange(malformed merge base) error = %v, must not also satisfy errors.Is(_, store.ErrInvalidState)", err)
	}
	if errors.Is(err, store.ErrMonotonicViolation) {
		t.Errorf("PutChange(malformed merge base) error = %v, must not also satisfy errors.Is(_, store.ErrMonotonicViolation)", err)
	}

	got, err := st.GetChange(ctx, first.ProjectKey, first.Name)
	if err != nil {
		t.Fatalf("GetChange: %v", err)
	}
	if !got.UpdatedAt.Equal(first.UpdatedAt) {
		t.Errorf("stored UpdatedAt = %v, want %v (the refused write must have changed nothing)", got.UpdatedAt, first.UpdatedAt)
	}
}

func TestPutChangeBackfillsPlanSessionsByJiraIssue(t *testing.T) {
	t.Parallel()
	st := newTestStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-backfill-%d", time.Now().UnixNano())

	plan, err := st.BeginStage(ctx, store.BeginStageInput{
		ProjectKey: projectKey, MainCheckoutPath: "/tmp/" + projectKey, JiraKey: "KAN-902",
		Harness: "claude-code", SessionToken: ptr("fp-backfill-1"),
		Command: "/flow-plan", Stage: "plan.session", StartedAt: time.Now().UTC(),
	})
	if err != nil {
		t.Fatalf("BeginStage plan: %v", err)
	}

	c := baseChange(projectKey, "kan-902-the-slug")
	c.JiraIssue = ptr("KAN-902")
	if err := st.PutChange(ctx, c); err != nil {
		t.Fatalf("PutChange: %v", err)
	}
	got, err := st.GetChange(ctx, projectKey, "kan-902-the-slug")
	if err != nil {
		t.Fatalf("GetChange: %v", err)
	}

	runs, _, err := st.QueryStageRuns(ctx, store.Query{
		Filters: []store.Filter{{Field: "name", Op: store.OpEq, Value: "kan-902-the-slug"}},
		Limit:   store.NoLimit,
	})
	if err != nil {
		t.Fatalf("QueryStageRuns: %v", err)
	}
	if len(runs) != 1 || runs[0].ID != plan.ID {
		t.Fatalf("runs for the new change = %+v, want the plan row %d", runs, plan.ID)
	}
	_ = got

	// A later plan session against an existing change attaches at insert.
	late, err := st.BeginStage(ctx, store.BeginStageInput{
		ProjectKey: projectKey, JiraKey: "KAN-902", Harness: "claude-code",
		SessionToken: ptr("fp-backfill-2"), Command: "/flow-plan", Stage: "plan.session",
		StartedAt: time.Now().UTC(),
	})
	if err != nil {
		t.Fatalf("late BeginStage plan: %v", err)
	}
	if late.ChangeID == 0 {
		t.Error("late plan session ChangeID = 0, want the existing change's id")
	}
}

func TestFindChangesByNameReturnsAllProjects(t *testing.T) {
	t.Parallel()
	st := newTestStore(t)
	ctx := context.Background()

	a := baseChange("proj-a", "shared-name")
	b := baseChange("proj-b", "shared-name")
	other := baseChange("proj-a", "other-name")
	for _, c := range []store.Change{a, b, other} {
		if err := st.PutChange(ctx, c); err != nil {
			t.Fatalf("PutChange(%s/%s): %v", c.ProjectKey, c.Name, err)
		}
	}

	got, err := st.FindChangesByName(ctx, "shared-name")
	if err != nil {
		t.Fatalf("FindChangesByName: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("FindChangesByName(shared-name) returned %d changes, want 2", len(got))
	}
	seen := map[string]bool{}
	for _, c := range got {
		if c.Name != "shared-name" {
			t.Errorf("FindChangesByName returned change named %q", c.Name)
		}
		seen[c.ProjectKey] = true
	}
	if !seen["proj-a"] || !seen["proj-b"] {
		t.Errorf("FindChangesByName missing a project: seen=%v", seen)
	}
}

func TestFindChangesByNameUnknownIsEmpty(t *testing.T) {
	t.Parallel()
	st := newTestStore(t)
	got, err := st.FindChangesByName(context.Background(), "no-such-change")
	if err != nil {
		t.Fatalf("FindChangesByName: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("FindChangesByName(unknown) returned %d changes, want 0", len(got))
	}
}

// TestListChangeHeadsOpenAndPrefix pins the CLI's lean enumeration: with no
// prefix only the project's open changes come back (FINISHED history is the
// web board's, never `state list`'s); with a prefix every change named it or
// "<prefix>-...", FINISHED included, and nothing that merely shares its
// leading characters.
func TestListChangeHeadsOpenAndPrefix(t *testing.T) {
	t.Parallel()
	st := newTestStore(t)
	ctx := context.Background()

	open := baseChange("proj-a", "kan-1-open")
	done := baseChange("proj-a", "kan-1-done")
	done.State = store.StateFinished
	longer := baseChange("proj-a", "kan-10-other")
	elsewhere := baseChange("proj-b", "kan-1-elsewhere")
	for _, c := range []store.Change{open, done, longer, elsewhere} {
		if err := st.PutChange(ctx, c); err != nil {
			t.Fatalf("PutChange(%s/%s): %v", c.ProjectKey, c.Name, err)
		}
	}

	names := func(heads []store.ChangeHead) []string {
		out := make([]string, len(heads))
		for i, h := range heads {
			out[i] = h.Name + ":" + string(h.State)
		}
		sort.Strings(out)
		return out
	}

	openHeads, err := st.ListChangeHeads(ctx, "proj-a", "")
	if err != nil {
		t.Fatalf("ListChangeHeads(open): %v", err)
	}
	if got, want := names(openHeads), []string{"kan-1-open:STARTED", "kan-10-other:STARTED"}; !reflect.DeepEqual(got, want) {
		t.Errorf("open heads = %v, want %v", got, want)
	}

	prefixed, err := st.ListChangeHeads(ctx, "proj-a", "kan-1")
	if err != nil {
		t.Fatalf("ListChangeHeads(prefix): %v", err)
	}
	if got, want := names(prefixed), []string{"kan-1-done:FINISHED", "kan-1-open:STARTED"}; !reflect.DeepEqual(got, want) {
		t.Errorf("prefixed heads = %v, want %v", got, want)
	}
}

// TestFinishedAtByChange pins decision finish-instant-store-lookup: only a
// FINISHED change -- withdrawn or not -- has a finish instant, its
// updated_at, and an id no change has is simply absent.
func TestFinishedAtByChange(t *testing.T) {
	t.Parallel()
	st := newTestStore(t)
	ctx := context.Background()

	finishedAt := time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC)
	withdrawnAt := time.Date(2026, 10, 2, 9, 0, 0, 0, time.UTC)
	changeID := func(name string, state store.State, withdrawn bool, at time.Time) int64 {
		t.Helper()
		c := baseChange("agents", name)
		c.State, c.Withdrawn, c.UpdatedAt = state, withdrawn, at
		if err := st.PutChange(ctx, c); err != nil {
			t.Fatalf("PutChange %s: %v", name, err)
		}
		run, err := st.BeginStage(ctx, store.BeginStageInput{
			ProjectKey: "agents", ChangeName: name, Harness: "claude-code",
			Command: "/flow", Stage: "do.tests", StartedAt: at.Add(-time.Hour),
		})
		if err != nil {
			t.Fatalf("BeginStage %s: %v", name, err)
		}
		return run.ChangeID
	}
	a := changeID("kan-finished", store.StateFinished, false, finishedAt)
	b := changeID("kan-open", store.StateInProgress, false, finishedAt)
	c := changeID("kan-withdrawn", store.StateFinished, true, withdrawnAt)

	got, err := st.FinishedAtByChange(ctx, []int64{a, b, c, 0})
	if err != nil {
		t.Fatalf("FinishedAtByChange: %v", err)
	}
	if len(got) != 2 || !got[a].Equal(finishedAt) || !got[c].Equal(withdrawnAt) {
		t.Errorf("FinishedAtByChange = %v, want {%d: %v, %d: %v}", got, a, finishedAt, c, withdrawnAt)
	}

	empty, err := st.FinishedAtByChange(ctx, nil)
	if err != nil || len(empty) != 0 {
		t.Errorf("FinishedAtByChange(nil) = %v, %v, want an empty map", empty, err)
	}
}

// TestFinishedAtByChangeIsTheLatestOfStateAndRuns pins decision
// finish-instant-latest-of-state-and-runs: a change that writes FINISHED
// before its last marks (/flow-fast writes it at kickoff) is bounded at its
// last stage run's end, a still-open last run counts its start, and a change
// whose state write follows every run keeps updated_at.
func TestFinishedAtByChangeIsTheLatestOfStateAndRuns(t *testing.T) {
	t.Parallel()
	st := newTestStore(t)
	ctx := context.Background()

	stateAt := time.Date(2026, 10, 26, 11, 54, 19, 0, time.UTC)
	put := func(name string) {
		t.Helper()
		c := baseChange("agents", name)
		c.State, c.UpdatedAt = store.StateFinished, stateAt
		if err := st.PutChange(ctx, c); err != nil {
			t.Fatalf("PutChange %s: %v", name, err)
		}
	}
	begin := func(name, stage string, at time.Time) store.StageRun {
		t.Helper()
		run, err := st.BeginStage(ctx, store.BeginStageInput{
			ProjectKey: "agents", ChangeName: name, Harness: "claude-code",
			Command: "/flow-fast", Stage: stage, StartedAt: at,
		})
		if err != nil {
			t.Fatalf("BeginStage %s %s: %v", name, stage, err)
		}
		return run
	}

	// Runs begun after the state write and ended later still.
	put("kan-late-runs")
	begin("kan-late-runs", "flow.design", stateAt.Add(-time.Minute))
	early := begin("kan-late-runs", "flow.implement", stateAt.Add(5*time.Minute))
	lastEnd := stateAt.Add(20 * time.Minute)
	if err := st.EndStage(ctx, early.ID, lastEnd, "ok"); err != nil {
		t.Fatalf("EndStage: %v", err)
	}

	// Every run ends before the state write.
	put("kan-state-last")
	before := begin("kan-state-last", "flow.design", stateAt.Add(-time.Hour))
	if err := st.EndStage(ctx, before.ID, stateAt.Add(-30*time.Minute), "ok"); err != nil {
		t.Fatalf("EndStage: %v", err)
	}

	// The last run is still open and began after the state write.
	put("kan-open-run")
	openStart := stateAt.Add(10 * time.Minute)
	open := begin("kan-open-run", "flow.design", openStart)

	// A finished change with no stage run at all keeps its state write.
	put("kan-no-runs")
	var noRuns int64
	if err := store.PoolOf(st).QueryRow(ctx, `SELECT id FROM changes WHERE name = 'kan-no-runs'`).Scan(&noRuns); err != nil {
		t.Fatalf("lookup kan-no-runs: %v", err)
	}

	got, err := st.FinishedAtByChange(ctx, []int64{early.ChangeID, before.ChangeID, open.ChangeID, noRuns})
	if err != nil {
		t.Fatalf("FinishedAtByChange: %v", err)
	}
	want := map[int64]time.Time{early.ChangeID: lastEnd, before.ChangeID: stateAt, open.ChangeID: openStart, noRuns: stateAt}
	if len(got) != len(want) {
		t.Fatalf("FinishedAtByChange = %v, want %v", got, want)
	}
	for id, w := range want {
		if !got[id].Equal(w) {
			t.Errorf("FinishedAtByChange[%d] = %v, want %v", id, got[id], w)
		}
	}
}
