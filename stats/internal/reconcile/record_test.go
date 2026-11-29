package reconcile_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tweety53/agents/stats/internal/api"
	"github.com/tweety53/agents/stats/internal/fallback"
	"github.com/tweety53/agents/stats/internal/reconcile"
	"github.com/tweety53/agents/stats/internal/records"
	"github.com/tweety53/agents/stats/internal/store"
)

// nopRecordStore satisfies api.RecordStore with nothing but errors -- for
// the tests that exercise the state or stage journal only and never touch a
// record write, now that reconcile.New requires a record store alongside
// the other two stores. Mirrors nopStageStore, which exists for the
// identical reason on the stage side.
type nopRecordStore struct{}

var errRecordStoreNotExercised = errors.New("nopRecordStore: record writes are not exercised by this test")

func (nopRecordStore) RecordDispatch(context.Context, string, string, records.Dispatch) (records.Dispatch, error) {
	return records.Dispatch{}, errRecordStoreNotExercised
}

func (nopRecordStore) EndDispatch(context.Context, string, string, records.DispatchEnd) (records.Dispatch, error) {
	return records.Dispatch{}, errRecordStoreNotExercised
}

func (nopRecordStore) UpsertFinding(context.Context, string, string, records.Finding) (records.Finding, bool, error) {
	return records.Finding{}, false, errRecordStoreNotExercised
}

func (nopRecordStore) SetFindingStatus(context.Context, string, string, string, string, string) error {
	return errRecordStoreNotExercised
}

func (nopRecordStore) RunRecord(context.Context, string, string) (records.Run, error) {
	return records.Run{}, errRecordStoreNotExercised
}

func (nopRecordStore) RecordVerdict(context.Context, string, string, records.Verdict) (records.Verdict, error) {
	return records.Verdict{}, errRecordStoreNotExercised
}

func (nopRecordStore) FlagVerdictFalsePositive(context.Context, string, string, records.VerdictFlag) (records.Verdict, error) {
	return records.Verdict{}, errRecordStoreNotExercised
}

func (nopRecordStore) ListVerdicts(context.Context, string, string, bool) ([]records.Verdict, error) {
	return nil, errRecordStoreNotExercised
}

func (nopRecordStore) RecordIncident(context.Context, string, records.Incident) (records.Incident, error) {
	return records.Incident{}, errRecordStoreNotExercised
}

func (nopRecordStore) ListFindingPatterns(context.Context, string) ([]records.FindingPatternSummary, error) {
	return nil, errRecordStoreNotExercised
}

func (nopRecordStore) ListFindingPatternOccurrences(context.Context, string, string) ([]records.FindingPatternOccurrence, error) {
	return nil, errRecordStoreNotExercised
}

func (nopRecordStore) ListIncidents(context.Context, string) ([]records.Incident, error) {
	return nil, errRecordStoreNotExercised
}

func (nopRecordStore) RecordSubstitution(context.Context, string, string, records.Substitution) (records.Substitution, error) {
	return records.Substitution{}, errRecordStoreNotExercised
}

func (nopRecordStore) ListSubstitutions(context.Context, string, string, string) ([]records.Substitution, error) {
	return nil, errRecordStoreNotExercised
}

func (nopRecordStore) RecordVerifyRun(context.Context, string, string, records.VerifyRun) (records.VerifyRun, error) {
	return records.VerifyRun{}, errRecordStoreNotExercised
}

func (nopRecordStore) RetimeDispatch(context.Context, string, string, records.DispatchRetime) (records.Dispatch, error) {
	return records.Dispatch{}, errRecordStoreNotExercised
}

func (nopRecordStore) ListVerifyRuns(context.Context, string, string) ([]records.VerifyRun, error) {
	return nil, errRecordStoreNotExercised
}

func (nopRecordStore) AddHazard(context.Context, string, records.Hazard) (records.Hazard, error) {
	return records.Hazard{}, errRecordStoreNotExercised
}

func (nopRecordStore) ListHazards(context.Context, string, string, bool) ([]records.Hazard, error) {
	return nil, errRecordStoreNotExercised
}

func (nopRecordStore) RetireHazard(context.Context, string, string) (records.Hazard, error) {
	return records.Hazard{}, errRecordStoreNotExercised
}

func (nopRecordStore) RecordSelfReviewFinding(context.Context, string, records.SelfReviewFinding) (records.SelfReviewFinding, error) {
	return records.SelfReviewFinding{}, errRecordStoreNotExercised
}

func (nopRecordStore) ListSelfReviewFindings(context.Context, string, string) ([]records.SelfReviewFinding, error) {
	return nil, errRecordStoreNotExercised
}

func (nopRecordStore) InsertSuiteRun(context.Context, string, records.SuiteRun) (records.SuiteRun, error) {
	return records.SuiteRun{}, errRecordStoreNotExercised
}

func (nopRecordStore) ListSuiteRuns(context.Context, string, string, int) ([]records.SuiteRun, error) {
	return nil, errRecordStoreNotExercised
}

func (nopRecordStore) LatestSuiteRunTests(context.Context, string, string, int) (*records.SuiteRun, error) {
	return nil, errRecordStoreNotExercised
}

// RecordSpecRun and ListSpecLastRuns are here for the same reason
// ListSuiteRuns is: api.RecordStore gained the spec last-run pair (KAN-418)
// and every implementer must keep compiling -- the replay path never
// exercises them.
func (nopRecordStore) RecordSpecRun(context.Context, string, string, time.Time) (records.SpecLastRun, error) {
	return records.SpecLastRun{}, errRecordStoreNotExercised
}

func (nopRecordStore) ListSpecLastRuns(context.Context, string, []string) ([]records.SpecLastRun, error) {
	return nil, errRecordStoreNotExercised
}

func (nopRecordStore) RecordTaskCount(context.Context, string, string, records.TaskCount) (records.TaskCount, error) {
	return records.TaskCount{}, errRecordStoreNotExercised
}

func (nopRecordStore) ListTaskCounts(context.Context, string, string) ([]records.TaskCount, error) {
	return nil, errRecordStoreNotExercised
}

func (nopRecordStore) RecordDecision(context.Context, string, string, records.Decision) (records.Decision, bool, error) {
	return records.Decision{}, false, errRecordStoreNotExercised
}

func (nopRecordStore) RecordChangeSummary(context.Context, string, string, string) (records.ChangeSummary, bool, error) {
	return records.ChangeSummary{}, false, errRecordStoreNotExercised
}

func (nopRecordStore) ChangeSummary(context.Context, string, string) (records.ChangeSummary, error) {
	return records.ChangeSummary{}, errRecordStoreNotExercised
}

func (nopRecordStore) StageCompleted(context.Context, string, string, string) (bool, error) {
	return false, errRecordStoreNotExercised
}

func (nopRecordStore) ListDecisions(context.Context, string, string) ([]records.Decision, error) {
	return nil, errRecordStoreNotExercised
}

func (nopRecordStore) RecordPass(context.Context, string, string, records.Pass) (records.Pass, error) {
	return records.Pass{}, errRecordStoreNotExercised
}

func (nopRecordStore) RecordMutation(context.Context, string, string, records.Mutation) (records.Mutation, error) {
	return records.Mutation{}, errRecordStoreNotExercised
}

func (nopRecordStore) ProjectRoots(context.Context) ([]store.ProjectRoot, error) {
	return nil, errRecordStoreNotExercised
}

var _ api.RecordStore = nopRecordStore{}

// InsertSuiteRun records a replayed suite run (kan-1040: a run the store
// could not take is journalled); ListSuiteRuns is never exercised by replay.
func (f *fakeRecordStore) InsertSuiteRun(_ context.Context, projectKey string, in records.SuiteRun) (records.SuiteRun, error) {
	f.mu.Lock()
	f.suiteRuns = append(f.suiteRuns, in)
	f.mu.Unlock()
	f.record(fmt.Sprintf("suite %s suite=%s exit=%d", projectKey, in.Suite, in.ExitCode))
	return in, nil
}

func (f *fakeRecordStore) ListSuiteRuns(context.Context, string, string, int) ([]records.SuiteRun, error) {
	return nil, errRecordStoreNotExercised
}

func (f *fakeRecordStore) LatestSuiteRunTests(context.Context, string, string, int) (*records.SuiteRun, error) {
	return nil, errRecordStoreNotExercised
}

// RecordSpecRun and ListSpecLastRuns are here for the same reason
// ListSuiteRuns is: api.RecordStore gained the spec last-run pair (KAN-418)
// and every implementer must keep compiling -- the replay path never
// exercises them.
func (f *fakeRecordStore) RecordSpecRun(context.Context, string, string, time.Time) (records.SpecLastRun, error) {
	return records.SpecLastRun{}, errRecordStoreNotExercised
}

func (f *fakeRecordStore) ListSpecLastRuns(context.Context, string, []string) ([]records.SpecLastRun, error) {
	return nil, errRecordStoreNotExercised
}

func (f *fakeRecordStore) RecordTaskCount(context.Context, string, string, records.TaskCount) (records.TaskCount, error) {
	return records.TaskCount{}, errRecordStoreNotExercised
}

func (f *fakeRecordStore) ListTaskCounts(context.Context, string, string) ([]records.TaskCount, error) {
	return nil, errRecordStoreNotExercised
}

