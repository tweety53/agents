package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/tweety53/agents/stats/internal/records"
)

// TestRunSelfReviewBundlePrintsBundle drives `flow self-review bundle`
// end to end: the project key resolves from -C, the request lands on the
// bundle route for that project and change, and the body is printed
// verbatim on stdout with exit 0.
func TestRunSelfReviewBundlePrintsBundle(t *testing.T) {
	t.Parallel()
	repo := linkedWorktree(t, gitRepo(t), "demo")
	env := newTestEnv(t)

	var gotPath, gotQuery string
	srv := newInProc(genuineDaemon(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotQuery = r.URL.RawQuery
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("# Self-review context bundle for demo\n\nfound: 1 of 6 sources\n"))
	}))

	var stdout, stderr strings.Builder
	code := run(context.Background(), routedDeps(),
		[]string{"self-review", "bundle", "-addr", srv.URL, "-timeout", "500ms", "-C", repo, "-change", "demo"},
		env.get, strings.NewReader(""), &stdout, &stderr)
	if code != 0 {
		t.Fatalf("exit = %d, stderr: %s", code, stderr.String())
	}
	if !strings.HasSuffix(gotPath, "/demo/bundle") || !strings.Contains(gotPath, "/api/v1/self-review/") {
		t.Errorf("request path = %s", gotPath)
	}
	// The resolved worktree must ride to the daemon as the repo
	// parameter, pinned to its VALUE, not just a prefix: the change
	// directory's sources are read from the worktree the caller's own
	// location resolves to, and a regression that sends the main checkout
	// — or nothing — would leave every one of them silently absent.
	resolved, err := filepath.EvalSymlinks(repo)
	if err != nil {
		t.Fatal(err)
	}
	wantRepo := "repo=" + url.QueryEscape(resolved)
	if !strings.Contains(gotQuery, wantRepo) {
		t.Errorf("request query = %q, want %q carried", gotQuery, wantRepo)
	}
	if !strings.Contains(stdout.String(), "# Self-review context bundle for demo") {
		t.Errorf("stdout = %q", stdout.String())
	}
}

// TestRunSelfReviewBundleWaitsPastTheStoreDeadline pins the bundle's own
// default deadline: the daemon assembles it from the worktree and it has no
// fallback, so a bare call waits past the store-write deadline
// (kan-1072 self-review, F3). The daemon's delay runs on synctest's fake
// clock, so the test waits for nothing.
func TestRunSelfReviewBundleWaitsPastTheStoreDeadline(t *testing.T) {
	t.Parallel()
	repo := linkedWorktree(t, gitRepo(t), "demo")
	env := newTestEnv(t)
	synctest.Test(t, func(t *testing.T) {
		srv := newInProc(genuineDaemon(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/bundle") {
				<-time.After(defaultTimeout + 500*time.Millisecond) // synctest fake clock
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("# Self-review context bundle for demo\n"))
		}))
		defer srv.Close()

		var stdout, stderr strings.Builder
		code := run(context.Background(), routedDeps(),
			[]string{"self-review", "bundle", "-addr", srv.URL, "-C", repo, "-change", "demo"},
			env.get, strings.NewReader(""), &stdout, &stderr)
		if code != 0 {
			t.Fatalf("exit = %d, stderr: %s", code, stderr.String())
		}
		if !strings.Contains(stdout.String(), "# Self-review context bundle for demo") {
			t.Errorf("stdout = %q", stdout.String())
		}
	})
}

// TestRunSelfReviewBundleRequiresChange pins the caller mistake: no
// -change is exit 2 and a stderr line, never a request.
func TestRunSelfReviewBundleRequiresChange(t *testing.T) {
	t.Parallel()
	repo := gitRepo(t)
	env := newTestEnv(t)

	var stdout, stderr strings.Builder
	code := run(context.Background(), routedDeps(),
		[]string{"self-review", "bundle", "-addr", "http://127.0.0.1:1", "-C", repo},
		env.get, strings.NewReader(""), &stdout, &stderr)
	if code != 2 {
		t.Fatalf("exit = %d, want 2", code)
	}
	if !strings.Contains(stderr.String(), "-change is required") {
		t.Errorf("stderr = %q", stderr.String())
	}
	if stdout.Len() != 0 {
		t.Errorf("stdout = %q, want nothing", stdout.String())
	}
}

