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
	if err := os.MkdirAll(filepath.Join(repo, ".flow/changes/demo/self-review-context.md"), 0o755); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr strings.Builder
	code := run(context.Background(), routedDeps(), []string{"change", "save", "-addr", srv.URL, "-C", repo, "demo"},
		env.get, strings.NewReader(""), &stdout, &stderr)
	if code != 1 {
		t.Fatalf("exit = %d, want 1; stderr: %s", code, stderr.String())
	}
}

// TestChangeSaveKeepsThePlanFiles pins the plan's files: tasks.md and plan.md
// are each saved when present, and a change with neither saves its bundle alone.
func TestChangeSaveKeepsThePlanFiles(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		label string
		plan  []string
		want  []string
	}{
		{"no plan", nil, []string{"self-review-context.md=bundle"}},
		{"plan.md", []string{"plan.md"}, []string{"plan.md=plan", "self-review-context.md=bundle"}},
		{"both", []string{"tasks.md", "plan.md"}, []string{"tasks.md=plan", "plan.md=plan", "self-review-context.md=bundle"}},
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
			for _, file := range tc.plan {
				writeChangeFile(t, repo, ".flow/changes/demo/"+file, "plan")
			}
			writeChangeFile(t, repo, ".flow/changes/demo/self-review-context.md", "bundle")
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
// measure manifest under .flow/changes/<name>/ of the -C worktree and of every
// other worktree the change's record names, as reports.<repository>.<file>;
// a recorded worktree that is gone is skipped, and a report flowd refuses is
// named on stderr without failing the save.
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
		if strings.HasSuffix(r.PathValue("path"), ".refused-report-1.md") {
			http.Error(w, "too large", http.StatusBadRequest)
			return
		}
		mu.Lock()
		saved[r.PathValue("path")] = in.Body
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	})
	srv := newInProc(genuineDaemon(mux.ServeHTTP))

	writeChangeFile(t, repo, ".flow/changes/demo/self-review-context.md", "bundle\n")
	writeChangeFile(t, repo, ".flow/changes/demo/implementer-report-1.md", "implemented\n")
	writeChangeFile(t, repo, ".flow/changes/demo/refused-report-1.md", "refused\n")
	writeChangeFile(t, repo, ".flow/changes/demo/visual-manifest-task-2.json", "{}\n")
	writeChangeFile(t, repo, ".flow/changes/demo/dispatch-context-group-1.md", "not a report\n")
	writeChangeFile(t, peer, ".flow/changes/demo/verify-report-visual-verify.md", "three departures\n")
	writeChangeFile(t, peer, ".flow/changes/demo/visual-manifest-task-4.json", "{\"pairs\":[]}\n")

	var stdout, stderr strings.Builder
	if code := run(context.Background(), routedDeps(), []string{"change", "save", "-addr", srv.URL, "-C", repo, "demo"},
		env.get, strings.NewReader(""), &stdout, &stderr); code != 0 {
		t.Fatalf("save exit = %d, stderr: %s", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), "too large") {
		t.Errorf("stderr = %q, want it to carry the refused report's answer", stderr.String())
	}
	_, mainCheckout, _ := routedDeps().projectKey(repo)
	_, peerMain, _ := routedDeps().projectKey(peer)
	want := map[string]string{
		"self-review-context.md": "bundle\n",
		"reports." + filepath.Base(mainCheckout) + ".implementer-report-1.md":     "implemented\n",
		"reports." + filepath.Base(mainCheckout) + ".visual-manifest-task-2.json": "{}\n",
		"reports." + filepath.Base(peerMain) + ".verify-report-visual-verify.md":  "three departures\n",
		"reports." + filepath.Base(peerMain) + ".visual-manifest-task-4.json":     "{\"pairs\":[]}\n",
	}
	if !maps.Equal(saved, want) {
		t.Errorf("saved files = %v, want %v (no dispatch-context, no gone worktree)", saved, want)
	}
}
