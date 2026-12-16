package api_test

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tweety53/agents/stats/internal/api"
	"github.com/tweety53/agents/stats/internal/config"
	"github.com/tweety53/agents/stats/internal/records"
	"github.com/tweety53/agents/stats/internal/store"
)

// fakeStore implements api.ChangeStore in memory, so these tests need no PostgreSQL.
type fakeStore struct {
	changes map[string]store.Change

	getErr  error
	putErr  error
	listErr error

	// getDelay, when set, runs synchronously inside GetChange before it
	// returns -- used to hold a request in flight for the shutdown test.
	getDelay func()

	// --- projects bookkeeping (internal/api/projects_test.go's
	// fakeStore methods operate on these) ---
	projectRoots    []store.ProjectRoot
	projectRootsErr error

	// --- stage-mark bookkeeping (internal/api/stages_test.go's fakeStore
	// methods operate on these) ---
	stageRuns      []stageRunRecord
	nextStageRunID int64

	beginStageErr error
	// beginStageSuperseded, when set, is canned into every run BeginStage
	// returns as its SupersededRuns -- KAN-618's write-time warning needs a
	// fake that can report a supersession the real store produces.
	beginStageSuperseded []store.SupersededRun
	endStageErr          error
	mergeMetricsErr      error
	queryStageRunsErr    error

	// --- run-record bookkeeping (internal/api/records_test.go's fakeStore
	// methods operate on these) ---
	dispatches     []dispatchRecord
	findings       []findingRecord
	nextDispatchID int64

	recordDispatchErr   error
	upsertFindingErr    error
	setFindingStatusErr error
	runRecordErr        error

	// --- self-review findings (KAN-875, internal/api/selfreview_test.go's
	// fakeStore methods operate on these) ---
	selfReviewFindings []selfReviewFindingRecord

	// --- decision bookkeeping (internal/api/records_test.go's fakeStore
	// methods operate on these) ---
	decisions      []decisionRecord
	nextDecisionID int64

	// --- request bookkeeping (KAN-1061, internal/api/requests_test.go's
	// fakeStore methods operate on these), keyed by changeKey then n ---
	requests        map[string]map[int]records.Request
	listRequestsErr error

	// --- stage-completed bookkeeping (KAN-621, internal/api/
	// selfreview_test.go's fakeStore method operates on these) ---
	// stageCompleted and stageCompletedErr are what StageCompleted
	// answers: the bundle handler's read of whether a flow.review-panel
	// stage run completed for the change, the fact behind the
	// records-loss note.
	stageCompleted    bool
	stageCompletedErr error
	// stageCompletedKeys, when non-nil, answers per key instead of stageCompleted.
	stageCompletedKeys map[string]bool

	recordDecisionErr error
	listDecisionsErr  error

	// --- pass-log bookkeeping (KAN-331, internal/api/records_test.go's
	// fakeStore methods operate on these) ---
	passes     []passRecord
	nextPassID int64

	recordPassErr error

	// --- older-defect rows (internal/api/older_test.go's fakeStore
	// methods operate on these) ---
	older []olderRecord

	// recordCalls counts every call that reached one of the record
	// methods, so a test can assert that a request rejected on its way in
	// -- a body that did not decode -- never reached the store at all,
	// rather than merely that it was answered with a 400.
	recordCalls int

	// --- statistics bookkeeping (internal/api/stats_test.go's fakeStore
	// methods operate on these) ---
	liveStateBoard          []store.LiveStateRow
	liveStateBoardErr       error
	costPerChange           []store.CostPerChangeRow
	costPerChangeErr        error
	stageLeaderboard        []store.StageLeaderboardRow
	stageLeaderboardErr     error
	trendFinishedChanges    []store.TrendChange
	trendFinishedChangesErr error
	reviewers               []store.ReviewerRow
	reviewersErr            error

	// lastStatsProject records the project pointer passed to whichever
	// aggregation method a stats test just called, so a test can assert
	// the handler forwarded the project filter it parsed from the request
	// (TestProjectFilterRestrictsResults / TestNoProjectFilterAggregatesAcrossProjects)
	// without needing real per-project filtering logic in this fake.
	lastStatsProject *string

	// --- project display-name resolution (task 3's resolveProjectParam,
	// stats.go) --- projectKeysByDisplayName maps a display name to the
	// project keys that resolve to it, so a test can seed a unique match,
	// an ambiguous one (two-plus keys), or leave a name absent for the
	// "unknown project" case. projectKeysByDisplayNameCalls records every
	// display name actually queried, so a test can assert that an exact
	// key -- one already carrying the derivation suffix -- never reaches
	// this method at all (spec: "no resolution query is run").
	projectKeysByDisplayName      map[string][]string
	projectKeysByDisplayNameErr   error
	projectKeysByDisplayNameCalls []string
}