// recordJournalPath mirrors cmd/flow/record.go's own recordJournalPath
// (the state journal path with ".record" appended) -- reproduced here
// rather than imported, for the same reason stageJournalPath is: record.go
// lives in a main package, and nothing may import one. See reconcile.go's
// recordJournalBody doc comment for the boundary this crosses and why it
// is a literal convention rather than a shared constant.
func recordJournalPath(root, project, name string) string {
	return journalPath(root, project, name) + ".record"
}

// recordEnvelope is cmd/flow/record.go's own recordJournalBody shape,
// reproduced here for the same reason recordJournalPath is: no import
// across the main-package boundary.
type recordEnvelope struct {
	Kind    string `json:"kind"`
	Request any    `json:"request"`
}

// recordStatusRequest is cmd/flow/record.go's own recordStatusRequest:
// the ref the wire PATCH carries in its URL, alongside the status its body
// carries, so a journalled status write is replayable from what it holds
// rather than from a route this test would have to encode a second time.
type recordStatusRequest struct {
	Ref      string `json:"ref"`
	Status   string `json:"status"`
	Category string `json:"category,omitempty"`
}

// appendRecordWrite journals kind/req exactly as cmd/flow/record.go's
// journalRecordWrite does -- the same envelope, the same
// fallback.AppendJournalEntry call, at the same suffixed path -- so a test
// using this exercises reconcile's real decoder against the real shape the
// CLI writes, not a hand-simplified stand-in for it. req is a
// records.Dispatch, a records.Finding or a recordStatusRequest, which is
// the actual shared contract between the two sides; only the envelope and
// the path suffix are duplicated conventions.
func appendRecordWrite(t *testing.T, root, project, name, kind string, req any) {
	t.Helper()
	body, err := json.Marshal(recordEnvelope{Kind: kind, Request: req})
	if err != nil {
		t.Fatalf("marshal record journal body: %v", err)
	}
	if err := fallback.AppendJournalEntry(recordJournalPath(root, project, name), project, name, body, time.Now()); err != nil {
		t.Fatalf("append record journal entry: %v", err)
	}
}

func pendingRecordCount(t *testing.T, root, project, name string) int {
	t.Helper()
	entries, err := fallback.ReadJournalEntries(recordJournalPath(root, project, name))
	if err != nil {
		t.Fatalf("read record journal entries: %v", err)
	}
	return len(entries)
}

// fakeRecordStore is an in-memory api.RecordStore that appends one
// short description per call, in the order the calls arrive. File order is
// the whole point of a replay -- a dispatch's seq is allocated in the order
// the store sees it, and a status write that overtook the finding it
// updates would be refused -- so the assertion these tests make is on the
// sequence, not on a set.
//
// It is in-memory rather than a real store because these tests are about
// replay's own mechanics: which files are walked, which entries decode,
// which outcomes retire. internal/store's own tests already cover what each
// of these three methods does against a real PostgreSQL.
type fakeRecordStore struct {
	mu              sync.Mutex
	applied         []string
	lastDispatch    *records.Dispatch
	lastDispatchEnd *records.DispatchEnd
	suiteRuns       []records.SuiteRun
}

var _ api.RecordStore = (*fakeRecordStore)(nil)

func (f *fakeRecordStore) record(desc string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.applied = append(f.applied, desc)
}

func (f *fakeRecordStore) RecordDispatch(_ context.Context, projectKey, change string, in records.Dispatch) (records.Dispatch, error) {
	f.mu.Lock()
	d := in
	f.lastDispatch = &d
	f.mu.Unlock()
	f.record(fmt.Sprintf("dispatch %s/%s task=%s role=%s model=%s", projectKey, change, in.TaskID, in.Role, in.Model))
	return in, nil
}

func (f *fakeRecordStore) EndDispatch(_ context.Context, projectKey, change string, in records.DispatchEnd) (records.Dispatch, error) {
	f.mu.Lock()
	e := in
	f.lastDispatchEnd = &e
	f.mu.Unlock()
	f.record(fmt.Sprintf("dispatch-end %s/%s key=%s commit=%s outcome=%s", projectKey, change, in.Key, in.CommitSHA, in.Outcome))
	return records.Dispatch{Key: in.Key, CommitSHA: in.CommitSHA, Outcome: in.Outcome, EndedAt: &in.EndedAt}, nil
}

// lastDispatchRow and lastDispatchEndRow hand a test the row the fake last
// accepted, so a stamp the Apply layer wrote can be asserted on the replay
// path the way the live route's tests assert theirs.
func (f *fakeRecordStore) lastDispatchRow() *records.Dispatch {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.lastDispatch
}

func (f *fakeRecordStore) lastDispatchEndRow() *records.DispatchEnd {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.lastDispatchEnd
}

func (f *fakeRecordStore) UpsertFinding(_ context.Context, projectKey, change string, in records.Finding) (records.Finding, bool, error) {
	f.record(fmt.Sprintf("finding %s/%s ref=%s status=%s", projectKey, change, in.Ref, in.Status))
	return in, true, nil
}

func (f *fakeRecordStore) RunRecord(context.Context, string, string) (records.Run, error) {
	return records.Run{}, errRecordStoreNotExercised
}

func (f *fakeRecordStore) ChangeSummary(context.Context, string, string) (records.ChangeSummary, error) {
	return records.ChangeSummary{}, errRecordStoreNotExercised
}

func (f *fakeRecordStore) StageCompleted(context.Context, string, string, string) (bool, error) {
	return false, errRecordStoreNotExercised
}

func (f *fakeRecordStore) RecordVerdict(_ context.Context, projectKey, change string, in records.Verdict) (records.Verdict, error) {
	f.record(fmt.Sprintf("verdict %s/%s guard=%s worktree=%s verdict=%q", projectKey, change, in.Guard, in.Worktree, in.Verdict))
	return in, nil
}

func (f *fakeRecordStore) FlagVerdictFalsePositive(_ context.Context, projectKey, change string, in records.VerdictFlag) (records.Verdict, error) {
	f.record(fmt.Sprintf("verdict-false-positive %s/%s guard=%s reason=%q", projectKey, change, in.Guard, in.Reason))
	return records.Verdict{Guard: in.Guard, FalsePositiveReason: in.Reason}, nil
}

func (f *fakeRecordStore) ListVerdicts(context.Context, string, string, bool) ([]records.Verdict, error) {
	return nil, errRecordStoreNotExercised
}

func (f *fakeRecordStore) RecordIncident(_ context.Context, projectKey string, in records.Incident) (records.Incident, error) {
	f.record(fmt.Sprintf("incident %s guard=%s minutesLost=%d", projectKey, in.Guard, in.MinutesLost))
	return in, nil
}

func (f *fakeRecordStore) ListFindingPatterns(context.Context, string) ([]records.FindingPatternSummary, error) {
	return nil, errRecordStoreNotExercised
}

func (f *fakeRecordStore) ListFindingPatternOccurrences(context.Context, string, string) ([]records.FindingPatternOccurrence, error) {
	return nil, errRecordStoreNotExercised
}

func (f *fakeRecordStore) ListIncidents(context.Context, string) ([]records.Incident, error) {
	return nil, errRecordStoreNotExercised
}

func (f *fakeRecordStore) RecordSubstitution(_ context.Context, projectKey, change string, in records.Substitution) (records.Substitution, error) {
	f.record(fmt.Sprintf("substitution %s/%s guard=%s shape=%s substitution=%q", projectKey, change, in.Guard, in.Shape, in.Substitution))
	return in, nil
}

func (f *fakeRecordStore) ListSubstitutions(context.Context, string, string, string) ([]records.Substitution, error) {
	return nil, errRecordStoreNotExercised
}

func (f *fakeRecordStore) RecordVerifyRun(_ context.Context, projectKey, change string, in records.VerifyRun) (records.VerifyRun, error) {
	f.record(fmt.Sprintf("run %s/%s kind=%s label=%s seconds=%d tests=%d failed=%d exit=%d", projectKey, change, in.Kind, in.Label, in.Seconds, in.Tests, in.Failed, in.ExitCode))
	return in, nil
}

func (f *fakeRecordStore) RetimeDispatch(context.Context, string, string, records.DispatchRetime) (records.Dispatch, error) {
	return records.Dispatch{}, nil
}

func (f *fakeRecordStore) ListVerifyRuns(context.Context, string, string) ([]records.VerifyRun, error) {
	return nil, errRecordStoreNotExercised
}

func (f *fakeRecordStore) AddHazard(_ context.Context, projectKey string, h records.Hazard) (records.Hazard, error) {
	f.record(fmt.Sprintf("hazard %s/%s", projectKey, h.Name))
	return h, nil
}

func (f *fakeRecordStore) ListHazards(context.Context, string, string, bool) ([]records.Hazard, error) {
	return nil, errRecordStoreNotExercised
}

func (f *fakeRecordStore) RetireHazard(_ context.Context, projectKey, name string) (records.Hazard, error) {
	f.record(fmt.Sprintf("retire hazard %s/%s", projectKey, name))
	return records.Hazard{}, nil
}

func (*fakeRecordStore) RecordSelfReviewFinding(context.Context, string, records.SelfReviewFinding) (records.SelfReviewFinding, error) {
	return records.SelfReviewFinding{}, nil
}

func (*fakeRecordStore) ListSelfReviewFindings(context.Context, string, string) ([]records.SelfReviewFinding, error) {
	return nil, nil
}