// TestRunSelfReviewBundleUnreachableStoreExitsNonZero carries the read
// contract through the CLI: a store that cannot answer is reported to
// stderr and exits non-zero -- never a partial bundle on stdout a caller
// could mistake for the change's own.
func TestRunSelfReviewBundleUnreachableStoreExitsNonZero(t *testing.T) {
	t.Parallel()
	repo := linkedWorktree(t, gitRepo(t), "demo")
	env := newTestEnv(t)

	srv := newInProc(genuineDaemon(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))

	var stdout, stderr strings.Builder
	code := run(context.Background(), routedDeps(),
		[]string{"self-review", "bundle", "-addr", srv.URL, "-timeout", "500ms", "-C", repo, "-change", "demo"},
		env.get, strings.NewReader(""), &stdout, &stderr)
	if code == 0 {
		t.Fatalf("exit = 0, want non-zero (stderr: %s)", stderr.String())
	}
	if stdout.Len() != 0 {
		t.Errorf("stdout = %q, want nothing on a failed read", stdout.String())
	}
	if !strings.Contains(stderr.String(), "self-review bundle") {
		t.Errorf("stderr = %q, want the failure named", stderr.String())
	}
}

// TestSelfReviewFindingCLI drives `flow self-review finding`: with -kind every enriched flag lands in
// the posted JSON as a suggestion, its angle flow-<kind> and its title the note; without -kind it
// posts a noted row. A missing required flag is exit 2 naming it, before any request; a store
// refusal (400) is exit 2; an unreachable store is exit 1 with exactly the flowd-unreachable line.
func TestSelfReviewFindingCLI(t *testing.T) {
	t.Parallel()
	repo := gitRepo(t)
	env := newTestEnv(t)

	var gotPath string
	var got records.SelfReviewFinding
	srv := newInProc(genuineDaemon(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		got = records.SelfReviewFinding{}
		_ = json.NewDecoder(r.Body).Decode(&got)
		if got.Note == "refuse" {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"store: invalid self-review finding"}`))
			return
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{}`))
	}))

	finding := func(addr string, extra ...string) (int, string, string) {
		var stdout, stderr strings.Builder
		args := append([]string{"self-review", "finding", "-addr", addr, "-timeout", "500ms", "-C", repo}, extra...)
		code := run(context.Background(), routedDeps(), args, env.get, strings.NewReader(""), &stdout, &stderr)
		return code, stdout.String(), stderr.String()
	}
	full := []string{"-change", "demo", "-kind", "cut", "-title", "verify re-ran the UI suite", "-severity", "important",
		"-impact", "+2 fix rounds", "-evidence", "a.go:3", "-root-cause", "why", "-proposal", "delete it (S)", "-files", "a.go, b.go,"}

	if code, _, stderr := finding(srv.URL, full...); code != 0 {
		t.Fatalf("exit = %d, stderr: %s", code, stderr)
	}
	if !strings.HasPrefix(gotPath, "/api/v1/self-review/") || !strings.HasSuffix(gotPath, "/demo/findings") {
		t.Errorf("request path = %s", gotPath)
	}
	want := records.SelfReviewFinding{Change: "demo", Angle: "flow-cut", Note: "verify re-ran the UI suite", Disposition: "suggested", Severity: "important",
		Kind: "cut", Impact: "+2 fix rounds", Evidence: "a.go:3", RootCause: "why", Proposal: "delete it (S)", Files: []string{"a.go", "b.go"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("posted %+v, want %+v", got, want)
	}

	if code, _, _ := finding(srv.URL, "-change", "demo", "-angle", "flow-improvement", "-note", "n"); code != 0 || got.Disposition != "noted" || got.Angle != "flow-improvement" {
		t.Fatalf("noted: exit = %d, posted %+v", code, got)
	}

	for _, missing := range []string{"-change", "-title", "-severity", "-impact", "-evidence", "-root-cause", "-proposal", "-files"} {
		var args []string
		for i := 0; i < len(full); i += 2 {
			if full[i] != missing {
				args = append(args, full[i], full[i+1])
			}
		}
		gotPath = ""
		code, _, stderr := finding(srv.URL, args...)
		if code != 2 || !strings.Contains(stderr, missing+" is required") || gotPath != "" {
			t.Errorf("without %s: exit %d, stderr %q, request %q; want 2 naming it and no request", missing, code, stderr, gotPath)
		}
	}
	for _, missing := range []string{"-angle", "-note"} {
		args := []string{"-change", "demo", "-angle", "a", "-note", "n"}
		i := slices.Index(args, missing)
		args = slices.Delete(args, i, i+2)
		if code, _, stderr := finding(srv.URL, args...); code != 2 || !strings.Contains(stderr, missing+" is required") {
			t.Errorf("noted without %s: exit %d, stderr %q; want 2 naming it", missing, code, stderr)
		}
	}

	if code, _, stderr := finding(srv.URL, "-change", "demo", "-angle", "a", "-note", "refuse"); code != 2 || !strings.Contains(stderr, "invalid self-review finding") {
		t.Errorf("refused write: exit %d, stderr %q; want 2 with the store's message", code, stderr)
	}

	code, stdout, stderr := finding("http://127.0.0.1:1", full...)
	if code != 1 {
		t.Fatalf("unreachable store: exit %d, want 1 (stderr %q)", code, stderr)
	}
	if lines := strings.Split(strings.TrimRight(stderr, "\n"), "\n"); len(lines) != 1 || !strings.HasPrefix(lines[0], "⛔ flow: flowd unreachable") {
		t.Errorf("unreachable store stderr = %q, want exactly the flowd-unreachable line", stderr)
	}
	if stdout != "" {
		t.Errorf("unreachable store stdout = %q, want nothing", stdout)
	}
}