func (f *fakeStore) ProjectKeysByDisplayName(_ context.Context, displayName string) ([]string, error) {
	f.projectKeysByDisplayNameCalls = append(f.projectKeysByDisplayNameCalls, displayName)
	if f.projectKeysByDisplayNameErr != nil {
		return nil, f.projectKeysByDisplayNameErr
	}
	return f.projectKeysByDisplayName[displayName], nil
}

func newFakeStore() *fakeStore {
	return &fakeStore{changes: map[string]store.Change{}}
}

func changeKey(project, name string) string { return project + "/" + name }

func (f *fakeStore) GetChange(_ context.Context, projectKey, name string) (store.Change, error) {
	if f.getDelay != nil {
		f.getDelay()
	}
	if f.getErr != nil {
		return store.Change{}, f.getErr
	}
	c, ok := f.changes[changeKey(projectKey, name)]
	if !ok {
		return store.Change{}, fmt.Errorf("%w: %s/%s", store.ErrChangeNotFound, projectKey, name)
	}
	return c, nil
}

func (f *fakeStore) PutChange(_ context.Context, c store.Change) error {
	if f.putErr != nil {
		return f.putErr
	}
	f.changes[changeKey(c.ProjectKey, c.Name)] = c
	return nil
}

func (f *fakeStore) ListChanges(_ context.Context) ([]store.Change, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	var all []store.Change
	for _, c := range f.changes {
		all = append(all, c)
	}
	return all, nil
}

// FindChangesByName mirrors the real store's cross-project lookup over the
// fake's in-memory map, project-key ordered so the route's answer is
// deterministic for the tests that assert on it.
func (f *fakeStore) FindChangesByName(_ context.Context, name string) ([]store.Change, error) {
	var out []store.Change
	for _, c := range f.changes {
		if c.Name == name {
			out = append(out, c)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ProjectKey < out[j].ProjectKey })
	return out, nil
}