func (f *fakeRecordStore) SetFindingStatus(_ context.Context, projectKey, change, ref, status, category string) error {
	line := fmt.Sprintf("status %s/%s ref=%s status=%s", projectKey, change, ref, status)
	if category != "" {
		line += " category=" + category
	}
	f.record(line)
	return nil
}

func (f *fakeRecordStore) RecordDecision(_ context.Context, projectKey, change string, in records.Decision) (records.Decision, bool, error) {
	f.record(fmt.Sprintf("decision %s/%s sessionToken=%s decision=%s", projectKey, change, in.SessionToken, in.Decision))
	return in, true, nil
}

func (f *fakeRecordStore) RecordChangeSummary(_ context.Context, projectKey, change, summary string) (records.ChangeSummary, bool, error) {
	f.record(fmt.Sprintf("summary %s/%s summary=%q", projectKey, change, summary))
	return records.ChangeSummary{ID: 1, Summary: summary}, true, nil
}

func (f *fakeRecordStore) ListDecisions(context.Context, string, string) ([]records.Decision, error) {
	return nil, errRecordStoreNotExercised
}

func (f *fakeRecordStore) RecordPass(_ context.Context, projectKey, change string, in records.Pass) (records.Pass, error) {
	f.record(fmt.Sprintf("pass %s/%s round=%d note=%s", projectKey, change, in.Round, in.Note))
	return in, nil
}

func (f *fakeRecordStore) RecordMutation(_ context.Context, projectKey, change string, in records.Mutation) (records.Mutation, error) {
	f.record(fmt.Sprintf("mutation %s/%s round=%d path=%s mutated=%s test=%s", projectKey, change, in.Round, in.Path, in.Mutated, in.Test))
	return in, nil
}

func (f *fakeRecordStore) ProjectRoots(context.Context) ([]store.ProjectRoot, error) {
	return nil, errRecordStoreNotExercised
}

func (f *fakeRecordStore) appliedCalls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.applied...)
}

func assertAppliedCalls(t *testing.T, got, want []string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("store saw %d record write(s) %q, want %d %q", len(got), got, len(want), want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("record write %d = %q, want %q (replay must apply entries in file order)", i, got[i], want[i])
		}
	}
}

func testDispatch() records.Dispatch {
	return records.Dispatch{
		TaskID:       "7",
		Role:         "implementer",
		Model:        "opus",
		CommitSHA:    "3aa9a4a",
		Outcome:      "completed",
		SessionToken: "kan-258-record-replay",
		StartedAt:    time.Date(2026, 8, 22, 9, 0, 0, 0, time.UTC),
	}
}

func testFinding(ref, status string) records.Finding {
	return records.Finding{
		Ref:      ref,
		Round:    0,
		Slot:     "principles",
		Severity: "major",
		Location: "internal/reconcile/reconcile.go:1",
		Note:     "the record journal is never replayed",
		Status:   status,
	}
}

// testDispatchEnd is the closing half of testDispatch: the two fields that
// name the row and the three that close it.
func testDispatchEnd() records.DispatchEnd {
	return records.DispatchEnd{
		SessionToken: "kan-258-record-replay",
		Key:          "task-7-implementer",
		CommitSHA:    "3aa9a4a",
		Outcome:      "completed",
		EndedAt:      time.Date(2026, 8, 22, 9, 40, 0, 0, time.UTC),
	}
}

// --- a record write journalled while the store is unreachable is
// observable in the store after a replay ---

// TestReplayAppliesPendingRecordEntries is the delta spec's "a journalled
// record write is replayed" scenario: every entry cmd/flow/record.go's
// fallback path can write -- a dispatch begin, a dispatch end, a finding
// and a status -- must reach the store, in the order the file holds them, and be retired.
// Before replayRecordFile existed, nothing walked "*.journal.record" at
// all, so a record write that fell back to the journal stayed on disk
// forever, which turns the never-block guarantee into a data-loss
// guarantee.
//
// Every kind is exercised in one file rather than one each, because order
// across kinds is exactly what matters: a status write replayed before the
// finding it updates would be refused by a real store, and a dispatch end
// replayed before the begin it closes names a row that does not exist yet.
// smoke: core — the journal replay applies pending record entries
func TestReplayAppliesPendingRecordEntries(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	const project, change = "proj-record", "chg-record"

	appendRecordWrite(t, root, project, change, "dispatch", testDispatch())
	appendRecordWrite(t, root, project, change, "dispatch-end", testDispatchEnd())
	appendRecordWrite(t, root, project, change, "finding", testFinding("F1", "open"))
	appendRecordWrite(t, root, project, change, "status", recordStatusRequest{Ref: "F1", Status: "fixed"})

	rs := &fakeRecordStore{}
	rec := reconcile.New(&fakeStore{}, nopStageStore{}, rs, root, nil)

	result, err := rec.Run(context.Background())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if result.Journals != 1 || result.Applied != 4 || result.Refused != 0 {
		t.Fatalf("Run result = %+v, want {Journals:1 Applied:4 Refused:0}", result)
	}

	assertAppliedCalls(t, rs.appliedCalls(), []string{
		"dispatch proj-record/chg-record task=7 role=implementer model=opus",
		"dispatch-end proj-record/chg-record key=task-7-implementer commit=3aa9a4a outcome=completed",
		"finding proj-record/chg-record ref=F1 status=open",
		"status proj-record/chg-record ref=F1 status=fixed",
	})

	if n := pendingRecordCount(t, root, project, change); n != 0 {
		t.Fatalf("pending record entries after replay = %d, want 0 (every applied entry retired)", n)
	}
}

// TestReplayAppliesVerdictAndIncidentEntries is KAN-451's own addition to
// TestReplayAppliesPendingRecordEntries' scenario: the three journal kinds
// `flow record verdict`, `flow record verdict false-positive` and
// `flow record incident` fall back to -- "verdict", "verdict-false-positive"
// and "incident" -- must reach the store through applyRecordEntry's three
// new case arms and retire, exactly as the four existing kinds do.
func TestReplayAppliesVerdictAndIncidentEntries(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	const project, change = "proj-record-guardlog", "chg-record-guardlog"

	appendRecordWrite(t, root, project, change, "verdict", records.Verdict{
		Guard:    "check-unfinished-work",
		Worktree: "/wt/kan-451",
		Verdict:  "OUTSTANDING: /wt/kan-451 -- one plan item unchecked",
	})
	appendRecordWrite(t, root, project, change, "verdict-false-positive", records.VerdictFlag{
		Guard:  "check-unfinished-work",
		Reason: "verified structural",
	})
	appendRecordWrite(t, root, project, change, "incident", records.Incident{
		Guard:       "check-unfinished-work",
		Symptom:     "guard blocked a clean merge",
		Recovery:    "flagged the verdict false positive",
		MinutesLost: 15,
	})
	appendRecordWrite(t, root, project, change, "suite", records.SuiteRun{
		Suite: "probe", Host: "h", DurationMs: 10, ExitCode: 5, RanAt: time.Now(),
	})

	rs := &fakeRecordStore{}
	rec := reconcile.New(&fakeStore{}, nopStageStore{}, rs, root, nil)

	result, err := rec.Run(context.Background())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if result.Journals != 1 || result.Applied != 4 || result.Refused != 0 {
		t.Fatalf("Run result = %+v, want {Journals:1 Applied:4 Refused:0}", result)
	}

	assertAppliedCalls(t, rs.appliedCalls(), []string{
		`verdict proj-record-guardlog/chg-record-guardlog guard=check-unfinished-work worktree=/wt/kan-451 verdict="OUTSTANDING: /wt/kan-451 -- one plan item unchecked"`,
		`verdict-false-positive proj-record-guardlog/chg-record-guardlog guard=check-unfinished-work reason="verified structural"`,
		"incident proj-record-guardlog guard=check-unfinished-work minutesLost=15",
		"suite proj-record-guardlog suite=probe exit=5",
	})

	if n := pendingRecordCount(t, root, project, change); n != 0 {
		t.Fatalf("pending record entries after replay = %d, want 0 (every applied entry retired)", n)
	}
}

// TestReplaySuiteRunKeepsItsTests pins that a journalled suite run replays
// with its per-test costs (KAN-1124): the suite arm decodes the whole
// records.SuiteRun, Tests included, and hands it to the store.
func TestReplaySuiteRunKeepsItsTests(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	const project, change = "proj-record-suite-tests", "chg-record-suite-tests"

	tests := []records.SuiteRunTest{
		{Package: "ex/a", Test: "TestSlow", CostMs: 2500},
		{Package: "ex/b", Test: "TestMid", CostMs: 700},
	}
	appendRecordWrite(t, root, project, change, "suite", records.SuiteRun{
		Suite: "guard-tests", Host: "h", DurationMs: 10, RanAt: time.Now(), Tests: tests,
	})

	rs := &fakeRecordStore{}
	result, err := reconcile.New(&fakeStore{}, nopStageStore{}, rs, root, nil).Run(context.Background())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if result.Applied != 1 || result.Refused != 0 {
		t.Fatalf("Run result = %+v, want Applied 1 Refused 0", result)
	}
	if len(rs.suiteRuns) != 1 || fmt.Sprint(rs.suiteRuns[0].Tests) != fmt.Sprint(tests) {
		t.Errorf("replayed suite runs = %+v, want one run carrying %v", rs.suiteRuns, tests)
	}
}

