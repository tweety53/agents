package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/tweety53/agents/stats/internal/api"
	"github.com/tweety53/agents/stats/internal/config"
	"github.com/tweety53/agents/stats/internal/records"
	"github.com/tweety53/agents/stats/internal/store"
)

// dispatchRecord is fakeStore's stand-in for a dispatches row; the owning
// identity sits beside the row (as stageRunRecord does for a stage run).
type dispatchRecord struct {
	dispatch   records.Dispatch
	projectKey string
	changeName string
}

// findingRecord is fakeStore's stand-in for a findings row.
type findingRecord struct {
	finding    records.Finding
	projectKey string
	changeName string
}

// RecordDispatch mirrors store.Store.RecordDispatch: seq is allocated per
// change, a replayed key returns its row, and an unknown change is ErrChangeNotFound.
func (f *fakeStore) RecordDispatch(_ context.Context, projectKey, change string, in records.Dispatch) (records.Dispatch, error) {
	f.recordCalls++
	if f.recordDispatchErr != nil {
		return records.Dispatch{}, f.recordDispatchErr
	}
	if _, ok := f.changes[changeKey(projectKey, change)]; !ok {
		return records.Dispatch{}, fmt.Errorf("%w: %s/%s", store.ErrChangeNotFound, projectKey, change)
	}

	// A key this change already recorded under the same session token is a replay.
	if in.Key != "" {
		for i := range f.dispatches {
			d := &f.dispatches[i]
			if d.projectKey == projectKey && d.changeName == change &&
				d.dispatch.Key == in.Key && d.dispatch.SessionToken == in.SessionToken {
				return d.dispatch, nil
			}
		}
	}

	seq := 0
	for _, d := range f.dispatches {
		if d.projectKey == projectKey && d.changeName == change && d.dispatch.Seq > seq {
			seq = d.dispatch.Seq
		}
	}
	seq++

	f.nextDispatchID++
	out := in
	out.ID = f.nextDispatchID
	out.Seq = seq
	if len(out.Metrics) == 0 {
		out.Metrics = json.RawMessage(`{}`)
	}
	f.dispatches = append(f.dispatches, dispatchRecord{dispatch: out, projectKey: projectKey, changeName: change})
	return out, nil
}

// EndDispatch mirrors store.Store.EndDispatch: the row is found by session
// token and key (else ErrDispatchNotFound); an empty AgentID never clears the
// one begin recorded.
func (f *fakeStore) EndDispatch(_ context.Context, projectKey, change string, in records.DispatchEnd) (records.Dispatch, error) {
	f.recordCalls++
	for i := range f.dispatches {
		d := &f.dispatches[i]
		if d.projectKey == projectKey && d.changeName == change &&
			d.dispatch.Key == in.Key && d.dispatch.SessionToken == in.SessionToken {
			endedAt := in.EndedAt
			d.dispatch.CommitSHA = in.CommitSHA
			d.dispatch.Outcome = in.Outcome
			d.dispatch.EndedAt = &endedAt
			if in.AgentID != "" {
				d.dispatch.AgentID = in.AgentID
			}
			return d.dispatch, nil
		}
	}
	return records.Dispatch{}, fmt.Errorf("%w: %s/%s key %q", store.ErrDispatchNotFound, projectKey, change, in.Key)
}

// UpsertFinding mirrors store.Store.UpsertFinding: a ref is unique per
// change; the boolean reports insert (201) versus replace (200).
func (f *fakeStore) UpsertFinding(_ context.Context, projectKey, change string, in records.Finding) (records.Finding, bool, error) {
	f.recordCalls++
	if f.upsertFindingErr != nil {
		return records.Finding{}, false, f.upsertFindingErr
	}
	if _, ok := f.changes[changeKey(projectKey, change)]; !ok {
		return records.Finding{}, false, fmt.Errorf("%w: %s/%s", store.ErrChangeNotFound, projectKey, change)
	}

	for i := range f.findings {
		r := &f.findings[i]
		if r.projectKey == projectKey && r.changeName == change && r.finding.Ref == in.Ref {
			r.finding = in
			return in, false, nil
		}
	}
	// A bare withdrawn is refused as the real store refuses it.
	if rest, ok := strings.CutPrefix(in.Status, "withdrawn"); ok && strings.TrimSpace(rest) == "" {
		return records.Finding{}, false, fmt.Errorf("%w: %s in %s/%s", store.ErrWithdrawnReasonMissing, in.Ref, projectKey, change)
	}
	f.findings = append(f.findings, findingRecord{finding: in, projectKey: projectKey, changeName: change})
	return in, true, nil
}

// SetFindingStatus rewrites one finding's status, ErrFindingNotFound for an unknown ref.
func (f *fakeStore) SetFindingStatus(_ context.Context, projectKey, change, ref, status string) error {
	f.recordCalls++
	if f.setFindingStatusErr != nil {
		return f.setFindingStatusErr
	}
	// Judged before existence, in the real store's order.
	if rest, ok := strings.CutPrefix(status, "withdrawn"); ok && strings.TrimSpace(rest) == "" {
		return fmt.Errorf("%w: %s in %s/%s", store.ErrWithdrawnReasonMissing, ref, projectKey, change)
	}
	for i := range f.findings {
		r := &f.findings[i]
		if r.projectKey == projectKey && r.changeName == change && r.finding.Ref == ref {
			r.finding.Status = status
			return nil
		}
	}
	return fmt.Errorf("%w: %s in %s/%s", store.ErrFindingNotFound, ref, projectKey, change)
}