// ListChangeHeads mirrors the real store's filter over the fake's map:
// open changes with prefix "", else the name and its "<prefix>-" family.
func (f *fakeStore) ListChangeHeads(_ context.Context, projectKey, prefix string) ([]store.ChangeHead, error) {
	var out []store.ChangeHead
	for _, c := range f.changes {
		if c.ProjectKey != projectKey {
			continue
		}
		if prefix == "" && c.State == store.StateFinished {
			continue
		}
		if prefix != "" && c.Name != prefix && !strings.HasPrefix(c.Name, prefix+"-") {
			continue
		}
		out = append(out, store.ChangeHead{ProjectKey: c.ProjectKey, Name: c.Name, State: c.State, UpdatedAt: c.UpdatedAt, UpdatedBy: c.UpdatedBy})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

var _ api.ChangeStore = (*fakeStore)(nil)

// --- test helpers ---------------------------------------------------------

func newTestServer(t *testing.T, fs *fakeStore) *inprocServer {
	t.Helper()
	cfg := config.Config{Host: "127.0.0.1", Port: 0, DSN: "unused"}
	srv, err := api.New(cfg, fs, fs, fs, fs, nil, api.ServerConfig{})
	if err != nil {
		t.Fatalf("api.New: %v", err)
	}
	ts := newInprocServer(t, srv.Handler())
	t.Cleanup(ts.Close)
	return ts
}

func doGet(t *testing.T, ts *inprocServer, path string) (int, string) {
	t.Helper()
	resp, err := http.Get(ts.URL + path)
	if err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return resp.StatusCode, string(b)
}

func doPut(t *testing.T, ts *inprocServer, path string, body []byte) (int, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPut, ts.URL+path, bytes.NewReader(body))
	if err != nil {
		t.Fatalf("build PUT %s: %v", path, err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("PUT %s: %v", path, err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return resp.StatusCode, string(b)
}

func changeBody(t *testing.T, state string) []byte {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"state":     state,
		"updatedAt": time.Now().UTC().Format(time.RFC3339),
		"updatedBy": "tester",
	})
	if err != nil {
		t.Fatalf("marshal body: %v", err)
	}
	return body
}

type listChangesResponseTest struct {
	Total   int `json:"total"`
	Changes []struct {
		ProjectKey string `json:"projectKey"`
		Name       string `json:"name"`
		State      string `json:"state"`
	} `json:"changes"`
}

// --- tests -----------------------------------------------------------------

// api.New refuses a non-loopback host or a hostname (answered on the literal
// string, never resolved) before opening a listener, and accepts loopback.
func TestServerBindsLoopbackOnly(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		host    string
		wantErr error
		refused bool
	}{
		{"0.0.0.0", config.ErrNonLoopbackHost, true},
		{"localhost", nil, true},
		{"127.0.0.1", nil, false},
	} {
		t.Run(tc.host, func(t *testing.T) {
			cfg := config.Config{Host: tc.host, Port: 0, DSN: "unused"}
			srv, err := api.New(cfg, newFakeStore(), newFakeStore(), newFakeStore(), newFakeStore(), nil, api.ServerConfig{})
			if (err != nil) != tc.refused || (tc.wantErr != nil && !errors.Is(err, tc.wantErr)) || (srv == nil) != tc.refused {
				t.Errorf("api.New(%q) = %v, %v; want refused=%v (%v)", tc.host, srv, err, tc.refused, tc.wantErr)
			}
		})
	}
}

// A monotonic refusal is 409: distinct from a client mistake (400) and from a
// store failure (500/503), which the CLI journals.
func TestPutChangeReturnsMonotonicRefusalDistinctly(t *testing.T) {
	t.Parallel()
	fs := newFakeStore()
	fs.putErr = store.ErrMonotonicViolation
	ts := newTestServer(t, fs)
	status, body := doPut(t, ts, "/api/v1/changes/proj/chg", changeBody(t, "IN_PROGRESS"))
	if status != http.StatusConflict || (!strings.Contains(body, "refused") && !strings.Contains(body, "backwards")) {
		t.Fatalf("monotonic refusal: got %d %q, want 409 with the refusal message", status, body)
	}
}

func TestGetChangeUnknownReturns404(t *testing.T) {
	t.Parallel()
	fs := newFakeStore()
	ts := newTestServer(t, fs)
	if status, body := doGet(t, ts, "/api/v1/changes/proj/does-not-exist"); status != http.StatusNotFound || !strings.Contains(body, "not found") {
		t.Fatalf("got %d %q, want 404 not found", status, body)
	}
	fs.changes[changeKey("proj", "exists")] = store.Change{ProjectKey: "proj", Name: "exists", State: store.StateStarted, UpdatedAt: time.Now(), UpdatedBy: "tester"}
	if status, _ := doGet(t, ts, "/api/v1/changes/proj/exists"); status != http.StatusOK {
		t.Fatalf("existing change: got status %d, want 200", status)
	}
}

// A PUT body that is not valid JSON or names a field outside changeDTO's
// vocabulary (including the retired reviewPanelRoster) is 400 with the cause
// named, and never reaches PutChange.
func TestPutChangeRejectsBadBodies(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, body, has, lacks string }{
		{"unknown field", `{"state":"STARTED","updatedAt":"2026-08-13T00:00:00Z","updatedBy":"tester","bogusField":"x"}`, "bogusField", "invalid character"},
		{"retired roster field", `{"state":"STARTED","updatedAt":"2026-08-13T00:00:00Z","updatedBy":"tester","reviewPanelRoster":"light"}`, "reviewPanelRoster", ""},
		{"malformed JSON", `{not json`, "invalid character", "unknown field"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fs := newFakeStore()
			ts := newTestServer(t, fs)
			status, body := doPut(t, ts, "/api/v1/changes/proj/chg", []byte(tc.body))
			if status != http.StatusBadRequest || !strings.Contains(body, tc.has) || (tc.lacks != "" && strings.Contains(body, tc.lacks)) {
				t.Errorf("got %d %q, want 400 containing %q and not %q", status, body, tc.has, tc.lacks)
			}
			if _, stored := fs.changes[changeKey("proj", "chg")]; stored {
				t.Error("a rejected body must not reach PutChange")
			}
		})
	}
}

