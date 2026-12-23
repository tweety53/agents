package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// writeChangeFile writes rel under root, creating its directories.
func writeChangeFile(t *testing.T, root, rel, body string) {
	t.Helper()
	p := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestChangeSaveWithoutBundleSavesWhatExists pins the optional bundle: with
// only tasks.md on disk the save exits 0 and keeps tasks.md; with nothing on
// disk it exits 0 and writes nothing.
func TestChangeSaveWithoutBundleSavesWhatExists(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		label string
		plan  bool
		puts  int
	}{{"plan only", true, 1}, {"nothing", false, 0}} {
		t.Run(tc.label, func(t *testing.T) {
			repo := gitRepo(t)
			env := newTestEnv(t)
			puts := 0
			srv := newInProc(genuineDaemon(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPut {
					puts++
				}
				w.WriteHeader(http.StatusNoContent)
			}))
			if tc.plan {
				writeChangeFile(t, repo, ".flow/changes/demo/tasks.md", "# demo\n")
			}
			var stdout, stderr strings.Builder
			code := run(context.Background(), routedDeps(), []string{"change", "save", "-addr", srv.URL, "-C", repo, "demo"},
				env.get, strings.NewReader(""), &stdout, &stderr)
			if code != 0 {
				t.Fatalf("exit = %d, want 0; stderr: %s", code, stderr.String())
			}
			if puts != tc.puts {
				t.Errorf("flowd saw %d PUT(s), want %d", puts, tc.puts)
			}
		})
	}
}

// TestChangeSaveUnreadableFileExitsOne pins that only a missing file is
// skipped: a bundle that exists but cannot be read stops the save.
func TestChangeSaveUnreadableFileExitsOne(t *testing.T) {
	t.Parallel()
	repo := gitRepo(t)
	env := newTestEnv(t)
	srv := newInProc(genuineDaemon(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	if err := os.MkdirAll(filepath.Join(repo, ".flow/sdd/demo/self-review-context.md"), 0o755); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr strings.Builder
	code := run(context.Background(), routedDeps(), []string{"change", "save", "-addr", srv.URL, "-C", repo, "demo"},
		env.get, strings.NewReader(""), &stdout, &stderr)
	if code != 1 {
		t.Fatalf("exit = %d, want 1; stderr: %s", code, stderr.String())
	}
}

// TestChangeSaveReadsEitherPlanOrNone pins the plan's two places: a
// plan under .flow/sdd/<name>/ is saved as tasks.md, plan.md is kept
// beside it, and a change with no plan at all saves its bundle alone.
func TestChangeSaveReadsEitherPlanOrNone(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		label, plan string
		want        []string
	}{
		{"sdd plan", ".flow/sdd/demo/tasks.md", []string{"tasks.md=fast plan", "self-review-context.md=bundle"}},
		{"no plan", "", []string{"self-review-context.md=bundle"}},
		{"both plans", "both", []string{"tasks.md=change plan", "self-review-context.md=bundle"}},
		{"plan.md", ".flow/changes/demo/plan.md", []string{"plan.md=fast plan", "self-review-context.md=bundle"}},
	} {
		t.Run(tc.label, func(t *testing.T) {
			repo := gitRepo(t)
			env := newTestEnv(t)
			var puts []string
			srv := newInProc(genuineDaemon(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPut {
					b, _ := io.ReadAll(r.Body)
					var body struct{ Body string }
					_ = json.Unmarshal(b, &body)
					puts = append(puts, filepath.Base(r.URL.Path)+"="+body.Body)
				}
				w.WriteHeader(http.StatusNoContent)
			}))
			switch tc.plan {
			case "":
			case "both":
				writeChangeFile(t, repo, ".flow/changes/demo/tasks.md", "change plan")
				writeChangeFile(t, repo, ".flow/sdd/demo/tasks.md", "fast plan")
			default:
				writeChangeFile(t, repo, tc.plan, "fast plan")
			}
			writeChangeFile(t, repo, ".flow/sdd/demo/self-review-context.md", "bundle")
			var stdout, stderr strings.Builder
			if code := run(context.Background(), routedDeps(), []string{"change", "save", "-addr", srv.URL, "-C", repo, "demo"},
				env.get, strings.NewReader(""), &stdout, &stderr); code != 0 {
				t.Fatalf("exit = %d, stderr: %s", code, stderr.String())
			}
			if strings.Join(puts, "|") != strings.Join(tc.want, "|") {
				t.Errorf("PUTs = %v, want %v", puts, tc.want)
			}
		})
	}
}