// RunRecord returns the change's record ordered as store.RunRecord does:
// dispatches by seq, findings by the digits of their ref.
func (f *fakeStore) RunRecord(_ context.Context, projectKey, change string) (records.Run, error) {
	f.recordCalls++
	if f.runRecordErr != nil {
		return records.Run{}, f.runRecordErr
	}
	if _, ok := f.changes[changeKey(projectKey, change)]; !ok {
		return records.Run{}, fmt.Errorf("%w: %s/%s", store.ErrChangeNotFound, projectKey, change)
	}

	out := records.Run{Change: change}
	for _, d := range f.dispatches {
		if d.projectKey == projectKey && d.changeName == change {
			out.Dispatches = append(out.Dispatches, d.dispatch)
		}
	}
	for _, r := range f.findings {
		if r.projectKey == projectKey && r.changeName == change {
			out.Findings = append(out.Findings, r.finding)
		}
	}
	for _, p := range f.passes {
		if p.projectKey == projectKey && p.changeName == change {
			out.Passes = append(out.Passes, p.pass)
		}
	}
	sort.Slice(out.Dispatches, func(i, j int) bool { return out.Dispatches[i].Seq < out.Dispatches[j].Seq })
	sort.Slice(out.Findings, func(i, j int) bool { return refLess(out.Findings[i].Ref, out.Findings[j].Ref) })
	sort.Slice(out.Passes, func(i, j int) bool { return passOrderLess(out.Passes[i], out.Passes[j]) })
	return out, nil
}

// passOrderLess orders the pass-log rows the way
// store.RunRecord's ORDER BY does: by round, then row id.
func passOrderLess(a, b records.Pass) bool {
	if a.Round != b.Round {
		return a.Round < b.Round
	}
	return a.ID < b.ID
}

// refLess orders refs by their digits (F2 before F10), digitless refs last.
func refLess(a, b string) bool {
	na, aHasDigits := refDigits(a)
	nb, bHasDigits := refDigits(b)
	switch {
	case aHasDigits && bHasDigits && na != nb:
		return na < nb
	case aHasDigits != bHasDigits:
		return aHasDigits
	default:
		return a < b
	}
}

// refDigits reads the digits a ref carries as one number, reporting
// whether it carried any at all.
func refDigits(ref string) (int, bool) {
	var digits strings.Builder
	for _, r := range ref {
		if r >= '0' && r <= '9' {
			digits.WriteRune(r)
		}
	}
	if digits.Len() == 0 {
		return 0, false
	}
	n, err := strconv.Atoi(digits.String())
	if err != nil {
		return 0, false
	}
	return n, true
}

// RolePairs is the roles table the dispatch write checks a role against: the
// thirteen roles of the roles table.
func (f *fakeStore) RolePairs(context.Context) (map[string]store.RolePolicy, error) {
	out := map[string]store.RolePolicy{}
	for _, r := range []string{"decider", "designer", "explorer", "fixer", "general", "graph-checker", "implementer", "operator-asked",
		"pair-judge", "panel-rerun", "panel-reviewer", "planner", "qa-tester", "self-review-pass", "visual-verifier"} {
		out[r] = store.RolePolicy{}
	}
	return out, nil
}

// --- decisions ---

// decisionRecord is fakeStore's stand-in for a decisions row.
type decisionRecord struct {
	decision   records.Decision
	projectKey string
	changeName string
}

func (f *fakeStore) StageCompleted(_ context.Context, _, _, key string) (bool, error) {
	f.recordCalls++
	if f.stageCompletedErr != nil {
		return false, f.stageCompletedErr
	}
	if f.stageCompletedKeys != nil {
		return f.stageCompletedKeys[key], nil
	}
	return f.stageCompleted, nil
}

func (f *fakeStore) ProjectRoots(_ context.Context) ([]store.ProjectRoot, error) {
	if f.projectRootsErr != nil {
		return nil, f.projectRootsErr
	}
	return f.projectRoots, nil
}

// passRecord is fakeStore's stand-in for a panel_passes row.
type passRecord struct {
	pass       records.Pass
	projectKey string
	changeName string
}

// RecordPass mirrors store.Store.RecordPass: append-only; an unknown change is ErrChangeNotFound.
func (f *fakeStore) RecordPass(_ context.Context, projectKey, change string, in records.Pass) (records.Pass, error) {
	f.recordCalls++
	if f.recordPassErr != nil {
		return records.Pass{}, f.recordPassErr
	}
	if _, ok := f.changes[changeKey(projectKey, change)]; !ok {
		return records.Pass{}, fmt.Errorf("%w: %s/%s", store.ErrChangeNotFound, projectKey, change)
	}
	f.nextPassID++
	out := in
	out.ID = f.nextPassID
	f.passes = append(f.passes, passRecord{pass: out, projectKey: projectKey, changeName: change})
	return out, nil
}

// RecordDecision mirrors store.Store.RecordDecision: a repeat session token
// replaces (created=false), any other write inserts.
func (f *fakeStore) RecordDecision(_ context.Context, projectKey, change string, in records.Decision) (records.Decision, bool, error) {
	f.recordCalls++
	if f.recordDecisionErr != nil {
		return records.Decision{}, false, f.recordDecisionErr
	}
	if _, ok := f.changes[changeKey(projectKey, change)]; !ok {
		return records.Decision{}, false, fmt.Errorf("%w: %s/%s", store.ErrChangeNotFound, projectKey, change)
	}

	for i := range f.decisions {
		d := &f.decisions[i]
		if d.projectKey == projectKey && d.changeName == change && d.decision.SessionToken == in.SessionToken {
			d.decision.Decision = in.Decision
			return d.decision, false, nil
		}
	}
	f.nextDecisionID++
	out := in
	out.ID = f.nextDecisionID
	f.decisions = append(f.decisions, decisionRecord{decision: out, projectKey: projectKey, changeName: change})
	return out, true, nil
}