// The change wire: withdrawn crosses PUT into the store and is served back
// only when true; the retired reviewPanelRoster and reviewBeforeLanding never
// surface (a legacy body naming the latter still decodes).
func TestChangeWireShape(t *testing.T) {
	t.Parallel()
	fs := newFakeStore()
	ts := newTestServer(t, fs)
	for name, body := range map[string]string{
		"wd":    `{"state":"FINISHED","withdrawn":true,"worktrees":{},"updatedAt":"2026-08-13T00:00:00Z","updatedBy":"tester"}`,
		"plain": `{"state":"STARTED","worktrees":{},"updatedAt":"2026-08-13T00:00:00Z","updatedBy":"tester"}`,
		"rbl":   `{"state":"STARTED","reviewBeforeLanding":true,"worktrees":{},"updatedAt":"2026-08-13T00:00:00Z","updatedBy":"tester"}`,
	} {
		if status, resp := doPut(t, ts, "/api/v1/changes/proj/"+name, []byte(body)); status != http.StatusOK {
			t.Fatalf("PUT %s: got status %d, want 200, body %s", name, status, resp)
		}
	}
	if !fs.changes[changeKey("proj", "wd")].Withdrawn || fs.changes[changeKey("proj", "plain")].Withdrawn {
		t.Error("stored Withdrawn must follow the body: true for wd, false for plain")
	}
	get := func(name string) map[string]any {
		status, body := doGet(t, ts, "/api/v1/changes/proj/"+name)
		if status != http.StatusOK {
			t.Fatalf("GET %s: got status %d, body %s", name, status, body)
		}
		var raw map[string]any
		if err := json.Unmarshal([]byte(body), &raw); err != nil {
			t.Fatalf("decode %s: %v", name, err)
		}
		return raw
	}
	if v, ok := get("wd")["withdrawn"]; !ok || v != true {
		t.Errorf("served withdrawn = %v (present %v), want true", v, ok)
	}
	for name, key := range map[string]string{"plain": "withdrawn", "rbl": "reviewBeforeLanding"} {
		if _, present := get(name)[key]; present {
			t.Errorf("%s response carries %s, want it omitted", name, key)
		}
	}
}

// GET /api/v1/changes lists every change of every project, ignoring any
// query parameter, and a store failure is a 500.
func TestListChangesIsUnfiltered(t *testing.T) {
	t.Parallel()
	fs := newFakeStore()
	fs.changes[changeKey("proj-a", "one")] = store.Change{ProjectKey: "proj-a", Name: "one", State: store.StateStarted}
	fs.changes[changeKey("proj-b", "two")] = store.Change{ProjectKey: "proj-b", Name: "two", State: store.StateFinished}
	ts := newTestServer(t, fs)
	status, body := doGet(t, ts, "/api/v1/changes?project=proj-a")
	if status != http.StatusOK {
		t.Fatalf("got status %d, want 200", status)
	}
	var resp listChangesResponseTest
	if err := json.Unmarshal([]byte(body), &resp); err != nil {
		t.Fatalf("decode response: %v; body=%s", err, body)
	}
	if resp.Total != 2 || len(resp.Changes) != 2 {
		t.Fatalf("got total %d, %d changes, want 2 and 2", resp.Total, len(resp.Changes))
	}

	fs.listErr = errors.New("connection refused")
	status, body = doGet(t, ts, "/api/v1/changes")
	if status != http.StatusInternalServerError || strings.Contains(body, "connection refused") {
		t.Fatalf("got %d %q, want 500 without internal text", status, body)
	}
}

// Every typed store error maps to its own deliberate status; an unrecognised
// error is 500.
func TestErrorStatusMapping(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		err        error
		wantStatus int
	}{
		{"change not found", store.ErrChangeNotFound, http.StatusNotFound},
		{"monotonic violation", store.ErrMonotonicViolation, http.StatusConflict},
		{"inline commit missing", store.ErrInlineCommitMissing, http.StatusConflict},
		{"inline begun after commit", store.ErrInlineBegunAfterCommit, http.StatusConflict},
		{"invalid state", store.ErrInvalidState, http.StatusBadRequest},
		{"invalid main checkout path", store.ErrInvalidMainCheckoutPath, http.StatusBadRequest},
		{"tokens unavailable", store.ErrTokensUnavailable, http.StatusUnprocessableEntity},
		{"pricing not found", store.ErrPricingNotFound, http.StatusUnprocessableEntity},
		{"too many attempt collisions", store.ErrTooManyAttemptCollisions, http.StatusServiceUnavailable},
		{"unrecognised error", errors.New("boom"), http.StatusInternalServerError},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fs := newFakeStore()
			fs.getErr = tc.err
			ts := newTestServer(t, fs)

			status, _ := doGet(t, ts, "/api/v1/changes/proj/chg")
			if status != tc.wantStatus {
				t.Fatalf("got status %d, want %d", status, tc.wantStatus)
			}
		})
	}
}

