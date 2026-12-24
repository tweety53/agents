package main

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func writeTestFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestInteractiveCloseWithoutSelfReview pins that `flow interactive close`
// finishes a session whose self-review pass never ran: no
// self-review-context.md on disk and no flow.self-review stage in flowd. The
// worktree and its local and remote branch go and the change ends FINISHED. The
// pushed branch of a handed-off request stays.
func TestInteractiveCloseWithoutSelfReview(t *testing.T) {
	t.Parallel()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	mainDir := filepath.Join(root, "main")
	repo := newFakeRepo(t, mainDir, "main")
	wt := repo.addWorktree(t, filepath.Join(root, "main-worktrees", "demo"), "demo")
	repo.on(mainDir, "", "worktree", "remove", wt)
	// origin holds the handed-off request's branch, for a close that looks.
	repo.on(mainDir, strings.Repeat("a", 40)+"\trefs/heads/demo-r1\n", "ls-remote", "--heads", "origin", "refs/heads/demo-r*")

	env := newTestEnv(t)
	var mu sync.Mutex
	var put map[string]any
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/changes/{project}/{name}", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"name":"demo","state":"IN_PROGRESS","updatedBy":"test"}`))
	})
	mux.HandleFunc("PUT /api/v1/changes/{project}/{name}", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if err := json.NewDecoder(r.Body).Decode(&put); err != nil {
			t.Errorf("decode state PUT: %v", err)
		}
		_, _ = w.Write([]byte(`{}`))
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) })
	srv := newInProc(genuineDaemon(mux.ServeHTTP))

	var stdout, stderr strings.Builder
	if code := run(context.Background(), routedDeps(), []string{"interactive", "close", "-addr", srv.URL, "-C", mainDir, "demo"},
		env.get, strings.NewReader(""), &stdout, &stderr); code != 0 {
		t.Fatalf("close exit = %d, want 0; stderr: %s", code, stderr.String())
	}
	for _, args := range [][]string{{"worktree", "remove", wt}, {"branch", "-D", "demo"}, {"push", "origin", "--delete", "demo"}} {
		if repo.count(args...) != 1 {
			t.Errorf("git %v not run once", args)
		}
	}
	for _, c := range repo.calls {
		if strings.Contains(c, "demo-r1") {
			t.Errorf("close touched a request's branch: %s", c)
		}
	}
	if put["state"] != "FINISHED" {
		t.Errorf("state PUT = %v, want state FINISHED", put)
	}

	// A worktree git refuses to remove stops the close before the state.
	put = nil
	repo.fail(mainDir, 128, "fatal: contains modified or untracked files\n", "worktree", "remove", wt)
	stderr.Reset()
	if code := run(context.Background(), routedDeps(), []string{"interactive", "close", "-addr", srv.URL, "-C", mainDir, "demo"},
		env.get, strings.NewReader(""), &stdout, &stderr); code != 1 || !strings.Contains(stderr.String(), "modified or untracked") || put != nil {
		t.Errorf("refused remove: exit=%d stderr=%q put=%v, want 1 naming git's refusal and no state write", code, stderr.String(), put)
	}
}