// TestSelfReviewFindingsCLI drives `flow self-review findings`: the rows
// print as a JSON array on stdout, and an unreachable store is non-zero
// with nothing on stdout -- the read's contract, unlike the write's.
func TestSelfReviewFindingsCLI(t *testing.T) {
	t.Parallel()
	repo := gitRepo(t)
	env := newTestEnv(t)

	srv := newInProc(genuineDaemon(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || !strings.HasSuffix(r.URL.Path, "/demo/findings") {
			t.Errorf("request = %s %s", r.Method, r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[{"id":1,"change":"demo","angle":"myflow-fix","note":"n","disposition":"declined","recordedAt":"2026-10-04T00:00:00Z"}]`))
	}))

	read := func(addr string) (int, string) {
		var stdout, stderr strings.Builder
		code := run(context.Background(), routedDeps(),
			[]string{"self-review", "findings", "-addr", addr, "-timeout", "500ms", "-C", repo, "-change", "demo"},
			env.get, strings.NewReader(""), &stdout, &stderr)
		return code, stdout.String()
	}

	code, stdout := read(srv.URL)
	if code != 0 {
		t.Fatalf("exit = %d", code)
	}
	var rows []map[string]any
	if err := json.Unmarshal([]byte(stdout), &rows); err != nil || len(rows) != 1 || rows[0]["disposition"] != "declined" {
		t.Errorf("stdout = %q (err %v), want the one-row JSON array", stdout, err)
	}

	if code, stdout := read("http://127.0.0.1:1"); code == 0 || stdout != "" {
		t.Errorf("unreachable: exit %d, stdout %q; want non-zero and nothing", code, stdout)
	}
}

// TestSelfReviewDeclinedCLI drives `flow self-review declined`: it asks flowd for the project's declined
// findings sharing a file with -files, trimmed, and prints them as a JSON array; a missing -files is 2.
func TestSelfReviewDeclinedCLI(t *testing.T) {
	t.Parallel()
	repo := gitRepo(t)
	env := newTestEnv(t)
	var gotPath, gotChange, gotFiles string
	srv := newInProc(genuineDaemon(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotChange, gotFiles = r.URL.Path, r.URL.Query().Get("change"), r.URL.Query().Get("files")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[{"id":4,"change":"old","angle":"flow-cut","note":"n","disposition":"suggested","reviewStatus":"declined","recordedAt":"2026-10-04T00:00:00Z"}]`))
	}))
	declined := func(args ...string) (int, string, string) {
		var stdout, stderr strings.Builder
		code := run(context.Background(), routedDeps(), append([]string{"self-review", "declined", "-addr", srv.URL, "-timeout", "500ms", "-C", repo}, args...), env.get, strings.NewReader(""), &stdout, &stderr)
		return code, stdout.String(), stderr.String()
	}
	code, stdout, stderr := declined("-change", "demo", "-files", "a.go, b.md")
	var rows []map[string]any
	if code != 0 || json.Unmarshal([]byte(stdout), &rows) != nil || len(rows) != 1 || rows[0]["id"] != float64(4) {
		t.Fatalf("exit %d, stdout %q, stderr %q; want the declined row as JSON", code, stdout, stderr)
	}
	if !strings.HasPrefix(gotPath, "/api/v1/self-review-declined/") || gotChange != "demo" || gotFiles != "a.go,b.md" {
		t.Errorf("request %s change=%q files=%q", gotPath, gotChange, gotFiles)
	}
	if code, _, stderr := declined("-change", "demo"); code != 2 || !strings.Contains(stderr, "-files is required") {
		t.Errorf("without -files: exit %d, stderr %q; want 2 naming it", code, stderr)
	}
}