// closeSignalListener closes closed once Close has been called, the first
// thing http.Server.Shutdown does, so a test can wait for Shutdown to begin
// without sleeping.
type closeSignalListener struct {
	net.Listener
	once   sync.Once
	closed chan struct{}
}

func (l *closeSignalListener) Close() error {
	err := l.Listener.Close()
	l.once.Do(func() { close(l.closed) })
	return err
}

// Shutdown lets an in-flight request finish and does not return until it has.
func TestShutdownDrainsInFlight(t *testing.T) {
	t.Parallel()
	fs := newFakeStore()
	fs.changes[changeKey("proj", "slow")] = store.Change{
		ProjectKey: "proj", Name: "slow", State: store.StateStarted,
		UpdatedAt: time.Now(), UpdatedBy: "tester",
	}

	started := make(chan struct{})
	release := make(chan struct{})
	fs.getDelay = func() {
		close(started)
		<-release
	}

	cfg := config.Config{Host: "127.0.0.1", Port: 0, DSN: "unused"}
	srv, err := api.New(cfg, fs, fs, fs, fs, nil, api.ServerConfig{})
	if err != nil {
		t.Fatalf("api.New: %v", err)
	}

	rawLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	ln := &closeSignalListener{Listener: rawLn, closed: make(chan struct{})}

	serveErrCh := make(chan error, 1)
	go func() { serveErrCh <- srv.Serve(ln) }()

	reqDoneCh := make(chan int, 1)
	go func() {
		resp, err := http.Get(fmt.Sprintf("http://%s/api/v1/changes/proj/slow", ln.Addr()))
		if err != nil {
			reqDoneCh <- -1
			return
		}
		defer resp.Body.Close()
		_, _ = io.Copy(io.Discard, resp.Body)
		reqDoneCh <- resp.StatusCode
	}()

	<-started

	shutdownDone := make(chan error, 1)
	go func() { shutdownDone <- srv.Shutdown(context.Background()) }()

	// Shutdown closes the listener before it waits on in-flight requests, so
	// the handler is released only once Shutdown has begun: this exercises
	// "drain what is in flight", not "shut down after everything finished".
	<-ln.closed
	close(release)

	if status := <-reqDoneCh; status != http.StatusOK {
		t.Fatalf("in-flight request did not complete successfully, got status %d", status)
	}

	if err := <-shutdownDone; err != nil {
		t.Fatalf("Shutdown returned an error: %v", err)
	}
	if err := <-serveErrCh; err != nil {
		t.Fatalf("Serve returned an error: %v", err)
	}
}

// The daemon header marks every genuine response (success, 4xx and 5xx):
// the CLI trusts a 409 or 404 as a store answer only when it is present.
func TestServerSetsDaemonHeaderOnEveryResponse(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, method, path string
		setup              func(*fakeStore)
		want               int
	}{
		{"200 on a known change", http.MethodGet, "/api/v1/changes/proj/chg",
			func(fs *fakeStore) {
				fs.changes[changeKey("proj", "chg")] = store.Change{ProjectKey: "proj", Name: "chg", State: store.StateInProgress}
			}, http.StatusOK},
		{"404 on an unknown change", http.MethodGet, "/api/v1/changes/proj/absent", func(*fakeStore) {}, http.StatusNotFound},
		{"409 on a monotonic refusal", http.MethodPut, "/api/v1/changes/proj/chg",
			func(fs *fakeStore) { fs.putErr = store.ErrMonotonicViolation }, http.StatusConflict},
		{"500 on an unmapped store error", http.MethodGet, "/api/v1/changes/proj/chg",
			func(fs *fakeStore) { fs.getErr = fmt.Errorf("boom") }, http.StatusInternalServerError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fs := newFakeStore()
			tc.setup(fs)
			ts := newTestServer(t, fs)
			var body io.Reader
			if tc.method == http.MethodPut {
				body = bytes.NewReader(changeBody(t, "IN_PROGRESS"))
			}
			req, err := http.NewRequest(tc.method, ts.URL+tc.path, body)
			if err != nil {
				t.Fatalf("build request: %v", err)
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatalf("%s: %v", tc.method, err)
			}
			defer resp.Body.Close()
			if resp.StatusCode != tc.want {
				t.Fatalf("status = %d, want %d", resp.StatusCode, tc.want)
			}
			if got := resp.Header.Get(api.DaemonHeader); got != api.DaemonHeaderValue {
				t.Errorf("%s = %q, want %q", api.DaemonHeader, got, api.DaemonHeaderValue)
			}
		})
	}
}