// ListDecisions mirrors store.Store.ListDecisions' ordering: newest first.
func (f *fakeStore) ListDecisions(_ context.Context, projectKey, change string) ([]records.Decision, error) {
	f.recordCalls++
	if f.listDecisionsErr != nil {
		return nil, f.listDecisionsErr
	}
	var out []records.Decision
	for i := len(f.decisions) - 1; i >= 0; i-- {
		d := f.decisions[i]
		if d.projectKey == projectKey && d.changeName == change {
			out = append(out, d.decision)
		}
	}
	return out, nil
}

// --- test helpers ---

// recordTestServer returns a server backed by a fake that already knows
// about project/change, which every record route resolves against.
func recordTestServer(t *testing.T, project, change string) (*inprocServer, *fakeStore) {
	t.Helper()
	fs := newFakeStore()
	fs.changes[changeKey(project, change)] = store.Change{ProjectKey: project, Name: change, State: store.StateInProgress}
	return newTestServer(t, fs), fs
}

func recordsPath(project, change string) string {
	return "/api/v1/records/" + project + "/" + change
}

// dispatchKeys is a valid key of each role the tests dispatch.
var dispatchKeys = map[string]string{"implementer": "task-3", "fixer": "fix-1", "panel-reviewer": "panel-1-primary"}

// dispatchBody is the wire body a dispatch POST carries: every field the
// dispatcher knows at close, with seq deliberately absent -- the store
// allocates it.
func dispatchBody(role, model string) map[string]any {
	return map[string]any{
		"taskId":       "3",
		"role":         role,
		"model":        model,
		"key":          dispatchKeys[role],
		"commitSha":    "abc1234",
		"outcome":      "completed",
		"sessionToken": "mf-record-api",
		"startedAt":    time.Date(2026, 8, 22, 9, 0, 0, 0, time.UTC).Format(time.RFC3339),
	}
}

// dispatchEndBody is the wire body a dispatch-end POST carries: the two
// fields that name the row, and the three that close it.
func dispatchEndBody(key string) map[string]any {
	return map[string]any{
		"sessionToken": "mf-record-api",
		"key":          key,
		"commitSha":    "def5678",
		"outcome":      "completed",
		"endedAt":      time.Date(2026, 8, 22, 9, 30, 0, 0, time.UTC).Format(time.RFC3339),
	}
}

// findingBody is the wire body a finding POST carries.
func findingBody(ref string, round int, status string) map[string]any {
	return map[string]any{
		"ref":      ref,
		"round":    round,
		"slot":     "principles",
		"severity": "important",
		"note":     "the handler swallows the decode error",
		"status":   status,
	}
}

// findingWith is findingBody("F1", 0, "open") carrying severity.
func findingWith(severity string) map[string]any {
	b := findingBody("F1", 0, "open")
	b["severity"] = severity
	return b
}

// A finding's severity is stored lowercase, whichever case the caller wrote.
func TestFindingSeverityIsStoredLowercase(t *testing.T) {
	t.Parallel()
	ts, fs := recordTestServer(t, "proj", "kan-1")
	recPost(t, ts, "/findings", findingWith("Important"), http.StatusCreated)
	if len(fs.findings) != 1 || fs.findings[0].finding.Severity != "important" {
		t.Errorf("stored findings = %+v, want one with severity important", fs.findings)
	}
}

// decisionBody is the wire body a decision POST carries: a session token
// and the whole `## Decision` block as opaque JSON.
func decisionBody(sessionToken, decisionJSON string) map[string]any {
	return map[string]any{
		"sessionToken": sessionToken,
		"decision":     json.RawMessage(decisionJSON),
	}
}

// patchJSON sends body as a PATCH and returns the status and raw body --
// the PATCH counterpart to postJSON above, which net/http has no
// one-call helper for.
func patchJSON(t *testing.T, url string, body any) (int, []byte) {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal request body: %v", err)
	}
	resp, respBody := patchRaw(t, url, string(raw))
	return resp.StatusCode, respBody
}

// patchRaw sends body verbatim as a PATCH, so a test can send something
// json.Marshal would never produce.
func patchRaw(t *testing.T, url, body string) (*http.Response, []byte) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPatch, url, strings.NewReader(body))
	if err != nil {
		t.Fatalf("build PATCH %s: %v", url, err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("PATCH %s: %v", url, err)
	}
	defer resp.Body.Close()
	return resp, readBody(t, resp)
}

// postRaw sends body verbatim, so a test can send a body that is not valid
// JSON at all -- which json.Marshal could not produce.
func postRaw(t *testing.T, url, body string) (int, []byte) {
	t.Helper()
	resp, err := http.Post(url, "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("POST %s: %v", url, err)
	}
	defer resp.Body.Close()
	return resp.StatusCode, readBody(t, resp)
}

// getRaw returns the whole response, headers included -- doGet returns
// only the status and body, and the daemon-header case needs the headers.
func getRaw(t *testing.T, url string) (*http.Response, []byte) {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer resp.Body.Close()
	return resp, readBody(t, resp)
}

// --- dispatches, findings, the record ---

// recPost POSTs body under the record route and fails unless it answers want.
func recPost(t *testing.T, ts *inprocServer, route string, body any, want int) []byte {
	t.Helper()
	resp, b := postJSON(t, ts.URL+recordsPath("proj", "kan-1")+route, body)
	if resp.StatusCode != want {
		t.Fatalf("POST %s = %d (%s), want %d", route, resp.StatusCode, b, want)
	}
	return b
}

func decodeBody[T any](t *testing.T, b []byte) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatalf("decode %s: %v", b, err)
	}
	return v
}