// TestReplayDecisionKind is this task's own addition: `flow record
// decision` falls back to the journal kind "decision", which must reach
// the store through applyRecordEntry's own case arm and retire, exactly as
// every other record kind does.
func TestReplayDecisionKind(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	const project, change = "proj-record-decision", "chg-record-decision"

	appendRecordWrite(t, root, project, change, "decision", records.Decision{
		SessionToken: "mf-decide-1",
		Decision:     json.RawMessage(`{"class":"regular"}`),
	})

	rs := &fakeRecordStore{}
	rec := reconcile.New(&fakeStore{}, nopStageStore{}, rs, root, nil)

	result, err := rec.Run(context.Background())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if result.Journals != 1 || result.Applied != 1 || result.Refused != 0 {
		t.Fatalf("Run result = %+v, want {Journals:1 Applied:1 Refused:0}", result)
	}

	assertAppliedCalls(t, rs.appliedCalls(), []string{
		`decision proj-record-decision/chg-record-decision sessionToken=mf-decide-1 decision={"class":"regular"}`,
	})

	if n := pendingRecordCount(t, root, project, change); n != 0 {
		t.Fatalf("pending record entries after replay = %d, want 0 (applied entry retired)", n)
	}
}

// TestReplayPanelPassLogKinds pins the two pass-log journal kinds (KAN-331):
// `flow record pass` and `flow record mutation` fall back to the journal
// kinds "pass" and "mutation", which must reach the store through
// applyRecordEntry's own case arms and retire, exactly as every other
// record kind does.
func TestReplayPanelPassLogKinds(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	const project, change = "proj-record-passlog", "chg-record-passlog"

	appendRecordWrite(t, root, project, change, "pass", records.Pass{
		Round: 1,
		Note:  "not re-run — nothing new since its last read",
	})
	appendRecordWrite(t, root, project, change, "mutation", records.Mutation{
		Round:   1,
		Path:    "stats/internal/records/render.go",
		Mutated: "flipped the guard",
		Test:    "TestRenderPanelPassLog",
	})

	rs := &fakeRecordStore{}
	rec := reconcile.New(&fakeStore{}, nopStageStore{}, rs, root, nil)

	result, err := rec.Run(context.Background())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	// Journals counts journal FILES, not entries: both writes append to the
	// one record journal, and both entries in it must apply.
	if result.Journals != 1 || result.Applied != 2 || result.Refused != 0 {
		t.Fatalf("Run result = %+v, want {Journals:1 Applied:2 Refused:0}", result)
	}

	assertAppliedCalls(t, rs.appliedCalls(), []string{
		`pass proj-record-passlog/chg-record-passlog round=1 note=not re-run — nothing new since its last read`,
		`mutation proj-record-passlog/chg-record-passlog round=1 path=stats/internal/records/render.go mutated=flipped the guard test=TestRenderPanelPassLog`,
	})

	if n := pendingRecordCount(t, root, project, change); n != 0 {
		t.Fatalf("pending record entries after replay = %d, want 0 (applied entries retired)", n)
	}
}

// TestPartialTrailingRecordJournalLineIsIgnored pins that
// splitCompleteLines' guarantee holds for this third journal kind too: a
// file whose final bytes have no trailing newline -- as
// fallback.AppendJournalEntry's single Write would leave it if the process
// died partway through -- has its complete entry applied and retired, and
// its partial tail left exactly where it was.
func TestPartialTrailingRecordJournalLineIsIgnored(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	const project, change = "proj-record-partial", "chg-record-partial"
	path := recordJournalPath(root, project, change)

	body, err := json.Marshal(recordEnvelope{Kind: "dispatch", Request: testDispatch()})
	if err != nil {
		t.Fatalf("marshal record journal body: %v", err)
	}
	complete := fmt.Sprintf(
		`{"recordedAt":"2026-08-22T09:00:00Z","project":%q,"name":%q,"body":%s}`+"\n",
		project, change, body,
	)
	partialTail := `{"recordedAt":"2026-08-22T10:00:00Z","project":"proj-record-partial","na`

	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(path, []byte(complete+partialTail), 0o644); err != nil {
		t.Fatalf("write record journal fixture: %v", err)
	}

	rs := &fakeRecordStore{}
	rec := reconcile.New(&fakeStore{}, nopStageStore{}, rs, root, nil)

	result, err := rec.Run(context.Background())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if result.Applied != 1 || result.Refused != 0 {
		t.Fatalf("Run result = %+v, want {Applied:1 Refused:0} (the one complete line)", result)
	}
	assertAppliedCalls(t, rs.appliedCalls(), []string{
		"dispatch proj-record-partial/chg-record-partial task=7 role=implementer model=opus",
	})

	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read record journal after replay: %v", err)
	}
	if !bytes.Equal(got, []byte(partialTail)) {
		t.Fatalf("record journal after replay = %q, want exactly the untouched partial tail %q", got, partialTail)
	}
}

// TestUndecodableRecordEntryIsRefusedAndAppliesEntryBehindIt is the same
// shape errChangeEntryDecodeFailed already establishes for a change entry:
// a body that will never decode is retired as refused rather than left at
// the head of the file, where it would block every valid entry queued
// behind it on every future replay. One bad line must not cost the file.
func TestUndecodableRecordEntryIsRefusedAndAppliesEntryBehindIt(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	const project, change = "proj-record-bad", "chg-record-bad"

	// A complete, well-formed journal line whose *body* cannot decode:
	// records.Dispatch.Role is a string, so a number there fails on every
	// replay, identically, forever.
	undecodable := []byte(`{"kind":"dispatch","request":{"role":42}}`)
	if err := fallback.AppendJournalEntry(recordJournalPath(root, project, change), project, change, undecodable, time.Now()); err != nil {
		t.Fatalf("append undecodable record journal entry: %v", err)
	}
	appendRecordWrite(t, root, project, change, "finding", testFinding("F2", "open"))

	rs := &fakeRecordStore{}
	rec := reconcile.New(&fakeStore{}, nopStageStore{}, rs, root, nil)

	result, err := rec.Run(context.Background())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if result.Applied != 1 || result.Refused != 1 {
		t.Fatalf("Run result = %+v, want {Applied:1 Refused:1} -- an undecodable entry must retire, not block the valid entry behind it", result)
	}
	assertAppliedCalls(t, rs.appliedCalls(), []string{
		"finding proj-record-bad/chg-record-bad ref=F2 status=open",
	})

	if n := pendingRecordCount(t, root, project, change); n != 0 {
		t.Fatalf("pending record entries after replay = %d, want 0 (both entries retired)", n)
	}
}

// deferredNotMinorRecordStore answers every finding-status write with
// store.ErrDeferredNotMinor -- the store having been reached and having
// refused a deferral whose row's severity is not Minor, the identical
// refusal on every replay. The receiver is a pointer on purpose: the
// embedded fakeRecordStore opens with a sync.Mutex, and a value receiver
// copies it, which go vet's copylocks analyzer fails the package for.
type deferredNotMinorRecordStore struct{ fakeRecordStore }

func (*deferredNotMinorRecordStore) SetFindingStatus(context.Context, string, string, string, string, string) error {
	return fmt.Errorf("%w: F1 in proj/chg has severity Critical, not Minor", store.ErrDeferredNotMinor)
}

// TestStatusRefusedAsNotMinorIsRetiredAndAppliesEntryBehindIt pins the
// replay half of the Minor-only rule (KAN-508's F4, review panel round 0):
// a journalled deferral the live route answers 409 for -- the CLI
// journals it whenever the store is down, since record status cannot see
// the row's severity -- is a definitive refusal, retired exactly like a
// finding ref naming no row, never a stall that blocks every valid entry
// queued behind it.
func TestStatusRefusedAsNotMinorIsRetiredAndAppliesEntryBehindIt(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	const project, change = "proj-record-notminor", "chg-record-notminor"

	appendRecordWrite(t, root, project, change, "status", recordStatusRequest{Ref: "F1", Status: "deferred cosmetic dead code only"})
	appendRecordWrite(t, root, project, change, "finding", testFinding("F2", "open"))

	rs := &deferredNotMinorRecordStore{}
	rec := reconcile.New(&fakeStore{}, nopStageStore{}, rs, root, nil)

	result, err := rec.Run(context.Background())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if result.Applied != 1 || result.Refused != 1 {
		t.Fatalf("Run result = %+v, want {Applied:1 Refused:1} -- a not-Minor refusal must retire, not block the valid entry behind it", result)
	}
	assertAppliedCalls(t, rs.appliedCalls(), []string{
		"finding proj-record-notminor/chg-record-notminor ref=F2 status=open",
	})

	if n := pendingRecordCount(t, root, project, change); n != 0 {
		t.Fatalf("pending record entries after replay = %d, want 0 (both entries retired)", n)
	}
}

// categoryContradictionRecordStore answers every finding-status write with
// store.ErrCategoryNotDeferred -- the category counterpart of the
// not-Minor refusal above, mapped 409 by the same API mapper.
type categoryContradictionRecordStore struct{ fakeRecordStore }

func (*categoryContradictionRecordStore) SetFindingStatus(context.Context, string, string, string, string, string) error {
	return fmt.Errorf("%w: F1 in proj/chg", store.ErrCategoryNotDeferred)
}

