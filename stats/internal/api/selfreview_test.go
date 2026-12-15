package api_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/tweety53/agents/stats/internal/api"
	"github.com/tweety53/agents/stats/internal/config"
	"github.com/tweety53/agents/stats/internal/records"
	"github.com/tweety53/agents/stats/internal/selfreview"
	"github.com/tweety53/agents/stats/internal/store"
	"testing"
)

// selfReviewPath is the bundle route's path for one project/change; repo
// rides as the query parameter the caller resolves from its own location
// inside the repository.
func selfReviewPath(project, change, repo string) string {
	p := "/api/v1/self-review/" + project + "/" + change + "/bundle"
	if repo != "" {
		p += "?repo=" + repo
	}
	return p
}

// The route serves the ledger rendered from the recorded dispatches. Git-backed
// sources are covered in the selfreview package.
func TestSelfReviewBundleHandlerServesAssembledBundle(t *testing.T) {
	t.Parallel()
	ts, _ := recordTestServer(t, "proj", "kan-1")
	recPost(t, ts, "/dispatches", dispatchBody("implementer", "opus"), http.StatusCreated)

	resp, err := http.Get(ts.URL + selfReviewPath("proj", "kan-1", t.TempDir()))
	if err != nil {
		t.Fatalf("GET bundle: %v", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	body := string(raw)
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/markdown") {
		t.Fatalf("GET bundle = %d %q, want 200 text/markdown", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	for _, want := range []string{"# Self-review context bundle for kan-1", "## .flow/sdd/ledgers/kan-1.md"} {
		if !strings.Contains(body, want) {
			t.Errorf("bundle missing %q:\n%s", want, body)
		}
	}
}

// A missing source is never fatal: a change the store has never heard of
// still serves a bundle reporting its ledger, panel and summary skipped. The
// caller's own mistakes (no repo, a relative repo) are 400, and a store read
// failing for a real reason (run record, summary, stage-completed) is a 5xx,
// never a bundle a caller could mistake for the change's own.
func TestSelfReviewBundleHandlerResponses(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, change, repo string
		setup              func(*fakeStore)
		status             int
		has                []string
	}{
		{name: "unknown change", change: "never-heard", status: 200, has: []string{
			"skipped: .flow/sdd/ledgers/never-heard.md (absent)", "skipped: .flow/sdd/reviews/never-heard-panel.md (absent)", "skipped: change summary (absent)"}},
		{name: "recorded summary comes before the ledger", change: "kan-1", status: 200,
			setup: func(fs *fakeStore) { fs.recordedSummary, fs.summaryFound = "what changed and why", true },
			has:   []string{"## change summary", "what changed and why"}},
		{name: "relative repo", change: "kan-1", repo: "relative/path", status: 400},
		{name: "repo required", change: "kan-1", repo: "-", status: 400, has: []string{"repo is required"}},
		{name: "run record read fails", change: "kan-1", status: 500, setup: func(fs *fakeStore) { fs.runRecordErr = errors.New("boom") }},
		{name: "summary read fails", change: "kan-1", status: 500, setup: func(fs *fakeStore) { fs.changeSummaryErr = errors.New("boom") }},
		{name: "stage read fails", change: "kan-1", status: 500, setup: func(fs *fakeStore) { fs.stageCompletedErr = errors.New("boom") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ts, fs := recordTestServer(t, "proj", "kan-1")
			if tc.setup != nil {
				tc.setup(fs)
			}
			repo := tc.repo
			switch repo {
			case "":
				repo = t.TempDir()
			case "-":
				repo = ""
			}
			code, body := doGet(t, ts, selfReviewPath("proj", tc.change, repo))
			if code != tc.status {
				t.Fatalf("GET bundle = %d (%s), want %d", code, body, tc.status)
			}
			for _, want := range tc.has {
				if !strings.Contains(body, want) {
					t.Errorf("bundle lacks %q:\n%s", want, body)
				}
			}
			if i, j := strings.Index(body, "## change summary"), strings.Index(body, "## .flow/sdd/ledgers/"); i != -1 && j != -1 && j < i {
				t.Errorf("ledger section precedes the change summary:\n%s", body)
			}
		})
	}
}

// TestGitBoundInsideWriteBudget pins the bounds' relation to the server's
// own write budget: every git call of a bundle together costs at most
// BundleBudget, plus one call's wait past its kill (under DefaultGitBound),
// inside writeTimeout, so the degraded note-bearing bundle is still
// delivered rather than cut off mid-write.
func TestGitBoundInsideWriteBudget(t *testing.T) {
	t.Parallel()
	if selfreview.BundleBudget+selfreview.DefaultGitBound >= 30*time.Second {
		t.Errorf("git budget %s plus bound %s must sit inside the write budget 30s (server.go writeTimeout)", selfreview.BundleBudget, selfreview.DefaultGitBound)
	}
}

// A records loss is named only when a stage that proves a panel ran
// completed (flow.review or its retired alias flow.review-panel) while no
// dispatch rows exist; a stage-completed read failing is a 5xx.
func TestSelfReviewBundleHandlerPanelKeys(t *testing.T) {
	t.Parallel()
	for key, want := range map[string]bool{"flow.review": true, "flow.review-panel": true, "flow.plan": false} {
		ts, fs := recordTestServer(t, "proj", "kan-1")
		fs.stageCompletedKeys = map[string]bool{key: true}
		code, body := doGet(t, ts, selfReviewPath("proj", "kan-1", t.TempDir()))
		if code != http.StatusOK {
			t.Fatalf("%s: GET bundle = %d (%s)", key, code, body)
		}
		if got := strings.Contains(body, "note: RECORDS LOSS"); got != want {
			t.Errorf("%s: records-loss note = %v, want %v", key, got, want)
		}
	}
}

// RecordSelfReviewFinding mirrors store.Store.RecordSelfReviewFinding's
// disposition refusal -- the one rule the endpoint test drives -- and
// allocates ids in insertion order.
func (f *fakeStore) RecordSelfReviewFinding(_ context.Context, projectKey string, in records.SelfReviewFinding) (records.SelfReviewFinding, error) {
	switch in.Disposition {
	case "fixed", "filed", "declined":
	default:
		return records.SelfReviewFinding{}, fmt.Errorf("%w: disposition %q", store.ErrSelfReviewFindingInvalid, in.Disposition)
	}
	out := in
	out.ID = int64(len(f.selfReviewFindings) + 1)
	f.selfReviewFindings = append(f.selfReviewFindings, selfReviewFindingRecord{finding: out, projectKey: projectKey})
	return out, nil
}

// ListSelfReviewFindings mirrors store.Store.ListSelfReviewFindings: one
// change's rows in insertion order, never nil.
func (f *fakeStore) ListSelfReviewFindings(_ context.Context, projectKey, change string) ([]records.SelfReviewFinding, error) {
	out := []records.SelfReviewFinding{}
	for _, r := range f.selfReviewFindings {
		if r.projectKey == projectKey && r.finding.Change == change {
			out = append(out, r.finding)
		}
	}
	return out, nil
}

// selfReviewFindingRecord is fakeStore's in-memory self_review_findings row.
type selfReviewFindingRecord struct {
	finding    records.SelfReviewFinding
	projectKey string
}

// TestSelfReviewFindingsEndpoint drives POST and GET
// /api/v1/self-review/{project}/{change}/findings: a valid row is 201 and
// echoed back, a store validation refusal is 400, and the read returns the
// posted rows in order.
func TestSelfReviewFindingsEndpoint(t *testing.T) {
	t.Parallel()
	ts, _ := recordTestServer(t, "proj", "kan-1")
	url := ts.URL + "/api/v1/self-review/proj/kan-1/findings"

	for _, body := range []map[string]any{
		{"angle": "myflow-fix", "note": "guard gap", "disposition": "fixed", "ref": "abc1234", "blastRadius": 2},
		{"angle": "myflow-cost", "note": "redesign", "disposition": "filed", "ref": "KAN-9"},
	} {
		resp, raw := postJSON(t, url, body)
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("POST %v = %d (%s), want 201", body, resp.StatusCode, raw)
		}
		var got records.SelfReviewFinding
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatalf("decode POST body %s: %v", raw, err)
		}
		if got.ID == 0 || got.Change != "kan-1" || got.Ref != body["ref"] {
			t.Errorf("POST echoed %+v, want an id, change kan-1 and ref %v", got, body["ref"])
		}
	}

	if resp, raw := postJSON(t, url, map[string]any{"angle": "myflow-fix", "note": "x", "disposition": "bogus"}); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("POST bogus = %d (%s), want 400", resp.StatusCode, raw)
	}

	resp, err := http.Get(url)
	if err != nil {
		t.Fatalf("GET findings: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET findings = %d, want 200", resp.StatusCode)
	}
	var got []records.SelfReviewFinding
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
		t.Fatalf("decode GET body: %v", err)
	}
	if len(got) != 2 || got[0].Disposition != "fixed" || got[1].Disposition != "filed" ||
		got[0].BlastRadius == nil || *got[0].BlastRadius != 2 {
		t.Errorf("GET = %+v, want the fixed row (blast radius 2) then the filed row", got)
	}
}