// A dispatch is created (201) with a store-allocated seq, and a begin
// replayed under the same key records one row, not two.
func TestRecordDispatchRoute(t *testing.T) {
	t.Parallel()
	ts, fs := recordTestServer(t, "proj", "kan-1")
	first := decodeBody[records.Dispatch](t, recPost(t, ts, "/dispatches", dispatchBody("implementer", "opus"), http.StatusCreated))
	if first.Seq != 1 || first.ID == 0 || first.Role != "implementer" || first.Model != "opus" || first.TaskID != "3" || first.CommitSHA != "abc1234" {
		t.Errorf("response = %+v, want seq 1, a row id and the recorded intent", first)
	}
	replayed := decodeBody[records.Dispatch](t, recPost(t, ts, "/dispatches", dispatchBody("implementer", "opus"), http.StatusCreated))
	if replayed.ID != first.ID || replayed.Seq != first.Seq || len(fs.dispatches) != 1 {
		t.Errorf("replay = %d/seq %d with %d rows, want the original %d/seq %d only", replayed.ID, replayed.Seq, len(fs.dispatches), first.ID, first.Seq)
	}
	next := decodeBody[records.Dispatch](t, recPost(t, ts, "/dispatches", dispatchBody("panel-reviewer", "sonnet"), http.StatusCreated))
	if next.Seq != 2 || len(fs.dispatches) != 2 {
		t.Errorf("second seq = %d with %d rows, want 2 and 2", next.Seq, len(fs.dispatches))
	}
	if next.Kind != "panel" || next.Round == nil || *next.Round != 1 || next.Slot != "primary" {
		t.Errorf("panel row = %+v, want kind panel, round 1 and slot primary from its key", next)
	}
	body := dispatchBody("fixer", "opus")
	body["key"] = "recommit-7-2" // the body's own task is 3
	if got := decodeBody[records.Dispatch](t, recPost(t, ts, "/dispatches", body, http.StatusCreated)); got.Kind != "recommit" || got.TaskID != "7" {
		t.Errorf("recommit row = %+v, want kind recommit and task 7 from its key", got)
	}
	body["key"] = "panel-fix-1-2"
	if got := decodeBody[records.Dispatch](t, recPost(t, ts, "/dispatches", body, http.StatusCreated)); got.Kind != "panel-fix" || got.Part != "2" {
		t.Errorf("chunked panel fix row = %+v, want kind panel-fix and part 2 from its key", got)
	}
}

// Caller mistakes answer 400 (never the 500 the client would journal for a
// replay that cannot succeed) and, except the store's own agent-id refusal,
// before the store is touched.
func TestRecordRoutesRefuseBadRequests(t *testing.T) {
	t.Parallel()
	ts, fs := recordTestServer(t, "proj", "kan-1")
	keyed := func(role, key string) map[string]any {
		b := dispatchBody(role, "opus")
		b["key"] = key
		return b
	}
	for _, tc := range []struct {
		name, route string
		body        any
		has         string
	}{
		{"dispatch, not JSON", "/dispatches", `{"role":`, ""},
		{"dispatch, an unknown field", "/dispatches", `{"role":"implementer","model":"opus","startedAt":"2026-08-22T09:00:00Z","spent":3}`, ""},
		{"finding, not JSON", "/findings", `{"ref":`, ""},
		{"finding, an unknown field", "/findings", `{"ref":"F1","round":0,"slot":"principles","severity":"important","note":"n","status":"open","blame":"me"}`, ""},
		{"dispatch without a model", "/dispatches", dispatchBody("implementer", ""), "both required"},
		{"another role's key", "/dispatches", keyed("implementer", "fix-1"), "task-"},
		{"an invented key", "/dispatches", keyed("fixer", "panel-fix-3-be"), "panel-fix-"},
		{"a retired slot", "/dispatches", keyed("panel-reviewer", "panel-1-principles"), "use panel-"},
		{"no key", "/dispatches", keyed("implementer", ""), "task-"},
		{"verifier role", "/dispatches", dispatchBody("verifier", "opus"), "not a role of the roles table"},
		{"legacy reviewer role", "/dispatches", dispatchBody("reviewer", "opus"), "not a role of the roles table"},
		{"finding severity High", "/findings", findingWith("High"), "not critical, important or minor"},
		{"end without a key", "/dispatches/end", map[string]any{"sessionToken": "mf-record-api"}, ""},
		{"end without a session token", "/dispatches/end", map[string]any{"key": "task-3-implementer"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var status int
			var body []byte
			if raw, ok := tc.body.(string); ok {
				status, body = postRaw(t, ts.URL+recordsPath("proj", "kan-1")+tc.route, raw)
			} else {
				var resp *http.Response
				resp, body = postJSON(t, ts.URL+recordsPath("proj", "kan-1")+tc.route, tc.body)
				status = resp.StatusCode
			}
			if status != http.StatusBadRequest || !strings.Contains(string(body), tc.has) {
				t.Errorf("POST %s = %d (%s), want 400 containing %q", tc.route, status, body, tc.has)
			}
		})
	}
	if fs.recordCalls != 0 {
		t.Errorf("the store was called %d times, want 0", fs.recordCalls)
	}

	fs.recordDispatchErr = fmt.Errorf("%w: %q is a placeholder word", store.ErrAgentIDInvalid, "pending")
	body := dispatchBody("implementer", "opus")
	body["agentId"] = "pending"
	recPost(t, ts, "/dispatches", body, http.StatusBadRequest)
}