// invalidAgentIDRecordStore answers every dispatch write with
// store.ErrAgentIDInvalid -- the agent-id counterpart of the
// category-contradiction refusal above, mapped 400 by the same API mapper.
type invalidAgentIDRecordStore struct{ fakeRecordStore }

func (*invalidAgentIDRecordStore) RecordDispatch(context.Context, string, string, records.Dispatch) (records.Dispatch, error) {
	return records.Dispatch{}, fmt.Errorf("%w: %q is a placeholder word, never a harness id", store.ErrAgentIDInvalid, "pending")
}

// TestStatusRefusedAsCategoryContradictionIsRetiredAndAppliesEntryBehindIt
// is F10 (mutation, fix re-run 1): the ErrCategoryNotDeferred case in
// isDefinitiveRecordOutcome had no test feeding it, so deleting the case
// left the package green and the F4 stall regressable for that half. The
// same retirement the not-Minor refusal gets, pinned for its twin.
func TestStatusRefusedAsCategoryContradictionIsRetiredAndAppliesEntryBehindIt(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	const project, change = "proj-record-catcon", "chg-record-catcon"

	appendRecordWrite(t, root, project, change, "status", recordStatusRequest{Ref: "F1", Status: "fixed"})
	appendRecordWrite(t, root, project, change, "finding", testFinding("F2", "open"))

	rs := &categoryContradictionRecordStore{}
	rec := reconcile.New(&fakeStore{}, nopStageStore{}, rs, root, nil)

	result, err := rec.Run(context.Background())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if result.Applied != 1 || result.Refused != 1 {
		t.Fatalf("Run result = %+v, want {Applied:1 Refused:1} -- a category-contradiction refusal must retire, not block the valid entry behind it", result)
	}
	assertAppliedCalls(t, rs.appliedCalls(), []string{
		"finding proj-record-catcon/chg-record-catcon ref=F2 status=open",
	})

	if n := pendingRecordCount(t, root, project, change); n != 0 {
		t.Fatalf("pending record entries after replay = %d, want 0 (both entries retired)", n)
	}
}

// TestDispatchRefusedForAnInvalidAgentIDIsRetiredAndAppliesEntryBehindIt
// is the agent-id counterpart of the category-contradiction retirement
// above (KAN-560): a dispatch write the store refused for a placeholder or
// malformed agent id is refused identically on every replay -- the
// refusal keys on the request body alone -- so retiring it is what stops
// one bad entry blocking every valid entry behind it forever.
func TestDispatchRefusedForAnInvalidAgentIDIsRetiredAndAppliesEntryBehindIt(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	const project, change = "proj-record-agentid", "chg-record-agentid"

	appendRecordWrite(t, root, project, change, "dispatch", testDispatch())
	appendRecordWrite(t, root, project, change, "finding", testFinding("F2", "open"))

	rs := &invalidAgentIDRecordStore{}
	rec := reconcile.New(&fakeStore{}, nopStageStore{}, rs, root, nil)

	result, err := rec.Run(context.Background())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if result.Applied != 1 || result.Refused != 1 {
		t.Fatalf("Run result = %+v, want {Applied:1 Refused:1} -- an invalid-agent-id refusal must retire, not block the valid entry behind it", result)
	}
	assertAppliedCalls(t, rs.appliedCalls(), []string{
		"finding proj-record-agentid/chg-record-agentid ref=F2 status=open",
	})

	if n := pendingRecordCount(t, root, project, change); n != 0 {
		t.Fatalf("pending record entries after replay = %d, want 0 (both entries retired)", n)
	}
}

// shortInlineRecordStore answers every dispatch end with
// store.ErrInlineWindowTooShort.
type shortInlineRecordStore struct{ fakeRecordStore }

func (*shortInlineRecordStore) EndDispatch(context.Context, string, string, records.DispatchEnd) (records.Dispatch, error) {
	return records.Dispatch{}, fmt.Errorf("%w: closed 1s after its begin", store.ErrInlineWindowTooShort)
}

// TestDispatchEndRefusedAsTooShortIsRetiredAndAppliesEntryBehindIt: an
// inline end refused for its window is refused identically on every
// replay, so it retires rather than blocking the queue.
func TestDispatchEndRefusedAsTooShortIsRetiredAndAppliesEntryBehindIt(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	const project, change = "proj-record-shortinline", "chg-record-shortinline"

	appendRecordWrite(t, root, project, change, "dispatch-end", testDispatchEnd())
	appendRecordWrite(t, root, project, change, "finding", testFinding("F2", "open"))

	rs := &shortInlineRecordStore{}
	rec := reconcile.New(&fakeStore{}, nopStageStore{}, rs, root, nil)

	result, err := rec.Run(context.Background())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if result.Applied != 1 || result.Refused != 1 {
		t.Fatalf("Run result = %+v, want {Applied:1 Refused:1}", result)
	}
	if n := pendingRecordCount(t, root, project, change); n != 0 {
		t.Fatalf("pending record entries after replay = %d, want 0", n)
	}
}

// commitRefusedRecordStore answers every dispatch end with err.
type commitRefusedRecordStore struct {
	fakeRecordStore
	err error
}

func (s *commitRefusedRecordStore) EndDispatch(context.Context, string, string, records.DispatchEnd) (records.Dispatch, error) {
	return records.Dispatch{}, fmt.Errorf("%w: key task-1-implementer", s.err)
}

// TestDispatchEndRefusedForItsCommitIsRetired: an inline end refused for
// its missing commit, or for a commit made before its begin (kan-1003), is
// refused identically on every replay, so it retires rather than blocking
// the queue.
func TestDispatchEndRefusedForItsCommitIsRetired(t *testing.T) {
	t.Parallel()
	for _, sentinel := range []error{store.ErrInlineCommitMissing, store.ErrInlineBegunAfterCommit} {
		root := t.TempDir()
		const project, change = "proj-record-commitinline", "chg-record-commitinline"

		appendRecordWrite(t, root, project, change, "dispatch-end", testDispatchEnd())
		appendRecordWrite(t, root, project, change, "finding", testFinding("F2", "open"))

		rec := reconcile.New(&fakeStore{}, nopStageStore{}, &commitRefusedRecordStore{err: sentinel}, root, nil)
		result, err := rec.Run(context.Background())
		if err != nil {
			t.Fatalf("%v: Run: %v", sentinel, err)
		}
		if result.Applied != 1 || result.Refused != 1 {
			t.Fatalf("%v: Run result = %+v, want {Applied:1 Refused:1}", sentinel, result)
		}
		if n := pendingRecordCount(t, root, project, change); n != 0 {
			t.Fatalf("%v: pending record entries after replay = %d, want 0", sentinel, n)
		}
	}
}

// --- a journalled entry missing a required field is refused, not written ---

// TestRecordEntryMissingARequiredFieldIsRefusedWithoutWritingARow pins the
// one guarantee a replay that bypassed the API layer's required-field
// checks could not make: an entry whose required fields are empty must be
// refused by exactly the same rule the live HTTP handler applies, and no
// row may be written for it.
//
// The failure this closes is silent, not loud. Migration 0010's columns are
// NOT NULL, and an empty string satisfies NOT NULL -- so a hand-edited or
// corrupted ".journal.record" line carrying "role":"" reached the store,
// inserted a row with an empty role, returned nil, and was retired as a
// success. That is silent corruption of the very record this change exists
// to make trustworthy, and the exact opposite of the delta spec's "the
// daemon refuses the request" scenario, which the live path has always
// honoured.
//
// Each case asserts the *effect* rather than the call: the store is never
// reached, Run counts the entry as refused rather than applied, and the
// entry is retired. Retired -- not left for the next run -- because the
// delta spec is explicit that a refusal the store would repeat identically
// forever must not stay queued: leaving it would block every valid entry
// behind it on every future replay, which is the same reasoning
// errRecordEntryDecodeFailed already retires an undecodable body under.
func TestRecordEntryMissingARequiredFieldIsRefusedWithoutWritingARow(t *testing.T) {
	t.Parallel()
	dispatchWithout := func(mutate func(*records.Dispatch)) records.Dispatch {
		d := testDispatch()
		mutate(&d)
		return d
	}
	endWithout := func(mutate func(*records.DispatchEnd)) records.DispatchEnd {
		e := testDispatchEnd()
		mutate(&e)
		return e
	}
	findingWithout := func(mutate func(*records.Finding)) records.Finding {
		f := testFinding("F1", "open")
		mutate(&f)
		return f
	}

	for _, tc := range []struct {
		name string
		kind string
		req  any
	}{
		{"dispatch, no role", "dispatch", dispatchWithout(func(d *records.Dispatch) { d.Role = "" })},
		{"dispatch, no model", "dispatch", dispatchWithout(func(d *records.Dispatch) { d.Model = "" })},
		{"dispatch end, no key", "dispatch-end", endWithout(func(e *records.DispatchEnd) { e.Key = "" })},
		{"dispatch end, no session token", "dispatch-end", endWithout(func(e *records.DispatchEnd) { e.SessionToken = "" })},
		{"finding, no ref", "finding", findingWithout(func(f *records.Finding) { f.Ref = "" })},
		{"finding, no severity", "finding", findingWithout(func(f *records.Finding) { f.Severity = "" })},
		{"finding, no note", "finding", findingWithout(func(f *records.Finding) { f.Note = "" })},
		{"finding, no slot", "finding", findingWithout(func(f *records.Finding) { f.Slot = "" })},
		{"finding, no status", "finding", findingWithout(func(f *records.Finding) { f.Status = "" })},
		{"status, no status", "status", recordStatusRequest{Ref: "F1", Status: ""}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			const project, change = "proj-record-required", "chg-record-required"

			appendRecordWrite(t, root, project, change, tc.kind, tc.req)

			rs := &fakeRecordStore{}
			rec := reconcile.New(&fakeStore{}, nopStageStore{}, rs, root, nil)

			result, err := rec.Run(context.Background())
			if err != nil {
				t.Fatalf("Run: %v", err)
			}
			if calls := rs.appliedCalls(); len(calls) != 0 {
				t.Errorf("the store saw %q, want no call at all -- an entry missing a required field must never reach it", calls)
			}
			if result.Applied != 0 || result.Refused != 1 {
				t.Errorf("Run result = %+v, want {Applied:0 Refused:1} -- a refusal must never be counted (or reported) as a success", result)
			}
			if n := pendingRecordCount(t, root, project, change); n != 0 {
				t.Errorf("pending record entries after replay = %d, want 0 -- a refusal the store would repeat forever must retire, not block the file", n)
			}
		})
	}
}