// TestSelfReviewFindingGetCLI drives `flow self-review finding-get <id>`: the one finding prints as a
// JSON object with its detail, the id may come before or after the flags, an id the project does not
// have or an unreachable store is non-zero with nothing on stdout, and a missing or non-numeric id is 2.
func TestSelfReviewFindingGetCLI(t *testing.T) {
	t.Parallel()
	repo := gitRepo(t)
	env := newTestEnv(t)

	srv := newInProc(genuineDaemon(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/7"):
			_, _ = w.Write([]byte(`{"id":7,"change":"demo","angle":"flow-fix","note":"n","disposition":"suggested","detail":"## Proposal\nx","recordedAt":"2026-10-04T00:00:00Z"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"no such self-review finding"}`))
		}
	}))

	get := func(args ...string) (int, string) {
		var stdout, stderr strings.Builder
		code := run(context.Background(), routedDeps(), append([]string{"self-review", "finding-get"}, args...), env.get, strings.NewReader(""), &stdout, &stderr)
		return code, stdout.String()
	}

	for _, args := range [][]string{
		{"-addr", srv.URL, "-timeout", "500ms", "-C", repo, "7"},
		{"7", "-addr", srv.URL, "-timeout", "500ms", "-C", repo},
	} {
		code, stdout := get(args...)
		var row map[string]any
		if code != 0 || json.Unmarshal([]byte(stdout), &row) != nil || row["id"] != float64(7) || row["detail"] != "## Proposal\nx" {
			t.Errorf("%v: exit %d, stdout %q; want the finding's JSON with its detail", args, code, stdout)
		}
	}
	if code, stdout := get("-addr", srv.URL, "-timeout", "500ms", "-C", repo, "8"); code != 1 || stdout != "" {
		t.Errorf("unknown id: exit %d, stdout %q; want 1 and nothing", code, stdout)
	}
	if code, stdout := get("-addr", "http://127.0.0.1:1", "-timeout", "500ms", "-C", repo, "7"); code == 0 || stdout != "" {
		t.Errorf("unreachable: exit %d, stdout %q; want non-zero and nothing", code, stdout)
	}
	for _, args := range [][]string{{"-C", repo}, {"-C", repo, "abc"}, {"-C", repo, "0"}, {"-C", repo, "1", "2"}} {
		if code, _ := get(args...); code != 2 {
			t.Errorf("%v: exit %d, want 2", args, code)
		}
	}
}

// TestSelfReviewFindingImplementCLI drives `flow self-review finding-implement <id> -commit <sha>`:
// it PATCHes the finding's review status to approved with the landing sha as the reason (idempotent
// on repeat), an unknown id is exit 1 with the store's message, a bad sha or id is 2.
func TestSelfReviewFindingImplementCLI(t *testing.T) {
	t.Parallel()
	repo := gitRepo(t)
	env := newTestEnv(t)
	const sha = "1444d5f772a17d12c479ff47f2d6523514e345d8"

	var bodies []string
	srv := newInProc(genuineDaemon(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPatch && strings.HasSuffix(r.URL.Path, "/findings/7/review") {
			b, _ := io.ReadAll(r.Body)
			bodies = append(bodies, string(b))
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":"no such suggested self-review finding"}`))
	}))

	impl := func(args ...string) (int, string) {
		var stdout, stderr strings.Builder
		code := run(context.Background(), routedDeps(), append([]string{"self-review", "finding-implement", "-addr", srv.URL, "-timeout", "500ms", "-C", repo}, args...), env.get, strings.NewReader(""), &stdout, &stderr)
		return code, stderr.String()
	}
	for i := 0; i < 2; i++ {
		if code, stderr := impl("7", "-commit", sha); code != 0 {
			t.Fatalf("run %d: exit %d, stderr %q; want 0", i, code, stderr)
		}
	}
	var got map[string]string
	if len(bodies) != 2 || json.Unmarshal([]byte(bodies[0]), &got) != nil || got["status"] != "approved" || got["reason"] != "implemented in "+sha {
		t.Errorf("bodies = %q, want two approving with reason %q", bodies, "implemented in "+sha)
	}
	if code, stderr := impl("8", "-commit", sha); code != 1 || !strings.Contains(stderr, "no such suggested") {
		t.Errorf("unknown id: exit %d, stderr %q; want 1 naming the store's message", code, stderr)
	}
	for _, args := range [][]string{{"7"}, {"7", "-commit", "xyz"}, {"abc", "-commit", sha}, {"-commit", sha}} {
		if code, _ := impl(args...); code != 2 {
			t.Errorf("%v: exit %d, want 2", args, code)
		}
	}
}