// A begin or end naming no instant is stamped at the write; a supplied
// instant is kept (the replay override).
func TestDispatchRouteStampsAZeroInstant(t *testing.T) {
	t.Parallel()
	ts, fs := recordTestServer(t, "proj", "kan-1")
	body := dispatchBody("implementer", "opus")
	delete(body, "startedAt")
	recPost(t, ts, "/dispatches", body, http.StatusCreated)
	if started := fs.dispatches[0].dispatch.StartedAt; started.IsZero() || time.Since(started) > time.Minute {
		t.Errorf("stamped startedAt = %s, want an instant near the write", started)
	}
	supplied := time.Date(2026, 8, 22, 9, 0, 0, 0, time.UTC)
	override := dispatchBody("panel-reviewer", "sonnet")
	override["startedAt"] = supplied.Format(time.RFC3339)
	recPost(t, ts, "/dispatches", override, http.StatusCreated)
	if got := fs.dispatches[1].dispatch.StartedAt; !got.Equal(supplied) {
		t.Errorf("supplied startedAt = %s, want %s kept", got, supplied)
	}

	end := dispatchEndBody("task-3")
	delete(end, "endedAt")
	recPost(t, ts, "/dispatches/end", end, http.StatusOK)
	closed := fs.dispatches[0].dispatch
	if closed.EndedAt == nil || time.Since(*closed.EndedAt) > time.Minute || closed.StartedAt.IsZero() {
		t.Errorf("stamped close = %+v, want an endedAt near the write and startedAt kept", closed)
	}
}

// An end finds the row its begin opened by session token and key (200, the
// same row); an unknown key is 404, never a 500.
func TestEndDispatchRouteClosesTheRowItsBeginOpened(t *testing.T) {
	t.Parallel()
	ts, _ := recordTestServer(t, "proj", "kan-1")
	opened := decodeBody[records.Dispatch](t, recPost(t, ts, "/dispatches", dispatchBody("implementer", "opus"), http.StatusCreated))
	closed := decodeBody[records.Dispatch](t, recPost(t, ts, "/dispatches/end", dispatchEndBody("task-3"), http.StatusOK))
	if closed.ID != opened.ID || closed.Seq != opened.Seq || closed.EndedAt == nil || closed.CommitSHA != "def5678" || closed.Outcome != "completed" {
		t.Errorf("closed = %+v, want the opened row %d/seq %d closed with def5678/completed", closed, opened.ID, opened.Seq)
	}
	recPost(t, ts, "/dispatches/end", dispatchEndBody("task-9-nobody"), http.StatusNotFound)
}

// An agentId given only at end reaches the row; an end omitting it never
// clears the one begin recorded.
func TestDispatchEndAgentID(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, begin, end, want string }{
		{"given at end", "", "agent-example0001", "agent-example0001"},
		{"omitted at end", "agent-begin00001", "", "agent-begin00001"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ts, _ := recordTestServer(t, "proj", "kan-1")
			begin := dispatchBody("implementer", "opus")
			if tc.begin != "" {
				begin["agentId"] = tc.begin
			}
			recPost(t, ts, "/dispatches", begin, http.StatusCreated)
			end := dispatchEndBody("task-3")
			if tc.end != "" {
				end["agentId"] = tc.end
			}
			if got := decodeBody[records.Dispatch](t, recPost(t, ts, "/dispatches/end", end, http.StatusOK)).AgentID; got != tc.want {
				t.Errorf("AgentID = %q, want %q", got, tc.want)
			}
		})
	}
}

// An end naming no instant on a row with a launched agent's id closes at that
// agent's last transcript write; a supplied instant wins and the agent is not asked.
func TestEndDispatchRouteTakesAStampedRowsEndFromItsAgent(t *testing.T) {
	t.Parallel()
	fs := newFakeStore()
	fs.changes[changeKey("proj", "kan-1")] = store.Change{ProjectKey: "proj", Name: "kan-1", State: store.StateInProgress}
	finished := time.Date(2026, 8, 22, 9, 5, 0, 0, time.UTC)
	asked := 0
	srv, err := api.New(config.Config{Host: "127.0.0.1", Port: 0, DSN: "unused"}, fs, fs, fs, fs, nil,
		api.ServerConfig{AgentEnd: func(agentID string) (time.Time, bool) {
			asked++
			return finished, agentID == "a-slot"
		}})
	if err != nil {
		t.Fatalf("api.New: %v", err)
	}
	ts := newInprocServer(t, srv.Handler())
	t.Cleanup(ts.Close)

	begin := dispatchBody("panel-reviewer", "opus")
	begin["agentId"] = "a-slot"
	recPost(t, ts, "/dispatches", begin, http.StatusCreated)
	end := dispatchEndBody("panel-1-primary")
	delete(end, "endedAt")
	recPost(t, ts, "/dispatches/end", end, http.StatusOK)
	if got := fs.dispatches[0].dispatch.EndedAt; got == nil || !got.Equal(finished) {
		t.Errorf("endedAt = %v, want the agent's last write %s", got, finished)
	}
	supplied := time.Date(2026, 8, 22, 9, 7, 0, 0, time.UTC)
	end["endedAt"] = supplied.Format(time.RFC3339)
	asked = 0
	recPost(t, ts, "/dispatches/end", end, http.StatusOK)
	if got := fs.dispatches[0].dispatch.EndedAt; got == nil || !got.Equal(supplied) || asked != 0 {
		t.Errorf("endedAt = %v after %d agent reads, want the supplied %s and none", got, asked, supplied)
	}
}

// A finding upsert answers 201 on insert and 200 on replace (one row either
// way); a status patch of an unknown ref is 404, not the generic 500.
func TestFindingRoutes(t *testing.T) {
	t.Parallel()
	ts, fs := recordTestServer(t, "proj", "kan-1")
	recPost(t, ts, "/findings", findingBody("F1", 0, "open"), http.StatusCreated)
	restated := findingBody("F1", 1, "open")
	restated["note"] = "restated after the fix round"
	got := decodeBody[records.Finding](t, recPost(t, ts, "/findings", restated, http.StatusOK))
	if got.Note != restated["note"] || got.Round != 1 || len(fs.findings) != 1 {
		t.Errorf("response = %+v with %d rows, want the second write's values in one row", got, len(fs.findings))
	}
	base := ts.URL + recordsPath("proj", "kan-1") + "/findings/"
	for ref, want := range map[string]int{"F1": http.StatusNoContent, "F9": http.StatusNotFound} {
		if status, body := patchJSON(t, base+ref, map[string]any{"status": "fixed"}); status != want {
			t.Errorf("PATCH %s = %d (%s), want %d", ref, status, body, want)
		}
	}
}