// TestChangeFilePrintsBody pins `flow change file`: the served body on
// stdout verbatim, exit 1 on a 404, and exit 2 when flowd is unreachable.
func TestChangeFilePrintsBody(t *testing.T) {
	t.Parallel()
	repo := gitRepo(t)
	env := newTestEnv(t)
	var gotPath string
	srv := newInProc(genuineDaemon(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		if strings.HasSuffix(r.URL.Path, "/missing.md") {
			http.Error(w, `{"error":"not found"}`, http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
		_, _ = w.Write([]byte("# plan\n"))
	}))

	var stdout, stderr strings.Builder
	if code := run(context.Background(), routedDeps(), []string{"change", "file", "-addr", srv.URL, "-C", repo, "demo", "tasks.md"},
		env.get, strings.NewReader(""), &stdout, &stderr); code != 0 {
		t.Fatalf("exit = %d, stderr: %s", code, stderr.String())
	}
	if stdout.String() != "# plan\n" {
		t.Errorf("stdout = %q", stdout.String())
	}
	if !strings.HasSuffix(gotPath, "/demo/files/tasks.md") {
		t.Errorf("request path = %s", gotPath)
	}

	stdout.Reset()
	if code := run(context.Background(), routedDeps(), []string{"change", "file", "-addr", srv.URL, "-C", repo, "demo", "missing.md"},
		env.get, strings.NewReader(""), &stdout, &stderr); code != 1 || stdout.Len() != 0 {
		t.Errorf("missing file: exit = %d stdout = %q, want 1 and nothing", code, stdout.String())
	}
	if code := run(context.Background(), routedDeps(), []string{"change", "file", "-addr", deadPortAddr(t), "-timeout", "300ms", "-C", repo, "demo", "tasks.md"},
		env.get, strings.NewReader(""), &stdout, &stderr); code != 2 {
		t.Errorf("unreachable store: exit = %d, want 2", code)
	}
}

// TestChangeSaveKeepsEveryWorktreesReports: save keeps each report and
// measure manifest under .flow/sdd/ of the -C worktree and of every
// other worktree the change's record names, as reports.<repository>.<file>;
// a recorded worktree that is gone is skipped.
func TestChangeSaveKeepsEveryWorktreesReports(t *testing.T) {
	t.Parallel()
	repo, peer := gitRepo(t), gitRepo(t)
	env := newTestEnv(t)
	worktrees, _ := json.Marshal(map[string]string{repo: "a", peer: "b", filepath.Join(t.TempDir(), "gone"): "c"})
	var mu sync.Mutex
	saved := map[string]string{}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/changes/{project}/{name}", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprintf(w, `{"name":"demo","worktrees":%s}`, worktrees)
	})
	mux.HandleFunc("PUT /api/v1/changes/{project}/{name}/files/{path...}", func(w http.ResponseWriter, r *http.Request) {
		var in struct{ Body string }
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			t.Errorf("decode PUT body: %v", err)
		}
		mu.Lock()
		saved[r.PathValue("path")] = in.Body
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	})
	srv := newInProc(genuineDaemon(mux.ServeHTTP))

	writeChangeFile(t, repo, ".flow/sdd/demo/self-review-context.md", "bundle\n")
	writeChangeFile(t, repo, ".flow/sdd/implementer-report-1.md", "implemented\n")
	writeChangeFile(t, repo, ".flow/sdd/dispatch-context-group-1.md", "not a report\n")
	writeChangeFile(t, peer, ".flow/sdd/verify-report-visual-verify.md", "three departures\n")
	writeChangeFile(t, peer, ".flow/sdd/visual-manifest-task-4.json", "{\"pairs\":[]}\n")

	var stdout, stderr strings.Builder
	if code := run(context.Background(), routedDeps(), []string{"change", "save", "-addr", srv.URL, "-C", repo, "demo"},
		env.get, strings.NewReader(""), &stdout, &stderr); code != 0 {
		t.Fatalf("save exit = %d, stderr: %s", code, stderr.String())
	}
	_, mainCheckout, _ := routedDeps().projectKey(repo)
	_, peerMain, _ := routedDeps().projectKey(peer)
	want := map[string]string{
		"self-review-context.md": "bundle\n",
		"reports." + filepath.Base(mainCheckout) + ".implementer-report-1.md":    "implemented\n",
		"reports." + filepath.Base(peerMain) + ".verify-report-visual-verify.md": "three departures\n",
		"reports." + filepath.Base(peerMain) + ".visual-manifest-task-4.json":    "{\"pairs\":[]}\n",
	}
	if !maps.Equal(saved, want) {
		t.Errorf("saved files = %v, want %v (no dispatch-context, no gone worktree)", saved, want)
	}
}
