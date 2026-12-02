package api_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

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

// TestSelfReviewBundleHandlerServesAssembledBundle drives the route end to
// end over a real repository: the ledger renders from the recorded
// dispatches, and the dropped design.md is read out of the drop commit's
// parent on the change branch spectre/<name> of the repository the request named — no path arrives
// from the store.
func TestSelfReviewBundleHandlerServesAssembledBundle(t *testing.T) {
	t.Parallel()
	repo := bundleGitRepo(t)
	bundleChangeBranch(t, repo, "kan-1", map[string]string{
		"tasks.md":  "- [ ] 1. do it\n",
		"design.md": "# kan-1 design\n",
	})

	ts, _ := recordTestServer(t, "proj", "kan-1")
	if resp, body := postJSON(t, ts.URL+recordsPath("proj", "kan-1")+"/dispatches", dispatchBody("implementer", "opus")); resp.StatusCode != http.StatusCreated {
		t.Fatalf("seed POST dispatches = %d (%s), want 201", resp.StatusCode, body)
	}

	resp, err := http.Get(ts.URL + selfReviewPath("proj", "kan-1", repo))
	if err != nil {
		t.Fatalf("GET bundle: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET bundle = %d, want 200", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/markdown") {
		t.Errorf("Content-Type = %q, want text/markdown", ct)
	}
	raw, _ := io.ReadAll(resp.Body)
	body := string(raw)

	for _, want := range []string{
		"# Self-review context bundle for kan-1",
		"## .superpowers/sdd/ledgers/kan-1.md",
		"## spectre/changes/kan-1/design.md",
		"# kan-1 design",
		"## git log --stat",
		"feat(app): the change's work",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("bundle missing %q:\n%s", want, body)
		}
	}
}

// TestSelfReviewBundleHandlerUnknownChange carries the gather's "a missing
// source is never fatal" rule through the route: a change the store has
// never heard of still serves a bundle whose store-side sections report
// skipped — ledger and panel both, never an empty panel record nobody
// wrote — not a 404 a caller could read as the endpoint refusing.
func TestSelfReviewBundleHandlerUnknownChange(t *testing.T) {
	t.Parallel()
	ts, _ := recordTestServer(t, "proj", "kan-1")

	code, body := doGet(t, ts, selfReviewPath("proj", "never-heard", t.TempDir()))
	if code != http.StatusOK {
		t.Fatalf("GET bundle = %d (%s), want 200", code, body)
	}
	if !strings.Contains(body, "skipped: .superpowers/sdd/ledgers/never-heard.md (absent)") {
		t.Errorf("unknown change's ledger not reported skipped:\n%s", body)
	}
	if !strings.Contains(body, "skipped: .superpowers/sdd/reviews/never-heard-panel.md (absent)") {
		t.Errorf("unknown change's panel not reported skipped:\n%s", body)
	}
}

// TestSelfReviewBundleHandlerRefusesRelativeRepo pins the one caller
// mistake the route itself can see: a repo parameter that is not an
// absolute path is a 400, before anything reads or renders.
func TestSelfReviewBundleHandlerRefusesRelativeRepo(t *testing.T) {
	t.Parallel()
	ts, _ := recordTestServer(t, "proj", "kan-1")

	code, body := doGet(t, ts, selfReviewPath("proj", "kan-1", "relative/path"))
	if code != http.StatusBadRequest {
		t.Fatalf("GET bundle = %d (%s), want 400", code, body)
	}
}

// TestSelfReviewBundleHandlerStoreFailure keeps the one failure the bundle
// cannot absorb: a store read that fails for a real reason is a 5xx, never
// a bundle a caller could mistake for the change's own.
func TestSelfReviewBundleHandlerStoreFailure(t *testing.T) {
	t.Parallel()
	ts, fs := recordTestServer(t, "proj", "kan-1")
	fs.runRecordErr = errors.New("store exploded")

	code, body := doGet(t, ts, selfReviewPath("proj", "kan-1", t.TempDir()))
	if code != http.StatusInternalServerError {
		t.Fatalf("GET bundle = %d (%s), want 500", code, body)
	}
}

// --- repository fixtures, the selfreview package's own in miniature ---

func bundleGitRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	bundleRunGit(t, dir, "init", "-b", "main")
	bundleRunGit(t, dir, "config", "user.email", "test@example.com")
	bundleRunGit(t, dir, "config", "user.name", "Test")
	bundleCommit(t, dir, "README.md", "repo\n", "initial")
	return dir
}