// The record lists dispatches by seq and findings by numeric ref (F10 after F2).
func TestRunRecordRouteReturnsDispatchesAndFindingsInOrder(t *testing.T) {
	t.Parallel()
	ts, _ := recordTestServer(t, "proj", "kan-1")
	for _, role := range []string{"implementer", "panel-reviewer", "fixer"} {
		recPost(t, ts, "/dispatches", dispatchBody(role, "opus"), http.StatusCreated)
	}
	for _, ref := range []string{"F10", "F2", "F1"} {
		recPost(t, ts, "/findings", findingBody(ref, 0, "open"), http.StatusCreated)
	}
	code, body := doGet(t, ts, recordsPath("proj", "kan-1"))
	if code != http.StatusOK {
		t.Fatalf("GET record = %d (%s), want 200", code, body)
	}
	got := decodeBody[records.Run](t, []byte(body))
	served := decodeBody[struct {
		Dispatches []struct{ Label, Kind, Slot string }
	}](t, []byte(body)).Dispatches
	if want := "[{Implementing task 3 task } {Code review round 1: primary panel primary} {Fixing defect, round 1 fix }]"; fmt.Sprint(served) != want {
		t.Errorf("served dispatches = %v, want %s", served, want)
	}
	var seqs []int
	for _, d := range got.Dispatches {
		seqs = append(seqs, d.Seq)
	}
	var refs []string
	for _, f := range got.Findings {
		refs = append(refs, f.Ref)
	}
	if got.Change != "kan-1" || fmt.Sprint(seqs) != "[1 2 3]" || fmt.Sprint(refs) != "[F1 F2 F10]" {
		t.Errorf("change %q seqs %v refs %v, want kan-1 [1 2 3] [F1 F2 F10]", got.Change, seqs, refs)
	}
}

// Every record route answers with the header internal/client reads; without it
// the client would journal every call as "not the daemon".
func TestRecordRoutesCarryTheDaemonHeader(t *testing.T) {
	t.Parallel()
	ts, _ := recordTestServer(t, "proj", "kan-1")
	base := ts.URL + recordsPath("proj", "kan-1")
	check := func(route string, resp *http.Response, want int, body []byte) {
		t.Helper()
		if resp.StatusCode != want {
			t.Fatalf("%s = %d (%s), want %d", route, resp.StatusCode, body, want)
		}
		if got := resp.Header.Get(api.DaemonHeader); got != api.DaemonHeaderValue {
			t.Errorf("%s: %s header = %q, want %q", route, api.DaemonHeader, got, api.DaemonHeaderValue)
		}
	}
	resp, body := postJSON(t, base+"/dispatches", dispatchBody("implementer", "opus"))
	check("POST /dispatches", resp, http.StatusCreated, body)
	resp, body = postJSON(t, base+"/findings", findingBody("F1", 0, "open"))
	check("POST /findings", resp, http.StatusCreated, body)
	resp, body = patchRaw(t, base+"/findings/F1", `{"status":"fixed"}`)
	check("PATCH /findings/{ref}", resp, http.StatusNoContent, body)
	resp, body = getRaw(t, base)
	check("GET the record", resp, http.StatusOK, body)
}

// --- decisions ---

// A decision is keyed by session token: a second write under the same token
// replaces (201 then 200, one row), and the list is newest first.
func TestDecisionRoutes(t *testing.T) {
	t.Parallel()
	ts, fs := recordTestServer(t, "proj", "kan-1")
	recPost(t, ts, "/decisions", decisionBody("mf-decide-1", `{"class":"small"}`), http.StatusCreated)
	got := decodeBody[records.Decision](t, recPost(t, ts, "/decisions", decisionBody("mf-decide-1", `{"class":"regular"}`), http.StatusOK))
	if string(got.Decision) != `{"class":"regular"}` || len(fs.decisions) != 1 {
		t.Errorf("response decision = %s with %d rows, want the second write in one row", got.Decision, len(fs.decisions))
	}
	recPost(t, ts, "/decisions", decisionBody("mf-decide-2", `{"class":"big"}`), http.StatusCreated)
	status, body := doGet(t, ts, recordsPath("proj", "kan-1")+"/decisions")
	if status != http.StatusOK {
		t.Fatalf("GET decisions = %d (%s), want 200", status, body)
	}
	list := decodeBody[[]records.Decision](t, []byte(body))
	if len(list) != 2 || list[0].SessionToken != "mf-decide-2" || list[1].SessionToken != "mf-decide-1" {
		t.Errorf("decisions = %+v, want newest (mf-decide-2) first", list)
	}
}

// Empty session token, missing decision and empty pass note are 400 before the store.
func TestRecordRoutesRefuseEmptyBodies(t *testing.T) {
	t.Parallel()
	ts, fs := recordTestServer(t, "proj", "kan-1")
	noDecision := decisionBody("mf-decide-1", `{"class":"small"}`)
	delete(noDecision, "decision")
	for name, tc := range map[string]struct {
		route string
		body  map[string]any
	}{
		"empty sessionToken": {"/decisions", decisionBody("", `{"class":"small"}`)},
		"empty decision":     {"/decisions", noDecision},
		"empty pass note":    {"/passes", map[string]any{"round": 0, "note": ""}},
	} {
		t.Run(name, func(t *testing.T) {
			recPost(t, ts, tc.route, tc.body, http.StatusBadRequest)
		})
	}
	if fs.recordCalls != 0 {
		t.Errorf("the store was reached %d times for a refused body", fs.recordCalls)
	}
}