// TestRecordEntryWithAZeroInstantIsStampedOnReplay pins the daemon-side
// instant on the replay path (KAN-324): a journalled dispatch or dispatch
// end carrying no instant is stamped at the moment the replay applies it,
// never refused. The CLI stamps the attempt instant into its own journal,
// so a zero instant here is a hand-edited or pre-change entry -- and
// refusing it would queue the write forever, the exact outcome the
// stamping rule exists to make impossible. A supplied instant is kept as
// the replay override, untouched.
func TestRecordEntryWithAZeroInstantIsStampedOnReplay(t *testing.T) {
	t.Parallel()
	t.Run("dispatch, no startedAt", func(t *testing.T) {
		root := t.TempDir()
		const project, change = "proj-record-stamp", "chg-record-stamp"

		appendRecordWrite(t, root, project, change, "dispatch", func() records.Dispatch {
			d := testDispatch()
			d.StartedAt = time.Time{}
			return d
		}())

		rs := &fakeRecordStore{}
		rec := reconcile.New(&fakeStore{}, nopStageStore{}, rs, root, nil)

		result, err := rec.Run(context.Background())
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if result.Applied != 1 || result.Refused != 0 {
			t.Fatalf("Run result = %+v, want {Applied:1 Refused:0} -- a zero instant is stamped, not refused", result)
		}
		stamped := rs.lastDispatchRow()
		if stamped == nil || stamped.StartedAt.IsZero() {
			t.Fatalf("the applied row carries a zero startedAt: the replay must stamp the instant it applies")
		}
		if time.Since(stamped.StartedAt) > time.Minute {
			t.Errorf("stamped startedAt = %s, want an instant near the replay", stamped.StartedAt)
		}
		if n := pendingRecordCount(t, root, project, change); n != 0 {
			t.Errorf("pending record entries after replay = %d, want 0", n)
		}
	})

	t.Run("dispatch end, no endedAt", func(t *testing.T) {
		root := t.TempDir()
		const project, change = "proj-record-stamp", "chg-record-stamp"

		appendRecordWrite(t, root, project, change, "dispatch-end", func() records.DispatchEnd {
			e := testDispatchEnd()
			e.EndedAt = time.Time{}
			return e
		}())

		rs := &fakeRecordStore{}
		rec := reconcile.New(&fakeStore{}, nopStageStore{}, rs, root, nil)

		result, err := rec.Run(context.Background())
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if result.Applied != 1 || result.Refused != 0 {
			t.Fatalf("Run result = %+v, want {Applied:1 Refused:0} -- a zero instant is stamped, not refused", result)
		}
		stamped := rs.lastDispatchEndRow()
		if stamped == nil || stamped.EndedAt.IsZero() {
			t.Fatalf("the closed row carries a zero endedAt: the replay must stamp the instant it closes")
		}
		if time.Since(stamped.EndedAt) > time.Minute {
			t.Errorf("stamped endedAt = %s, want an instant near the replay", stamped.EndedAt)
		}
		if n := pendingRecordCount(t, root, project, change); n != 0 {
			t.Errorf("pending record entries after replay = %d, want 0", n)
		}
	})

	t.Run("supplied instants are kept", func(t *testing.T) {
		root := t.TempDir()
		const project, change = "proj-record-stamp", "chg-record-stamp"

		supplied := time.Date(2026, 8, 22, 9, 0, 0, 0, time.UTC)
		d := testDispatch()
		d.StartedAt = supplied
		e := testDispatchEnd()
		e.EndedAt = supplied
		appendRecordWrite(t, root, project, change, "dispatch", d)
		appendRecordWrite(t, root, project, change, "dispatch-end", e)

		rs := &fakeRecordStore{}
		rec := reconcile.New(&fakeStore{}, nopStageStore{}, rs, root, nil)

		result, err := rec.Run(context.Background())
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if result.Applied != 2 {
			t.Fatalf("Run result = %+v, want Applied:2", result)
		}
		if got := rs.lastDispatchRow(); got == nil || !got.StartedAt.Equal(supplied) {
			t.Errorf("supplied startedAt = %v, want the journalled instant kept as the replay override %s", got, supplied)
		}
		if got := rs.lastDispatchEndRow(); got == nil || !got.EndedAt.Equal(supplied) {
			t.Errorf("supplied endedAt = %v, want the journalled instant kept as the replay override %s", got, supplied)
		}
	})
}