// linkedWorktree adds a worktree of repo on spectre/<name> and returns its
// path: a /flow change's canonical worktree.
func linkedWorktree(t *testing.T, repo, name string) string {
	t.Helper()
	return repoOf(t, repo).addWorktree(t, filepath.Join(t.TempDir(), "wt"), "spectre/"+name)
}

// TestSelfReviewBundleWritesTheContextFile drives the bundle end to end
// from inside the change's worktree: the CLI asks the daemon to assemble
// it (the assembly itself is internal/api's), prints the bundle and writes the same bytes to
// .superpowers/sdd/<change>/self-review-context.md.
func TestSelfReviewBundleWritesTheContextFile(t *testing.T) {
	t.Parallel()
	repo := gitRepo(t)
	env := newTestEnv(t)
	wt := linkedWorktree(t, repo, "demo")

	var paths []string
	srv := newInProc(genuineDaemon(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		_, _ = w.Write([]byte("# Self-review context bundle for demo (assembled)\n"))
	}))

	var stdout, stderr strings.Builder
	if code := run(context.Background(), routedDeps(), []string{"self-review", "bundle", "-addr", srv.URL, "-C", wt, "-change", "demo"},
		env.get, strings.NewReader(""), &stdout, &stderr); code != 0 {
		t.Fatalf("exit = %d, stderr: %s", code, stderr.String())
	}
	if stdout.String() != "# Self-review context bundle for demo (assembled)\n" {
		t.Errorf("stdout = %q, want the assembled bundle", stdout.String())
	}
	if len(paths) != 1 || strings.HasSuffix(paths[0], "/files/self-review-context.md") {
		t.Errorf("requests = %v, want the assembly route only", paths)
	}
	written, err := os.ReadFile(filepath.Join(wt, ".flow/sdd/demo/self-review-context.md"))
	if err != nil {
		t.Fatalf("context file not written: %v", err)
	}
	if string(written) != stdout.String() {
		t.Errorf("context file differs from the printed bundle:\n%s", written)
	}
}

// TestSelfReviewBundleWithoutWorktreeReadsTheSavedBundle pins the deferred
// path: run from the main checkout, the CLI asks for the saved bundle --
// never the assembly route -- and prints it; flowd holding none is exit 1.
func TestSelfReviewBundleWithoutWorktreeReadsTheSavedBundle(t *testing.T) {
	t.Parallel()
	repo := gitRepo(t)
	env := newTestEnv(t)
	saved := true
	var paths []string
	srv := newInProc(genuineDaemon(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		if !saved {
			http.Error(w, `{"error":"not found"}`, http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte("# Self-review context bundle for demo (saved)\n"))
	}))

	var stdout, stderr strings.Builder
	if code := run(context.Background(), routedDeps(), []string{"self-review", "bundle", "-addr", srv.URL, "-C", repo, "-change", "demo"},
		env.get, strings.NewReader(""), &stdout, &stderr); code != 0 {
		t.Fatalf("exit = %d, stderr: %s", code, stderr.String())
	}
	if stdout.String() != "# Self-review context bundle for demo (saved)\n" {
		t.Errorf("stdout = %q", stdout.String())
	}
	if len(paths) != 1 || !strings.HasSuffix(paths[0], "/demo/files/self-review-context.md") {
		t.Errorf("requests = %v, want only the saved bundle's file", paths)
	}

	other := linkedWorktree(t, repo, "other")
	stdout.Reset()
	paths = nil
	if code := run(context.Background(), routedDeps(), []string{"self-review", "bundle", "-addr", srv.URL, "-C", other, "-change", "demo"},
		env.get, strings.NewReader(""), &stdout, &stderr); code != 0 || len(paths) != 1 || !strings.HasSuffix(paths[0], "/demo/files/self-review-context.md") {
		t.Errorf("another change's worktree: exit = %d requests = %v, want the saved bundle only", code, paths)
	}
	if _, err := os.Stat(filepath.Join(other, ".superpowers/sdd/demo/self-review-context.md")); err == nil {
		t.Errorf("another change's worktree gained a context file")
	}

	saved = false
	stdout.Reset()
	if code := run(context.Background(), routedDeps(), []string{"self-review", "bundle", "-addr", srv.URL, "-C", repo, "-change", "demo"},
		env.get, strings.NewReader(""), &stdout, &stderr); code != 1 || stdout.Len() != 0 {
		t.Errorf("no saved bundle: exit = %d stdout = %q, want 1 and nothing", code, stdout.String())
	}
}