// decisionWithModels is a full sdd-shaped decision body whose five model
// fields carry the given values, in path order: implementer, fixer,
// panel.dispatches[0], panel.rerun_dispatch, extra_dispatch.
func decisionWithModels(impl, fixer, dispatch, rerun, extra string) string {
	return fmt.Sprintf(`{"class":"big","execution":"sdd",`+
		`"implementer":{"model":%q,"effort":"medium","reason":"r"},`+
		`"fixer":{"model":%q,"effort":"medium","reason":"r"},`+
		`"panel":{"roster":[{"slot":"primary"}],"dispatches":[{"model":%q,"effort":"high","slots":["primary"],"reason":"r"}],`+
		`"rerun_dispatch":{"model":%q,"effort":"low","reason":"r"}},`+
		`"extra_dispatch":{"slots":["test-sanity"],"model":%q,"effort":"medium","reason":"r"}}`,
		impl, fixer, dispatch, rerun, extra)
}

// A micro decision's string-valued pairs carry no model and pass, as does a
// full sdd body; fable is accepted on a panel.dispatches[] pair.
func TestRecordDecisionAcceptsRecordedBodies(t *testing.T) {
	t.Parallel()
	for name, body := range map[string]string{
		"micro":    `{"class":"micro","execution":"inline","implementer":"skipped — inline","fixer":"skipped — inline","panel":"default"}`,
		"full sdd": decisionWithModels("opus", "sonnet", "opus", "sonnet", "sonnet"),
		"fable":    decisionWithModels("opus", "opus", "fable", "sonnet", "sonnet"),
	} {
		t.Run(name, func(t *testing.T) {
			_, fs := recordTestServer(t, "proj", "kan-1")
			_, created, err := api.ApplyDecisionRecord(context.Background(), fs, "proj", "kan-1",
				records.Decision{SessionToken: "mf-decide-1", Decision: json.RawMessage(body)})
			if err != nil {
				t.Fatalf("ApplyDecisionRecord: %v", err)
			}
			if !created || len(fs.decisions) != 1 {
				t.Errorf("created = %v, decisions = %d, want one recorded row", created, len(fs.decisions))
			}
		})
	}
}

// The pass log appends a row per call (201) and the run record carries the
// passes back in order.
func TestRecordPanelPassRoute(t *testing.T) {
	t.Parallel()
	ts, fs := recordTestServer(t, "proj", "kan-1")
	recPost(t, ts, "/passes", map[string]any{"round": 0, "note": "roster: compact — 60"}, http.StatusCreated)
	recPost(t, ts, "/passes", map[string]any{"round": 1, "note": "not re-run"}, http.StatusCreated)
	status, runBody := doGet(t, ts, recordsPath("proj", "kan-1"))
	if status != http.StatusOK {
		t.Fatalf("GET run record = %d (%s), want 200", status, runBody)
	}
	got := decodeBody[records.Run](t, []byte(runBody))
	if len(fs.passes) != 2 || len(got.Passes) != 2 || got.Passes[0].Round != 0 || got.Passes[1].Round != 1 {
		t.Errorf("store %d passes, record %+v, want round 0 then 1", len(fs.passes), got.Passes)
	}
}

// A status PATCH lands the status; a bare withdrawn is 409, never the
// 500 the client would journal for a replay that cannot succeed.
func TestSetFindingStatusRoute(t *testing.T) {
	t.Parallel()
	ts, fs := recordTestServer(t, "proj", "kan-1")
	recPost(t, ts, "/findings", findingBody("F1", 0, "open"), http.StatusCreated)
	url := ts.URL + recordsPath("proj", "kan-1") + "/findings/F1"
	for _, tc := range []struct {
		body       map[string]any
		want       int
		wantStatus string
	}{
		{map[string]any{"status": "fixed"}, http.StatusNoContent, "fixed"},
		{map[string]any{"status": "withdrawn"}, http.StatusConflict, "fixed"},
	} {
		if status, body := patchJSON(t, url, tc.body); status != tc.want {
			t.Fatalf("PATCH %v = %d (%s), want %d", tc.body, status, body, tc.want)
		}
		if got := fs.findings[0].finding.Status; got != tc.wantStatus {
			t.Errorf("after PATCH %v status = %q, want %q", tc.body, got, tc.wantStatus)
		}
	}
}

// BeginRequest mirrors store.Store.BeginRequest's contract: a non-positive
// n is store.ErrInvalidRequest, an unknown change store.ErrChangeNotFound,
// and a second begin keeps a stored title an empty one would blank.
func (f *fakeStore) BeginRequest(_ context.Context, projectKey, change string, in records.RequestBegin) (records.Request, error) {
	f.recordCalls++
	if in.N <= 0 {
		return records.Request{}, fmt.Errorf("%w: n must be positive", store.ErrInvalidRequest)
	}
	key := changeKey(projectKey, change)
	if _, ok := f.changes[key]; !ok {
		return records.Request{}, fmt.Errorf("%w: %s/%s", store.ErrChangeNotFound, projectKey, change)
	}
	if f.requests == nil {
		f.requests = map[string]map[int]records.Request{}
	}
	if f.requests[key] == nil {
		f.requests[key] = map[int]records.Request{}
	}
	r := f.requests[key][in.N]
	if r.Title == "" && in.Title == "" {
		return records.Request{}, fmt.Errorf("%w: title is required", store.ErrInvalidRequest)
	}
	r.N = in.N
	if in.Title != "" {
		r.Title = in.Title
	}
	if in.BrainstormReason != "" {
		r.BrainstormReason = in.BrainstormReason
	}
	if in.ReceivedAt != nil && r.ReceivedAt.IsZero() {
		r.ReceivedAt = *in.ReceivedAt
	}
	r.State = "queued"
	f.requests[key][in.N] = r
	return r, nil
}