// repoGit answers the repository probe and fails every other git call.
type repoGit struct{}

func (repoGit) Output(_ string, args ...string) ([]byte, error) {
	if strings.Join(args, " ") == "rev-parse --git-dir" {
		return []byte(".git\n"), nil
	}
	return nil, errors.New("git: unsupported in test")
}

// TestSelfReviewBundleReadsRequests pins the bundle handler's requests
// read (KAN-1061): the store's requests reach the bundle as its git-log
// source, and a failed read leaves them empty -- the bundle still serves.
func TestSelfReviewBundleReadsRequests(t *testing.T) {
	t.Parallel()
	repo := t.TempDir()
	fs := newFakeStore()
	fs.changes[changeKey("proj", "kan-1")] = store.Change{ProjectKey: "proj", Name: "kan-1", State: store.StateInProgress}
	srv, err := api.New(config.Config{Host: "127.0.0.1", Port: 0, DSN: "unused"}, fs, fs, fs, fs, nil, api.WithSelfReviewGit(repoGit{}))
	if err != nil {
		t.Fatalf("api.New: %v", err)
	}
	ts := newInprocServer(t, srv.Handler())
	if resp, body := postJSON(t, ts.URL+recordsPath("proj", "kan-1")+"/requests", map[string]any{"n": 1, "title": "Ask why"}); resp.StatusCode != http.StatusOK {
		t.Fatalf("seed POST requests = %d (%s)", resp.StatusCode, body)
	}
	if resp, body := postJSON(t, ts.URL+recordsPath("proj", "kan-1")+"/requests/end", map[string]any{"n": 1, "outcome": "answered"}); resp.StatusCode != http.StatusOK {
		t.Fatalf("seed POST requests/end = %d (%s)", resp.StatusCode, body)
	}

	get := func() string {
		t.Helper()
		resp, err := http.Get(ts.URL + selfReviewPath("proj", "kan-1", repo))
		if err != nil {
			t.Fatalf("GET bundle: %v", err)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET bundle = %d (%s), want 200", resp.StatusCode, raw)
		}
		return string(raw)
	}
	if body := get(); !strings.Contains(body, "### Request 1: Ask why — answered") {
		t.Errorf("bundle lacks the stored request:\n%s", body)
	}
	fs.listRequestsErr = errors.New("boom")
	if body := get(); strings.Contains(body, "### Request") {
		t.Errorf("a failed requests read still rendered requests:\n%s", body)
	}
}