// TestRecordStatusEntryWithAnEmptyRefStillReachesTheStore pins the one
// record path that must *not* grow a required-field check. An empty ref on
// a status write is already safe end to end: store.SetFindingStatus's
// UPDATE matches zero rows and reports store.ErrFindingNotFound, which
// isDefinitiveRecordOutcome retires. Refusing it here instead would move
// the answer without improving it, and would diverge from the live PATCH
// route, whose ref comes from the URL and is likewise handed to the store
// unexamined.
func TestRecordStatusEntryWithAnEmptyRefStillReachesTheStore(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	const project, change = "proj-record-emptyref", "chg-record-emptyref"

	appendRecordWrite(t, root, project, change, "status", recordStatusRequest{Ref: "", Status: "fixed"})

	rs := &fakeRecordStore{}
	rec := reconcile.New(&fakeStore{}, nopStageStore{}, rs, root, nil)

	if _, err := rec.Run(context.Background()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	assertAppliedCalls(t, rs.appliedCalls(), []string{
		"status proj-record-emptyref/chg-record-emptyref ref= status=fixed",
	})
}

// unreachableEndStore answers every dispatch end with a transport
// failure: the store never reached, so the entry must wait.
type unreachableEndStore struct{ nopRecordStore }

func (unreachableEndStore) EndDispatch(context.Context, string, string, records.DispatchEnd) (records.Dispatch, error) {
	return records.Dispatch{}, errors.New("dial tcp 127.0.0.1:5433: connect: connection refused")
}

// notFoundEndStore is fakeRecordStore with every dispatch end answered
// store.ErrDispatchNotFound -- the store reached, no row under the key.
type notFoundEndStore struct{ *fakeRecordStore }

func (notFoundEndStore) EndDispatch(_ context.Context, projectKey, change string, in records.DispatchEnd) (records.Dispatch, error) {
	return records.Dispatch{}, fmt.Errorf("%w: %s/%s key %q", store.ErrDispatchNotFound, projectKey, change, in.Key)
}

// setAsidePath is the file replay moves an entry that can never apply to.
func setAsidePath(root, project, name string) string {
	return recordJournalPath(root, project, name) + ".setaside"
}

// TestDispatchEndNamingNoRowIsSetAside pins that an end whose row no
// replay can find -- its begin replayed ahead of it in this same file, or
// never recorded at all -- no longer blocks the entries behind it: it moves
// to the set-aside file, kept byte for byte and counted, and the entry
// behind it applies.
func TestDispatchEndNamingNoRowIsSetAside(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	const project, change = "proj-record-end-aside", "chg-record-end-aside"

	appendRecordWrite(t, root, project, change, "dispatch-end", testDispatchEnd())
	appendRecordWrite(t, root, project, change, "finding", testFinding("F1", "open"))
	before, err := os.ReadFile(recordJournalPath(root, project, change))
	if err != nil {
		t.Fatal(err)
	}
	endLine := before[:bytes.IndexByte(before, '\n')+1]

	rs := &fakeRecordStore{}
	rec := reconcile.New(&fakeStore{}, nopStageStore{}, notFoundEndStore{rs}, root, nil)
	result, err := rec.Run(context.Background())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if result.Applied != 1 || result.Refused != 0 || result.SetAside != 1 {
		t.Fatalf("Run result = %+v, want {Applied:1 Refused:0 SetAside:1}", result)
	}
	assertAppliedCalls(t, rs.appliedCalls(), []string{"finding proj-record-end-aside/chg-record-end-aside ref=F1 status=open"})
	if n := pendingRecordCount(t, root, project, change); n != 0 {
		t.Fatalf("pending record entries = %d, want 0", n)
	}
	aside, err := os.ReadFile(setAsidePath(root, project, change))
	if err != nil {
		t.Fatalf("read set-aside file: %v", err)
	}
	if !bytes.Equal(aside, endLine) {
		t.Fatalf("set-aside file = %q, want the end's journal line %q", aside, endLine)
	}
}

// TestReplayAppliesStatusCategory pins the replay half of the deferral
// category (F11, review panel round 0): a journalled status write carrying
// a category replays the category, not the empty word -- a replay that
// dropped it would clear the deferral's classification on every drain of
// the journal.
func TestReplayAppliesStatusCategory(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	const project, change = "proj-record-category", "chg-record-category"

	appendRecordWrite(t, root, project, change, "status", recordStatusRequest{Ref: "F1", Status: "deferred doc wording only", Category: "doc-only"})

	rs := &fakeRecordStore{}
	rec := reconcile.New(&fakeStore{}, nopStageStore{}, rs, root, nil)

	result, err := rec.Run(context.Background())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if result.Applied != 1 || result.Refused != 0 {
		t.Fatalf("Run result = %+v, want the one status entry applied", result)
	}
	assertAppliedCalls(t, rs.appliedCalls(), []string{
		"status proj-record-category/chg-record-category ref=F1 status=deferred doc wording only category=doc-only",
	})
}

// TestReplaySubstitutionKind is KAN-417's own addition: `flow record
// substitution` falls back to the journal kind "substitution", which must
// reach the store through applyRecordEntry's own case arm and retire,
// exactly as every other record kind does.
func TestReplaySubstitutionKind(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	const project, change = "proj-record-substitution", "chg-record-substitution"

	appendRecordWrite(t, root, project, change, "substitution", records.Substitution{
		Guard:        "gather-dispatch-context",
		Shape:        "cross-repo",
		Substitution: "composed the dispatch bundle by hand",
	})

	rs := &fakeRecordStore{}
	rec := reconcile.New(&fakeStore{}, nopStageStore{}, rs, root, nil)

	result, err := rec.Run(context.Background())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if result.Journals != 1 || result.Applied != 1 || result.Refused != 0 {
		t.Fatalf("Run result = %+v, want {Journals:1 Applied:1 Refused:0}", result)
	}

	assertAppliedCalls(t, rs.appliedCalls(), []string{
		`substitution proj-record-substitution/chg-record-substitution guard=gather-dispatch-context shape=cross-repo substitution="composed the dispatch bundle by hand"`,
	})

	if n := pendingRecordCount(t, root, project, change); n != 0 {
		t.Fatalf("pending record entries after replay = %d, want 0 (applied entry retired)", n)
	}
}

// TestReplayVerifyRunKind pins that a journalled "run" entry reaches the
// store through applyRecordEntry's own case arm and retires.
func TestReplayVerifyRunKind(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	const project, change = "proj-record-run", "chg-record-run"

	appendRecordWrite(t, root, project, change, "run", records.VerifyRun{
		Kind: "recapture", Label: "visual", Seconds: 42, Tests: 7, Failed: 1, ExitCode: 1,
	})

	rs := &fakeRecordStore{}
	rec := reconcile.New(&fakeStore{}, nopStageStore{}, rs, root, nil)

	result, err := rec.Run(context.Background())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if result.Journals != 1 || result.Applied != 1 || result.Refused != 0 {
		t.Fatalf("Run result = %+v, want {Journals:1 Applied:1 Refused:0}", result)
	}
	assertAppliedCalls(t, rs.appliedCalls(), []string{
		"run proj-record-run/chg-record-run kind=recapture label=visual seconds=42 tests=7 failed=1 exit=1",
	})
	if n := pendingRecordCount(t, root, project, change); n != 0 {
		t.Fatalf("pending record entries after replay = %d, want 0 (applied entry retired)", n)
	}
}

// TestReplaySummaryKind pins the change-summary journal kind: `flow record
// summary` falls back to the journal kind "summary", which must reach the
// store through applyRecordEntry's own case arm and retire, exactly as the
// decision kind beside it does.
func TestReplaySummaryKind(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	const project, change = "proj-record-summary", "chg-record-summary"

	appendRecordWrite(t, root, project, change, "summary", records.ChangeSummary{
		Summary: "what changed and why",
	})

	rs := &fakeRecordStore{}
	rec := reconcile.New(&fakeStore{}, nopStageStore{}, rs, root, nil)

	result, err := rec.Run(context.Background())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if result.Journals != 1 || result.Applied != 1 || result.Refused != 0 {
		t.Fatalf("Run result = %+v, want {Journals:1 Applied:1 Refused:0}", result)
	}

	assertAppliedCalls(t, rs.appliedCalls(), []string{
		`summary proj-record-summary/chg-record-summary summary="what changed and why"`,
	})

	if n := pendingRecordCount(t, root, project, change); n != 0 {
		t.Fatalf("pending record entries after replay = %d, want 0 (applied entry retired)", n)
	}
}

// endTimesStore is a record store whose EndDispatch closes one open row
// with an agent id begun at its start, keeping the last end it received.
type endTimesStore struct {
	nopRecordStore
	start time.Time
	ended time.Time
}

func (s *endTimesStore) EndDispatch(_ context.Context, _, _ string, in records.DispatchEnd) (records.Dispatch, error) {
	s.ended = in.EndedAt
	at := in.EndedAt
	return records.Dispatch{AgentID: "agent-1", StartedAt: s.start, EndedAt: &at}, nil
}

// TestReplayClosesAJournalledEndAtTheAgentsLastWrite is kan-1040's
// self-review: an end the CLI journalled carries the CLI's attempt instant
// as EndedAt, so replay treats it as its own stamp and takes the agent's
// last transcript write, exactly as the live handler does; a caller-supplied
// -ended-at is kept.
func TestReplayClosesAJournalledEndAtTheAgentsLastWrite(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 10, 27, 17, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name       string
		journalled bool
		want       time.Time
	}{
		{"journalled", true, t0.Add(2 * time.Minute)},
		{"caller-supplied", false, t0.Add(10 * time.Minute)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			end := testDispatchEnd()
			end.EndedAt = t0.Add(10 * time.Minute)
			end.EndedAtJournalled = tc.journalled
			appendRecordWrite(t, root, "proj-end", "chg-end", "dispatch-end", end)

			rs := &endTimesStore{start: t0}
			rec := reconcile.New(&fakeStore{}, nopStageStore{}, rs, root, nil)
			rec.AgentEnd = func(agentID string) (time.Time, bool) {
				return t0.Add(2 * time.Minute), agentID == "agent-1"
			}
			if _, err := rec.Run(context.Background()); err != nil {
				t.Fatalf("Run: %v", err)
			}
			if !rs.ended.Equal(tc.want) {
				t.Fatalf("row ended at %v, want %v", rs.ended, tc.want)
			}
		})
	}
}

// TestReplayWarnsOnceForAStuckEntry pins kan-1040's log flood: an entry that
// stays unresolved across passes warns once, not on every Watch tick, and
// stays queued.
func TestReplayWarnsOnceForAStuckEntry(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	const project, change = "proj-record-stuck", "chg-record-stuck"
	appendRecordWrite(t, root, project, change, "dispatch-end", testDispatchEnd())

	var buf bytes.Buffer
	rec := reconcile.New(&fakeStore{}, nopStageStore{}, unreachableEndStore{}, root, slog.New(slog.NewTextHandler(&buf, nil)))
	for i := 0; i < 3; i++ {
		if _, err := rec.Run(context.Background()); err != nil {
			t.Fatalf("Run %d: %v", i, err)
		}
	}
	if n := strings.Count(buf.String(), "journal replay stopped on an unresolved entry"); n != 1 {
		t.Fatalf("stuck warnings = %d, want 1:\n%s", n, buf.String())
	}
	if n := pendingRecordCount(t, root, project, change); n != 1 {
		t.Fatalf("pending record entries = %d, want 1", n)
	}
}

func (nopRecordStore) BeginRequest(context.Context, string, string, records.RequestBegin) (records.Request, error) {
	return records.Request{}, errRecordStoreNotExercised
}

func (nopRecordStore) EndRequest(context.Context, string, string, records.RequestEnd) (records.Request, error) {
	return records.Request{}, errRecordStoreNotExercised
}

func (nopRecordStore) ListRequests(context.Context, string, string) ([]records.Request, error) {
	return nil, errRecordStoreNotExercised
}

// BeginRequest and EndRequest record a replayed request write with the
// instant it carries (KAN-1061), so a test sees the CLI's stamp survive.
func (f *fakeRecordStore) BeginRequest(_ context.Context, projectKey, change string, in records.RequestBegin) (records.Request, error) {
	f.record(fmt.Sprintf("request-begin %s/%s n=%d title=%q at=%s", projectKey, change, in.N, in.Title, in.ReceivedAt.UTC().Format(time.RFC3339)))
	return records.Request{N: in.N}, nil
}

func (f *fakeRecordStore) EndRequest(_ context.Context, projectKey, change string, in records.RequestEnd) (records.Request, error) {
	f.record(fmt.Sprintf("request-end %s/%s n=%d outcome=%s commit=%s base=%s at=%s", projectKey, change, in.N, in.Outcome, in.CommitSHA, in.BaseSHA, in.EndedAt.UTC().Format(time.RFC3339)))
	return records.Request{N: in.N}, nil
}