// EndRequest mirrors store.Store.EndRequest's outcome checks.
func (f *fakeStore) EndRequest(_ context.Context, projectKey, change string, in records.RequestEnd) (records.Request, error) {
	f.recordCalls++
	if in.N <= 0 || (in.Outcome != "landed" && in.Outcome != "handed-off" && in.Outcome != "answered" && in.Outcome != "dropped") {
		return records.Request{}, fmt.Errorf("%w: n %d outcome %q", store.ErrInvalidRequest, in.N, in.Outcome)
	}
	key := changeKey(projectKey, change)
	if _, ok := f.changes[key]; !ok {
		return records.Request{}, fmt.Errorf("%w: %s/%s", store.ErrChangeNotFound, projectKey, change)
	}
	if f.requests == nil {
		f.requests = map[string]map[int]records.Request{}
	}
	if f.requests[key] == nil {
		f.requests[key] = map[int]records.Request{}
	}
	r, ok := f.requests[key][in.N]
	if !ok {
		return records.Request{}, fmt.Errorf("%w: request %d was never begun", store.ErrInvalidRequest, in.N)
	}
	r.N, r.Outcome, r.CommitSHA, r.BaseSHA, r.PRURL, r.EndedAt, r.State = in.N, in.Outcome, in.CommitSHA, in.BaseSHA, in.PRURL, in.EndedAt, in.Outcome
	f.requests[key][in.N] = r
	return r, nil
}

// ListRequests reads a change's requests in n order, as the store does.
func (f *fakeStore) ListRequests(_ context.Context, projectKey, change string) ([]records.Request, error) {
	if f.listRequestsErr != nil {
		return nil, f.listRequestsErr
	}
	var out []records.Request
	for _, r := range f.requests[changeKey(projectKey, change)] {
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].N < out[j].N })
	return out, nil
}

// TestRequestRoutes pins the three request routes (KAN-1061): a begin and
// an end each answer 200 with the stored row, the list reads them back in
// n order, a store refusal of the record is a 400 and an unknown change a
// 404.
func TestRequestRoutes(t *testing.T) {
	t.Parallel()
	ts, _ := recordTestServer(t, "proj", "kan-1")
	base := ts.URL + recordsPath("proj", "kan-1") + "/requests"

	resp, body := postJSON(t, base, map[string]any{"n": 2, "title": "second", "receivedAt": "2026-10-30T10:00:00Z"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST requests = %d (%s), want 200", resp.StatusCode, body)
	}
	var got records.Request
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	if got.N != 2 || got.Title != "second" {
		t.Errorf("begin row = %+v, want n 2 titled second", got)
	}
	if resp, body := postJSON(t, base, map[string]any{"n": 1, "title": "first"}); resp.StatusCode != http.StatusOK {
		t.Fatalf("POST requests n=1 = %d (%s), want 200", resp.StatusCode, body)
	}

	resp, body = postJSON(t, base+"/end", map[string]any{"n": 1, "outcome": "landed", "commitSha": "abc1234", "baseSha": "def5678"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST requests/end = %d (%s), want 200", resp.StatusCode, body)
	}
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	if got.Outcome != "landed" || got.CommitSHA != "abc1234" || got.BaseSHA != "def5678" {
		t.Errorf("end row = %+v, want landed abc1234 on def5678", got)
	}
	const pr = "https://example.com/pull/7"
	if resp, body := postJSON(t, base+"/end", map[string]any{"n": 2, "outcome": "handed-off", "commitSha": "abc1234", "baseSha": "def5678", "prUrl": pr}); resp.StatusCode != http.StatusOK {
		t.Fatalf("POST requests/end handed-off = %d (%s), want 200", resp.StatusCode, body)
	}

	status, list := doGet(t, ts, recordsPath("proj", "kan-1")+"/requests")
	if status != http.StatusOK {
		t.Fatalf("GET requests = %d (%s), want 200", status, list)
	}
	var rows []records.Request
	if err := json.Unmarshal([]byte(list), &rows); err != nil {
		t.Fatalf("decode %s: %v", list, err)
	}
	if len(rows) != 2 || rows[0].N != 1 || rows[1].N != 2 || rows[0].Outcome != "landed" {
		t.Errorf("list = %+v, want requests 1 (landed) then 2", rows)
	}
	if !strings.Contains(string(list), `"prUrl":"`+pr+`"`) || rows[1].Outcome != "handed-off" {
		t.Errorf("list = %s, want request 2 handed-off with prUrl %s", list, pr)
	}

	for name, tc := range map[string]struct {
		url  string
		body map[string]any
		want int
	}{
		"begin n 0":       {base, map[string]any{"n": 0, "title": "t"}, http.StatusBadRequest},
		"end bad outcome": {base + "/end", map[string]any{"n": 1, "outcome": "merged"}, http.StatusBadRequest},
		"begin untitled":  {base, map[string]any{"n": 7}, http.StatusBadRequest},
		"end never begun": {base + "/end", map[string]any{"n": 9, "outcome": "answered"}, http.StatusBadRequest},
		"unknown change":  {ts.URL + recordsPath("proj", "nope") + "/requests", map[string]any{"n": 1, "title": "t"}, http.StatusNotFound},
		"end unknown":     {ts.URL + recordsPath("proj", "nope") + "/requests/end", map[string]any{"n": 1, "outcome": "answered"}, http.StatusNotFound},
	} {
		t.Run(name, func(t *testing.T) {
			resp, body := postJSON(t, tc.url, tc.body)
			if resp.StatusCode != tc.want {
				t.Errorf("POST = %d (%s), want %d", resp.StatusCode, body, tc.want)
			}
		})
	}
}