// The worktrees map is stored as given (a null merge base stays null); a
// non-object value or a merge base that is not a sha is a 400 that never
// reaches the store.
func TestPutChangeValidatesWorktrees(t *testing.T) {
	t.Parallel()
	const root, other = "/Users/tester/Projects/agents-worktrees/flow-kan-16", "/Users/tester/Projects/other-worktrees/flow-kan-16"
	sha := strings.Repeat("a", 40)
	for _, tc := range []struct {
		name      string
		worktrees any
		want      int
	}{
		{"sha and null base", map[string]any{root: sha, other: nil}, http.StatusOK},
		{"none", nil, http.StatusOK},
		{"not an object", []string{"not", "an", "object"}, http.StatusBadRequest},
		{"base is not a sha", map[string]any{root: "5ee4c9a"}, http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fs := newFakeStore()
			ts := newTestServer(t, fs)
			body, err := json.Marshal(map[string]any{
				"state": "IN_PROGRESS", "worktrees": tc.worktrees,
				"updatedAt": time.Now().UTC().Format(time.RFC3339), "updatedBy": "tester",
			})
			if err != nil {
				t.Fatalf("marshal body: %v", err)
			}
			if status, resp := doPut(t, ts, "/api/v1/changes/proj/kan-16", body); status != tc.want {
				t.Fatalf("PUT status = %d, want %d: %s", status, tc.want, resp)
			}
			if _, ok := fs.changes[changeKey("proj", "kan-16")]; ok != (tc.want == http.StatusOK) {
				t.Fatalf("stored = %v, want it stored only for an accepted body", ok)
			}
		})
	}
}

// The worktrees map is the only source of a change's repo roots, so a PUT
// must hand it to the store whole.
func TestPutChangeStoresWorktrees(t *testing.T) {
	t.Parallel()
	const root = "/Users/tester/Projects/agents-worktrees/flow-kan-16"
	fs := newFakeStore()
	ts := newTestServer(t, fs)
	body := []byte(`{"state":"IN_PROGRESS","worktrees":{"` + root + `":null},"updatedAt":"2026-08-13T10:00:00Z","updatedBy":"tester"}`)
	if status, resp := doPut(t, ts, "/api/v1/changes/proj/kan-16", body); status != http.StatusOK {
		t.Fatalf("PUT status = %d: %s", status, resp)
	}
	if got := string(fs.changes[changeKey("proj", "kan-16")].Worktrees); !strings.Contains(got, root) {
		t.Errorf("stored worktrees = %q, want it to hold %s", got, root)
	}
}

// With several bad merge bases the refusal always names the same path: the
// first in sorted order.
func TestPutChangeNamesTheFirstSortedBadWorktree(t *testing.T) {
	t.Parallel()
	wts := map[string]string{}
	for i := range 20 {
		wts[fmt.Sprintf("/wt/%02d", i)] = "bad"
	}
	raw, err := json.Marshal(map[string]any{
		"state": "IN_PROGRESS", "worktrees": wts,
		"updatedAt": "2026-08-13T10:00:00Z", "updatedBy": "tester",
	})
	if err != nil {
		t.Fatalf("marshal body: %v", err)
	}
	ts := newTestServer(t, newFakeStore())
	status, resp := doPut(t, ts, "/api/v1/changes/proj/kan-16", raw)
	if status != http.StatusBadRequest || !strings.Contains(resp, "/wt/00") {
		t.Errorf("PUT = %d %s, want 400 naming /wt/00", status, resp)
	}
}

// stateFindWireResponse mirrors the find route's JSON envelope.
type stateFindWireResponse struct {
	Source   string             `json:"source"`
	Complete bool               `json:"complete"`
	Records  []changeDTOForFind `json:"records"`
}

type changeDTOForFind struct {
	ProjectKey string          `json:"projectKey"`
	Name       string          `json:"name"`
	State      string          `json:"state"`
	Worktrees  json.RawMessage `json:"worktrees"`
	UpdatedAt  string          `json:"updatedAt"`
	UpdatedBy  string          `json:"updatedBy"`
}