func (f *fakeRecordStore) ListRequests(context.Context, string, string) ([]records.Request, error) {
	return nil, errRecordStoreNotExercised
}

// TestReplayRequestEntries pins KAN-1061's two record journal kinds: a
// request-begin and a request-end journalled while the store was down
// replay through their own case arms with the instants the CLI stamped,
// and retire.
func TestReplayRequestEntries(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	const project, change = "proj-request", "chg-request"
	received := time.Date(2026, 10, 30, 9, 0, 0, 0, time.UTC)
	ended := time.Date(2026, 10, 30, 9, 12, 0, 0, time.UTC)

	appendRecordWrite(t, root, project, change, "request-begin", records.RequestBegin{N: 1, Title: "Fix the pill", ReceivedAt: &received})
	appendRecordWrite(t, root, project, change, "request-end", records.RequestEnd{N: 1, Outcome: "landed", CommitSHA: "abc1234", BaseSHA: "def5678", EndedAt: &ended})

	rs := &fakeRecordStore{}
	rec := reconcile.New(&fakeStore{}, nopStageStore{}, rs, root, nil)
	result, err := rec.Run(context.Background())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if result.Applied != 2 || result.Refused != 0 {
		t.Fatalf("Run result = %+v, want {Applied:2 Refused:0}", result)
	}
	assertAppliedCalls(t, rs.appliedCalls(), []string{
		`request-begin proj-request/chg-request n=1 title="Fix the pill" at=2026-10-30T09:00:00Z`,
		"request-end proj-request/chg-request n=1 outcome=landed commit=abc1234 base=def5678 at=2026-10-30T09:12:00Z",
	})
	if n := pendingRecordCount(t, root, project, change); n != 0 {
		t.Fatalf("pending record entries after replay = %d, want 0", n)
	}
}

func (nopRecordStore) ReviewSelfReviewFinding(context.Context, string, int64, string, string) error {
	return nil
}

func (nopRecordStore) GetSelfReviewFinding(context.Context, string, int64) (records.SelfReviewFinding, error) {
	return records.SelfReviewFinding{}, nil
}

func (*fakeRecordStore) ReviewSelfReviewFinding(context.Context, string, int64, string, string) error {
	return nil
}

func (*fakeRecordStore) GetSelfReviewFinding(context.Context, string, int64) (records.SelfReviewFinding, error) {
	return records.SelfReviewFinding{}, nil
}

func (nopRecordStore) SimilarSelfReviewFindings(context.Context, string, string, int) ([]records.SimilarSelfReviewFinding, error) {
	return nil, nil
}

func (*fakeRecordStore) SimilarSelfReviewFindings(context.Context, string, string, int) ([]records.SimilarSelfReviewFinding, error) {
	return nil, nil
}

// oneRowStageStore answers changeProject's lookup with one unfinished agents row.
type oneRowStageStore struct{ nopStageStore }

func (oneRowStageStore) FindChangesByName(_ context.Context, name string) ([]store.Change, error) {
	return []store.Change{{ProjectKey: "agents", Name: name, State: store.StateStarted}}, nil
}

// TestReplayRecordWriteFromAnotherProjectLandsOnTheChangesRow pins that a
// journalled change-scoped write is re-keyed as the live route re-keys it,
// so it is not refused as "change not found".
func TestReplayRecordWriteFromAnotherProjectLandsOnTheChangesRow(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	appendRecordWrite(t, root, "gymie", "kan-1", "dispatch", testDispatch())

	rs := &fakeRecordStore{}
	rec := reconcile.New(&fakeStore{}, oneRowStageStore{}, rs, root, nil)
	if result, err := rec.Run(context.Background()); err != nil || result.Applied != 1 {
		t.Fatalf("Run = %+v, %v; want one applied", result, err)
	}
	assertAppliedCalls(t, rs.appliedCalls(), []string{"dispatch agents/kan-1 task=7 role=implementer model=opus"})
}

// rowsStageStore answers changeProject's lookup with fixed rows.
type rowsStageStore struct {
	nopStageStore
	rows []store.Change
}

func (s rowsStageStore) FindChangesByName(context.Context, string) ([]store.Change, error) {
	return s.rows, nil
}

// endsUnderStore holds a dispatch row only under project: an end sent to
// any other project is store.ErrDispatchNotFound.
type endsUnderStore struct {
	*fakeRecordStore
	project string
}

func (s endsUnderStore) EndDispatch(ctx context.Context, projectKey, change string, in records.DispatchEnd) (records.Dispatch, error) {
	if projectKey != s.project {
		return records.Dispatch{}, fmt.Errorf("%w: %s/%s key %q", store.ErrDispatchNotFound, projectKey, change, in.Key)
	}
	return s.fakeRecordStore.EndDispatch(ctx, projectKey, change, in)
}

// TestReplayedEndClosesTheRowUnderTheChangesOtherProject pins the backlog's
// main cause: a change recorded under two projects (a cross-repo change,
// every row FINISHED) whose begin landed under one and whose end was
// journalled from the other's checkout. The end names its row by session
// token and key, so replay closes the row wherever the change holds it.
func TestReplayedEndClosesTheRowUnderTheChangesOtherProject(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	appendRecordWrite(t, root, "gymie-frontend", "kan-1", "dispatch-end", testDispatchEnd())

	rs := &fakeRecordStore{}
	ss := rowsStageStore{rows: []store.Change{
		{ProjectKey: "gymie-frontend", Name: "kan-1", State: store.StateFinished},
		{ProjectKey: "gymie", Name: "kan-1", State: store.StateFinished},
	}}
	rec := reconcile.New(&fakeStore{}, ss, endsUnderStore{rs, "gymie"}, root, nil)
	result, err := rec.Run(context.Background())
	if err != nil || result.Applied != 1 || result.SetAside != 0 {
		t.Fatalf("Run = %+v, %v; want one applied", result, err)
	}
	assertAppliedCalls(t, rs.appliedCalls(), []string{"dispatch-end gymie/kan-1 key=task-7-implementer commit=3aa9a4a outcome=completed"})
	if end := rs.lastDispatchEndRow(); end == nil || end.JournalledAt.IsZero() {
		t.Fatalf("store received %+v, want a replayed end (JournalledAt set)", end)
	}
}

// supersededEndStore answers every dispatch end as a later end already
// closed the row.
type supersededEndStore struct{ *fakeRecordStore }

func (supersededEndStore) EndDispatch(_ context.Context, projectKey, change string, in records.DispatchEnd) (records.Dispatch, error) {
	return records.Dispatch{}, fmt.Errorf("%w: %s/%s key %q", store.ErrDispatchEndSuperseded, projectKey, change, in.Key)
}

// TestReplayedEndALaterEndSupersededIsSetAside pins that an old end the
// store refuses because a later end already closed the row is set aside,
// kept on disk, rather than retired or left blocking.
func TestReplayedEndALaterEndSupersededIsSetAside(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	const project, change = "proj-end-superseded", "chg-end-superseded"
	appendRecordWrite(t, root, project, change, "dispatch-end", testDispatchEnd())

	rec := reconcile.New(&fakeStore{}, nopStageStore{}, supersededEndStore{&fakeRecordStore{}}, root, nil)
	result, err := rec.Run(context.Background())
	if err != nil || result.SetAside != 1 || result.Applied != 0 {
		t.Fatalf("Run = %+v, %v; want one set aside", result, err)
	}
	if n := pendingRecordCount(t, root, project, change); n != 0 {
		t.Fatalf("pending record entries = %d, want 0", n)
	}
	if _, err := os.Stat(setAsidePath(root, project, change)); err != nil {
		t.Fatalf("set-aside file: %v", err)
	}
}

// rootsRecordStore is fakeRecordStore with registered project roots.
type rootsRecordStore struct {
	*fakeRecordStore
	roots []store.ProjectRoot
}

func (s rootsRecordStore) ProjectRoots(context.Context) ([]store.ProjectRoot, error) {
	return s.roots, nil
}

// TestReplayedSuiteRunCarriesItsProjectsCheckout pins that a suite run
// journalled before the CLI sent its checkout -- whose project was never
// registered, so every replay hit the projects foreign key -- replays
// carrying the checkout its project key hashes from, found beside a
// registered project's, so the store can register the project.
func TestReplayedSuiteRunCarriesItsProjectsCheckout(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	parent := t.TempDir()
	checkout := filepath.Join(parent, "gymie-playwright")
	project := fallback.CheckoutKey(checkout)
	appendRecordWrite(t, root, project, "_suite-runs", "suite", records.SuiteRun{Suite: "scripts", Host: "h", DurationMs: 10})

	rs := &fakeRecordStore{}
	roots := rootsRecordStore{rs, []store.ProjectRoot{{ProjectKey: "gymie-1", MainCheckoutPath: filepath.Join(parent, "gymie")}}}
	rec := reconcile.New(&fakeStore{}, nopStageStore{}, roots, root, nil)
	if result, err := rec.Run(context.Background()); err != nil || result.Applied != 1 {
		t.Fatalf("Run = %+v, %v; want one applied", result, err)
	}
	if len(rs.suiteRuns) != 1 || rs.suiteRuns[0].MainCheckoutPath != checkout {
		t.Fatalf("suite runs = %+v, want one carrying checkout %s", rs.suiteRuns, checkout)
	}
}