// bundleChangeBranch is a /flow worktree in miniature: repo checks out
// spectre/<name> from an origin/main base, commits one implementation, and
// holds the change's files on disk under spectre/changes/<name>/, ignored
// and never committed.
func bundleChangeBranch(t *testing.T, repo, name string, files map[string]string) {
	t.Helper()
	bundleRunGit(t, repo, "update-ref", "refs/remotes/origin/main", "main")
	bundleRunGit(t, repo, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/main")
	bundleRunGit(t, repo, "checkout", "-q", "-b", "spectre/"+name)
	bundleCommit(t, repo, ".gitignore", "spectre/changes/\n", "feat(app): the change's work")
	for file, body := range files {
		path := filepath.Join(repo, "spectre/changes", name, file)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func bundleCommit(t *testing.T, repo, file, body, subject string) {
	t.Helper()
	path := filepath.Join(repo, file)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	bundleRunGit(t, repo, "add", "-A")
	bundleRunGit(t, repo, "commit", "-m", subject)
}

func bundleRunGit(t *testing.T, repo string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", repo}, args...)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

// TestSelfReviewBundleHandlerRequiresRepo pins repo as mandatory: without
// it the route could only misreport the change directory's sources as
// absent, so the request is refused before anything is read.
func TestSelfReviewBundleHandlerRequiresRepo(t *testing.T) {
	t.Parallel()
	ts, _ := recordTestServer(t, "proj", "kan-1")

	code, body := doGet(t, ts, selfReviewPath("proj", "kan-1", ""))
	if code != http.StatusBadRequest {
		t.Fatalf("GET bundle without repo = %d (%s), want 400", code, body)
	}
	// The refusal names itself: a caller reading only the body learns repo
	// was the problem.
	if !strings.Contains(body, "repo is required") {
		t.Errorf("400 body = %s, want the missing repo named", body)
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

// TestSelfReviewBundleServesSummary pins the recorded change summary's
// place in the served bundle: a change whose store holds a summary gets it
// as the bundle's first section, verbatim, and an unknown change's bundle
// reports it skipped like every other missing source -- the store read
// failing with ErrChangeNotFound is absence, never a 5xx.
func TestSelfReviewBundleServesSummary(t *testing.T) {
	t.Parallel()
	repo := t.TempDir()
	ts, fs := recordTestServer(t, "proj", "kan-1")
	fs.recordedSummary = "what changed and why, grouped by area"
	fs.summaryFound = true

	resp, err := http.Get(ts.URL + selfReviewPath("proj", "kan-1", repo))
	if err != nil {
		t.Fatalf("GET bundle: %v", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	body := string(raw)

	summaryAt := strings.Index(body, "## change summary")
	ledgerAt := strings.Index(body, "## .superpowers/sdd/ledgers/kan-1.md")
	if summaryAt == -1 {
		t.Fatalf("served bundle carries no change summary section:\n%s", body)
	}
	if ledgerAt != -1 && ledgerAt < summaryAt {
		t.Errorf("ledger section precedes the change summary:\n%s", body)
	}
	if !strings.Contains(body, "what changed and why, grouped by area") {
		t.Errorf("summary content not served verbatim:\n%s", body)
	}

	// An unknown change's summary reads as absence, not as a store
	// failure: the bundle still serves, with the source skipped.
	code, body2 := doGet(t, ts, selfReviewPath("proj", "never-heard", repo))
	if code != http.StatusOK {
		t.Fatalf("GET bundle for an unknown change = %d (%s), want 200", code, body2)
	}
	if !strings.Contains(body2, "skipped: change summary (absent)") {
		t.Errorf("unknown change's summary not reported skipped:\n%s", body2)
	}
}

// TestSelfReviewBundleHandlerSummaryStoreFailure pins the summary read's
// own failure branch: a store read of the change summary that fails for a
// real reason — not ErrChangeNotFound — is a 5xx, never a bundle a caller
// could mistake for the change's own, the same contract the run record
// read's failure branch carries.
func TestSelfReviewBundleHandlerSummaryStoreFailure(t *testing.T) {
	t.Parallel()
	ts, fs := recordTestServer(t, "proj", "kan-1")
	fs.changeSummaryErr = errors.New("store exploded")

	code, body := doGet(t, ts, selfReviewPath("proj", "kan-1", t.TempDir()))
	if code != http.StatusInternalServerError {
		t.Fatalf("GET bundle with a failing summary read = %d (%s), want 500", code, body)
	}
}

// TestSelfReviewBundleHandlerPassesPanelRan pins the read the records-loss
// note stands on: a change whose store holds a completed flow.review-panel
// stage run but no dispatch rows gets the loss named loudly in the served
// bundle, not a plain "skipped (absent)" that reads as no panel ever ran.
func TestSelfReviewBundleHandlerPassesPanelRan(t *testing.T) {
	t.Parallel()
	repo := t.TempDir()
	ts, fs := recordTestServer(t, "proj", "kan-1")
	fs.stageCompleted = true

	code, body := doGet(t, ts, selfReviewPath("proj", "kan-1", repo))
	if code != http.StatusOK {
		t.Fatalf("GET bundle = %d (%s), want 200", code, body)
	}
	if !strings.Contains(body, "note: RECORDS LOSS") {
		t.Errorf("served bundle carries no records-loss note:\n%s", body)
	}
}

// TestSelfReviewBundleHandlerPanelKeys pins which stage keys prove a panel
// ran: flow.review and its retired alias flow.review-panel, nothing else.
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

// TestSelfReviewBundleHandlerStageReadFailureIs5xx pins the stage-completed
// read's own failure branch: a store read that fails for a real reason is a
// 5xx, never a bundle a caller could mistake for the change's own — the
// same contract the run record and summary reads carry.
func TestSelfReviewBundleHandlerStageReadFailureIs5xx(t *testing.T) {
	t.Parallel()
	ts, fs := recordTestServer(t, "proj", "kan-1")
	fs.stageCompletedErr = errors.New("store exploded")

	code, body := doGet(t, ts, selfReviewPath("proj", "kan-1", t.TempDir()))
	if code != http.StatusInternalServerError {
		t.Fatalf("GET bundle with a failing stage read = %d (%s), want 500", code, body)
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

// TestSelfReviewBundleReadsRequests pins the bundle handler's requests
// read (KAN-1061): the store's requests reach the bundle as its git-log
// source, and a failed read leaves them empty -- the bundle still serves.
func TestSelfReviewBundleReadsRequests(t *testing.T) {
	t.Parallel()
	repo := bundleGitRepo(t)
	bundleCommit(t, repo, "a.go", "package main\n", "feat(a): the landed request")
	ts, fs := recordTestServer(t, "proj", "kan-1")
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

// SimilarSelfReviewFindings mirrors the store's read loosely: the project's findings whose note contains the query, best first not modelled.
func (f *fakeStore) SimilarSelfReviewFindings(_ context.Context, projectKey, query string, n int) ([]records.SimilarSelfReviewFinding, error) {
	if query == "" || n < 1 || n > 50 {
		return nil, store.ErrSelfReviewFindingInvalid
	}
	out := []records.SimilarSelfReviewFinding{}
	for _, r := range f.selfReviewFindings {
		if r.projectKey == projectKey && strings.Contains(r.finding.Note, query) {
			out = append(out, records.SimilarSelfReviewFinding{SelfReviewFinding: r.finding, Score: 1})
		}
	}
	return out, nil
}

// SimilarSelfReviewFindingsMode is the same read reporting fs.similarMode (default bm25) and fs.similarErr.
func (f *fakeStore) SimilarSelfReviewFindingsMode(ctx context.Context, projectKey, query string, n int) ([]records.SimilarSelfReviewFinding, string, error, error) {
	out, err := f.SimilarSelfReviewFindings(ctx, projectKey, query, n)
	mode := f.similarMode
	if mode == "" {
		mode = "bm25"
	}
	return out, mode, f.similarErr, err
}

// TestSimilarModeHeader: the route reports the store's mode in X-Similar-Mode, and the reason on a fallback.
func TestSimilarModeHeader(t *testing.T) {
	t.Parallel()
	fs := newFakeStore()
	fs.selfReviewFindings = []selfReviewFindingRecord{{projectKey: "p", finding: records.SelfReviewFinding{ID: 1, Note: "stale cache"}}}
	srv := newTestServer(t, fs)
	hdr := func() http.Header {
		resp, err := http.Get(srv.URL + "/api/v1/self-review-similar/p?q=stale")
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp.Header
	}
	if h := hdr(); h.Get("X-Similar-Mode") != "bm25" || h.Get("X-Similar-Error") != "" {
		t.Errorf("default: %v", h)
	}
	fs.similarMode, fs.similarErr = "bm25-fallback", errors.New("embedder down")
	if h := hdr(); h.Get("X-Similar-Mode") != "bm25-fallback" || h.Get("X-Similar-Error") != "embedder down" {
		t.Errorf("fallback: %v", h)
	}
}

// TestSimilarSelfReviewFindingsRoute: GET /api/v1/self-review-similar/{project}?q=&n= returns the matches with a score and
// answers 400 for an empty query or an n outside 1..50.
func TestSimilarSelfReviewFindingsRoute(t *testing.T) {
	t.Parallel()
	fs := newFakeStore()
	fs.selfReviewFindings = []selfReviewFindingRecord{
		{projectKey: "p", finding: records.SelfReviewFinding{ID: 1, Change: "c", Note: "stale cache", Disposition: "noted"}},
	}
	srv := newTestServer(t, fs)
	get := func(path string) (int, string) {
		resp, err := http.Get(srv.URL + "/api/v1/self-review-similar/" + path)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	if code, body := get("p?q=stale"); code != http.StatusOK || !strings.Contains(body, `"score":1`) || !strings.Contains(body, `"id":1`) {
		t.Errorf("match: %d %s, want 200 with the finding and its score", code, body)
	}
	if code, _ := get("p?q="); code != http.StatusBadRequest {
		t.Errorf("empty query: %d, want 400", code)
	}
	if code, _ := get("p?q=x&n=51"); code != http.StatusBadRequest {
		t.Errorf("n=51: %d, want 400", code)
	}
	if code, _ := get("p?q=x&n=abc"); code != http.StatusBadRequest {
		t.Errorf("n=abc: %d, want 400", code)
	}
}