// TestChangeHeadsRoute asserts GET /api/v1/changes/heads answers with a
// project's open changes -- names and states only, no board enrichment --
// and, given a prefix, every change under it with FINISHED included; a
// request without project is a 400.
func TestChangeHeadsRoute(t *testing.T) {
	t.Parallel()
	fs := newFakeStore()
	for _, c := range []store.Change{
		{ProjectKey: "proj-a", Name: "kan-1-open", State: store.StateStarted},
		{ProjectKey: "proj-a", Name: "kan-1-done", State: store.StateFinished},
		{ProjectKey: "proj-a", Name: "kan-2-open", State: store.StateInProgress},
		{ProjectKey: "proj-b", Name: "kan-1-other", State: store.StateStarted},
	} {
		c.Worktrees, c.UpdatedAt, c.UpdatedBy = json.RawMessage(`{}`), time.Now(), "tester"
		fs.changes[changeKey(c.ProjectKey, c.Name)] = c
	}
	ts := newTestServer(t, fs)

	get := func(path string) []string {
		t.Helper()
		status, body := doGet(t, ts, path)
		if status != http.StatusOK {
			t.Fatalf("GET %s: status = %d, want 200; body: %s", path, status, body)
		}
		var raw struct {
			Rows []map[string]any `json:"rows"`
		}
		if err := json.Unmarshal([]byte(body), &raw); err != nil {
			t.Fatalf("decode %s: %v (%s)", path, err, body)
		}
		var out []string
		for _, r := range raw.Rows {
			if len(r) != 5 {
				t.Errorf("row %v carries %d fields, want projectKey/name/state/updatedAt/updatedBy only", r, len(r))
			}
			out = append(out, fmt.Sprintf("%s:%s", r["name"], r["state"]))
		}
		sort.Strings(out)
		return out
	}

	if got, want := get("/api/v1/changes/heads?project=proj-a"), []string{"kan-1-open:STARTED", "kan-2-open:IN_PROGRESS"}; !reflect.DeepEqual(got, want) {
		t.Errorf("open heads = %v, want %v", got, want)
	}
	if got, want := get("/api/v1/changes/heads?project=proj-a&prefix=kan-1"), []string{"kan-1-done:FINISHED", "kan-1-open:STARTED"}; !reflect.DeepEqual(got, want) {
		t.Errorf("prefixed heads = %v, want %v", got, want)
	}
	if status, body := doGet(t, ts, "/api/v1/changes/heads"); status != http.StatusBadRequest {
		t.Errorf("no project: status = %d, want 400; body: %s", status, body)
	}
}

// GET /api/v1/changes/find answers every project's record of a name (the one
// route that crosses the project boundary), an unknown name as 200 with no
// records, and a missing name as 400.
func TestStateFindRoute(t *testing.T) {
	t.Parallel()
	fs := newFakeStore()
	for _, c := range []store.Change{
		{ProjectKey: "proj-a", Name: "shared", State: store.StateStarted},
		{ProjectKey: "proj-b", Name: "shared", State: store.StateInProgress},
		{ProjectKey: "proj-a", Name: "other", State: store.StateStarted},
	} {
		c.Worktrees, c.UpdatedAt, c.UpdatedBy = json.RawMessage(`{}`), time.Now(), "tester"
		fs.changes[changeKey(c.ProjectKey, c.Name)] = c
	}
	ts := newTestServer(t, fs)
	find := func(path string) stateFindWireResponse {
		status, body := doGet(t, ts, path)
		if status != http.StatusOK {
			t.Fatalf("GET %s: status = %d, want 200; body: %s", path, status, body)
		}
		var out stateFindWireResponse
		if err := json.Unmarshal([]byte(body), &out); err != nil {
			t.Fatalf("decode response: %v (%s)", err, body)
		}
		return out
	}
	out := find("/api/v1/changes/find?name=shared")
	seen := map[string]bool{}
	for _, r := range out.Records {
		if r.Name != "shared" || r.Worktrees == nil {
			t.Errorf("record %+v, want name shared with its worktrees", r)
		}
		seen[r.ProjectKey] = true
	}
	if out.Source != "store" || !out.Complete || len(out.Records) != 2 || !seen["proj-a"] || !seen["proj-b"] {
		t.Errorf("answer = %+v, want store/complete with one record per project", out)
	}
	if got := find("/api/v1/changes/find?name=absent"); len(got.Records) != 0 {
		t.Errorf("unknown name: records = %+v, want empty", got.Records)
	}
	if status, _ := doGet(t, ts, "/api/v1/changes/find"); status != http.StatusBadRequest {
		t.Errorf("missing name: status = %d, want 400", status)
	}
}