// GetSelfReviewFinding mirrors store.Store.GetSelfReviewFinding: one row by id, or ErrSelfReviewFindingNotFound.
func (f *fakeStore) GetSelfReviewFinding(_ context.Context, _ string, id int64) (records.SelfReviewFinding, error) {
	for _, r := range f.selfReviewFindings {
		if r.finding.ID == id {
			return r.finding, nil
		}
	}
	return records.SelfReviewFinding{}, store.ErrSelfReviewFindingNotFound
}

// ReviewSelfReviewFinding mirrors store.Store.ReviewSelfReviewFinding: a suggested row's status.
func (f *fakeStore) ReviewSelfReviewFinding(_ context.Context, projectKey string, id int64, status, reason string) error {
	for i, r := range f.selfReviewFindings {
		if r.projectKey == projectKey && r.finding.ID == id && r.finding.Disposition == "suggested" {
			f.selfReviewFindings[i].finding.ReviewStatus = status
			return nil
		}
	}
	return store.ErrSelfReviewFindingNotSuggested
}

// TestReviewSelfReviewFindingRoute: PATCH .../findings/{id}/review sets a suggestion's status (204)
// and answers 404 for a row that is no suggestion.
func TestReviewSelfReviewFindingRoute(t *testing.T) {
	t.Parallel()
	fs := newFakeStore()
	fs.selfReviewFindings = []selfReviewFindingRecord{
		{projectKey: "p", finding: records.SelfReviewFinding{ID: 1, Change: "c", Disposition: "suggested", ReviewStatus: "to-review"}},
		{projectKey: "p", finding: records.SelfReviewFinding{ID: 2, Change: "c", Disposition: "fixed"}},
	}
	srv := newTestServer(t, fs)
	patch := func(id, status string) int {
		req, _ := http.NewRequest(http.MethodPatch, srv.URL+"/api/v1/self-review/p/findings/"+id+"/review", strings.NewReader(`{"status":"`+status+`"}`))
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	if got := patch("1", "approved"); got != http.StatusNoContent {
		t.Errorf("approve a suggestion: %d, want 204", got)
	}
	if fs.selfReviewFindings[0].finding.ReviewStatus != "approved" {
		t.Errorf("status = %q, want approved", fs.selfReviewFindings[0].finding.ReviewStatus)
	}
	if got := patch("2", "approved"); got != http.StatusNotFound {
		t.Errorf("review a fixed finding: %d, want 404", got)
	}
}

// TestGetSelfReviewFindingRoute: GET /api/v1/self-review-finding/{project}/{id} returns the finding by id with its detail, whatever project
// key the path carries, 404 for an id with none and 400 for a non-numeric one.
func TestGetSelfReviewFindingRoute(t *testing.T) {
	t.Parallel()
	fs := newFakeStore()
	fs.selfReviewFindings = []selfReviewFindingRecord{
		{projectKey: "p", finding: records.SelfReviewFinding{ID: 1, Change: "c", Disposition: "suggested", Detail: "## Proposal\nx"}},
	}
	srv := newTestServer(t, fs)
	get := func(project, id string) (int, string) {
		resp, err := http.Get(srv.URL + "/api/v1/self-review-finding/" + project + "/" + id)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	if code, body := get("p", "1"); code != http.StatusOK || !strings.Contains(body, `"detail":"## Proposal\nx"`) {
		t.Errorf("known id: %d %s, want 200 with the detail", code, body)
	}
	if code, _ := get("p", "2"); code != http.StatusNotFound {
		t.Errorf("unknown id: %d, want 404", code)
	}
	if code, _ := get("other", "1"); code != http.StatusOK {
		t.Errorf("another project's key: %d, want 200 (the id is global)", code)
	}
	if code, _ := get("p", "x"); code != http.StatusBadRequest {
		t.Errorf("non-numeric id: %d, want 400", code)
	}
}

// DeclinedSelfReviewFindings mirrors the store's read: other changes' declined rows sharing a file, newest first.
func (f *fakeStore) DeclinedSelfReviewFindings(_ context.Context, projectKey, change string, files []string) ([]records.SelfReviewFinding, error) {
	out := []records.SelfReviewFinding{}
	for i := len(f.selfReviewFindings) - 1; i >= 0; i-- {
		r := f.selfReviewFindings[i]
		if r.projectKey == projectKey && r.finding.Change != change && r.finding.ReviewStatus == "declined" && slices.ContainsFunc(r.finding.Files, func(p string) bool { return slices.Contains(files, p) }) {
			out = append(out, r.finding)
		}
	}
	return out, nil
}

// TestDeclinedSelfReviewFindingsRoute: GET /api/v1/self-review-declined/{project}?change=&files=a,b returns the
// declined rows sharing a file, the files trimmed; a missing change or files is 400.
func TestDeclinedSelfReviewFindingsRoute(t *testing.T) {
	t.Parallel()
	fs := newFakeStore()
	fs.selfReviewFindings = []selfReviewFindingRecord{
		{projectKey: "p", finding: records.SelfReviewFinding{ID: 1, Change: "c1", Disposition: "suggested", ReviewStatus: "declined", Files: []string{"a.go"}}},
		{projectKey: "p", finding: records.SelfReviewFinding{ID: 2, Change: "c2", Disposition: "suggested", ReviewStatus: "to-review", Files: []string{"a.go"}}},
	}
	srv := newTestServer(t, fs)
	get := func(query string) (int, string) {
		resp, err := http.Get(srv.URL + "/api/v1/self-review-declined/p?" + query)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	if code, body := get("change=c9&files=b.go,%20a.go"); code != http.StatusOK || !strings.Contains(body, `"id":1`) || strings.Contains(body, `"id":2`) {
		t.Errorf("overlap: %d %s, want 200 with row 1 only", code, body)
	}
	if code, body := get("change=c9&files=z.go"); code != http.StatusOK || strings.TrimSpace(body) != "[]" {
		t.Errorf("no overlap: %d %s, want 200 []", code, body)
	}
	for _, q := range []string{"files=a.go", "change=c9", "change=c9&files=,"} {
		if code, _ := get(q); code != http.StatusBadRequest {
			t.Errorf("%q: %d, want 400", q, code)
		}
	}
}