func TestStepsEndpoint_HTTP(t *testing.T) {
	t.Parallel()
	fs := newFakeStore()
	fs.changes[changeKey("agents", "kan-1")] = store.Change{
		ProjectKey: "agents",
		Name:       "kan-1",
		State:      store.StateFinished,
		UpdatedAt:  time.Now().UTC(),
		UpdatedBy:  "/flow",
	}

	srv, err := api.New(config.Config{Host: "127.0.0.1", Port: 4173}, fs, fs, fs, fs, nil, api.ServerConfig{})
	if err != nil {
		t.Fatalf("api.New: %v", err)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/changes/agents/kan-1/steps", nil)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get(api.DaemonHeader) != api.DaemonHeaderValue {
		t.Fatalf("missing daemon header")
	}
	var got api.StepsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got.Name != "kan-1" || len(got.Steps) == 0 {
		t.Fatalf("unexpected response: %+v", got)
	}
	for _, s := range got.Steps {
		if s.Status != "done" {
			t.Errorf("finished change step %s status = %s, want done", s.ID, s.Status)
		}
	}

	req404 := httptest.NewRequest(http.MethodGet, "/api/v1/changes/agents/missing/steps", nil)
	rec404 := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec404, req404)
	if rec404.Code != http.StatusNotFound {
		t.Fatalf("missing change status = %d, want 404", rec404.Code)
	}
}

// TestServerGzipsAPIResponses asserts a GET under /api/ is gzipped for a
// client that accepts it and left plain for one that does not: the live
// state board's finished read is ~170 KB of repetitive JSON.
func TestServerGzipsAPIResponses(t *testing.T) {
	t.Parallel()
	fs := newFakeStore()
	fs.changes[changeKey("proj", "chg")] = store.Change{ProjectKey: "proj", Name: "chg", State: store.StateInProgress}
	ts := newTestServer(t, fs)

	get := func(enc string) *http.Response {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/changes/proj/chg", nil)
		if enc != "" {
			req.Header.Set("Accept-Encoding", enc)
		}
		resp, err := http.DefaultTransport.RoundTrip(req)
		if err != nil {
			t.Fatalf("GET: %v", err)
		}
		t.Cleanup(func() { resp.Body.Close() })
		return resp
	}

	resp := get("gzip, deflate")
	if resp.Header.Get("Content-Encoding") != "gzip" {
		t.Fatalf("Content-Encoding = %q, want gzip", resp.Header.Get("Content-Encoding"))
	}
	zr, err := gzip.NewReader(resp.Body)
	if err != nil {
		t.Fatalf("gzip.NewReader: %v", err)
	}
	var body map[string]any
	if err := json.NewDecoder(zr).Decode(&body); err != nil {
		t.Fatalf("decode gzipped body: %v", err)
	}
	if body["name"] != "chg" {
		t.Errorf("body name = %v, want chg", body["name"])
	}

	if got := get("").Header.Get("Content-Encoding"); got != "" {
		t.Errorf("Content-Encoding without Accept-Encoding = %q, want none", got)
	}
}

// TestProjectsRoute pins GET /api/v1/projects: every registered project
// key, in the store's key order, so the state board can name a project
// whose changes are all finished before those changes load.
func TestProjectsRoute(t *testing.T) {
	t.Parallel()
	fs := newFakeStore()
	fs.projectRoots = []store.ProjectRoot{
		{ProjectKey: "alpha", MainCheckoutPath: "/a"},
		{ProjectKey: "beta", MainCheckoutPath: "/b"},
	}
	ts := newTestServer(t, fs)

	resp, err := http.Get(ts.URL + "/api/v1/projects")
	if err != nil {
		t.Fatalf("GET projects: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET projects = %d, want 200", resp.StatusCode)
	}
	var body struct {
		Projects []string          `json:"projects"`
		Roots    map[string]string `json:"roots"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if want := []string{"alpha", "beta"}; !reflect.DeepEqual(body.Projects, want) {
		t.Errorf("projects = %v, want %v", body.Projects, want)
	}
	if want := map[string]string{"alpha": "/a", "beta": "/b"}; !reflect.DeepEqual(body.Roots, want) {
		t.Errorf("roots = %v, want %v", body.Roots, want)
	}
}
