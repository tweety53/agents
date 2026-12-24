package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/tweety53/agents/stats/internal/guard/core"
	"github.com/tweety53/agents/stats/internal/guard/land"
)

// TestInteractiveLand pins `flow interactive land` (kan-1081 self-review,
// F4): one call rebases, checks the scratch and the lint stamp on the
// rebased HEAD, and pushes, marking flow.land around the push. Git is
// fakeGit: the worktree's answers stand for origin, the rebase and the push.
func TestInteractiveLand(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	type post struct {
		path string
		body map[string]any
	}
	type fixture struct {
		wt    string
		repo  *fakeRepo
		posts func() []post
		srv   *inProc
	}
	base, head := strings.Repeat("b", 40), strings.Repeat("h", 40)
	push := []string{"push", "origin", "HEAD:main"}
	newFixture := func(t *testing.T) fixture {
		t.Helper()
		wt := filepath.Join(t.TempDir(), "wt")
		repo := newFakeRepo(t, wt, "kan-1-x")
		writeTestFile(t, filepath.Join(wt, ".gitignore"), ".flow/changes/\n")
		writeTestFile(t, filepath.Join(wt, ".flow/project.yaml"), "lint:\n  commands: |\n    true\n")
		if err := os.MkdirAll(filepath.Join(wt, ".flow/changes/kan-1-x"), 0o755); err != nil {
			t.Fatal(err)
		}
		repo.on(wt, "", "status", "--porcelain", "--untracked-files=all")
		repo.on(wt, "/origin.git\n", "remote", "get-url", "origin")
		repo.on(wt, "", "-c", "core.askpass=true", "fetch", "--quiet", "origin")
		repo.on(wt, "origin/main\n", "symbolic-ref", "--quiet", "--short", "refs/remotes/origin/HEAD")
		repo.on(wt, "", "fetch", "origin")
		repo.on(wt, "", "rebase", "origin/main")
		repo.on(wt, base+"\n", "rev-parse", "origin/main")
		repo.on(wt, head+"\n", "rev-parse", "HEAD")
		repo.on(wt, "", "ls-tree", "-r", "--name-only", head, "--", ".flow/changes")
		repo.on(wt, "", push...)
		repo.on(wt, "", "merge-base", "--is-ancestor", "HEAD", "origin/main")

		var mu sync.Mutex
		var got []post
		srv := newInProc(genuineDaemon(func(w http.ResponseWriter, r *http.Request) {
			b, _ := readAll(r)
			var body map[string]any
			_ = json.Unmarshal(b, &body)
			mu.Lock()
			got = append(got, post{r.URL.Path, body})
			mu.Unlock()
			_, _ = w.Write([]byte(`{"stageRunId":1,"attempt":1}`))
		}))
		t.Cleanup(srv.Close)
		return fixture{wt: wt, repo: repo, srv: srv, posts: func() []post {
			mu.Lock()
			defer mu.Unlock()
			return append([]post(nil), got...)
		}}
	}
	stamp := func(t *testing.T, fx fixture, sha string) {
		t.Helper()
		writeTestFile(t, filepath.Join(fx.wt, ".git", "flow-lint-green"), sha+"\n")
	}
	landCall := func(fx fixture, extra ...string) (int, string, string) {
		args := []string{"interactive", "land", "-addr", fx.srv.URL, "-timeout", "2s", "-C", fx.wt}
		if extra == nil {
			extra = []string{"-change", "kan-1-x", "-n", "3", "-harness", "claude-code", "-session-token", "fi-k1-20261109T100000Z"}
		}
		var o, e bytes.Buffer
		code := run(context.Background(), routedDeps(), append(args, extra...), env.get, strings.NewReader(""), &o, &e)
		return code, o.String(), e.String()
	}
	refused := func(t *testing.T, fx fixture, code int, stderr string, want ...string) {
		t.Helper()
		if code != 1 {
			t.Errorf("exit=%d stderr=%q, want 1", code, stderr)
		}
		for _, w := range want {
			if !strings.Contains(stderr, w) {
				t.Errorf("stderr=%q, want it naming %q", stderr, w)
			}
		}
		if n := fx.repo.count(push...); n != 0 {
			t.Errorf("a refused land pushed %d time(s)", n)
		}
		if p := fx.posts(); len(p) != 0 {
			t.Errorf("a refused land posted %v", p)
		}
	}
	failedEnd := func(t *testing.T, fx fixture) {
		t.Helper()
		p := fx.posts()
		if len(p) != 2 || p[0].path != "/api/v1/stages/begin" || p[1].body["outcome"] != "failed" {
			t.Fatalf("posts = %v, want a begin and a failed end", p)
		}
		if m, _ := p[1].body["metrics"].(map[string]any); m == nil || m["reason"] == nil || m["reason"] == "" {
			t.Errorf("end = %v, want a reason", p[1].body)
		}
	}

	t.Run("waits for the landing lock", func(t *testing.T) {
		t.Parallel()
		fx := newFixture(t)
		stamp(t, fx, head)
		release, err := land.Lock(fakeGit, nil, fx.wt, nil)
		if err != nil {
			t.Fatal(err)
		}
		// The land's stderr signals once it prints the waiting line: it
		// has met the held lock and blocks on it.
		waiting := &signalWriter{match: "waiting for the landing lock", hit: make(chan struct{})}
		done := make(chan int)
		go func() {
			var o bytes.Buffer
			done <- run(context.Background(), routedDeps(), []string{"interactive", "land", "-addr", fx.srv.URL, "-timeout", "2s", "-C", fx.wt,
				"-change", "kan-1-x", "-n", "3", "-harness", "claude-code", "-session-token", "fi-k1-20261109T100000Z"},
				env.get, strings.NewReader(""), &o, waiting)
		}()
		select {
		case code := <-done:
			release()
			t.Fatalf("land exited %d while another landing held the lock", code)
		case <-waiting.hit:
		}
		if n := fx.repo.count(push...); n != 0 {
			t.Fatalf("pushed %d time(s) while another landing held the lock", n)
		}
		release()
		if code := <-done; code != 0 || fx.repo.count(push...) != 1 {
			t.Fatalf("exit=%d pushes=%d after the lock was released, want 0 and one push", code, fx.repo.count(push...))
		}
	})

	t.Run("landed", func(t *testing.T) {
		t.Parallel()
		fx := newFixture(t)
		stamp(t, fx, head)
		code, stdout, stderr := landCall(fx)
		if code != 0 || stdout != "commit: "+head+"\nbase: "+base+"\n" {
			t.Fatalf("exit=%d stdout=%q stderr=%q", code, stdout, stderr)
		}
		if n := fx.repo.count(push...); n != 1 {
			t.Errorf("pushes = %d, want 1", n)
		}
		p := fx.posts()
		if len(p) != 2 || p[0].path != "/api/v1/stages/begin" || p[1].path != "/api/v1/stages/end" {
			t.Fatalf("posts = %v, want one begin and one end", p)
		}
		if p[0].body["stage"] != "flow.land" || p[0].body["request"] != float64(3) {
			t.Errorf("begin = %v, want flow.land carrying request 3", p[0].body)
		}
		if p[1].body["outcome"] != "completed" || p[1].body["request"] != float64(3) {
			t.Errorf("end = %v, want completed carrying request 3", p[1].body)
		}
	})
	t.Run("dirty", func(t *testing.T) {
		t.Parallel()
		fx := newFixture(t)
		stamp(t, fx, head)
		fx.repo.on(fx.wt, "?? stray.txt\n", "status", "--porcelain", "--untracked-files=all")
		code, _, stderr := landCall(fx)
		refused(t, fx, code, stderr, "not clean", "stray.txt")
	})
	t.Run("not stamped", func(t *testing.T) {
		t.Parallel()
		fx := newFixture(t)
		code, _, stderr := landCall(fx)
		refused(t, fx, code, stderr, "flow-lint-green")
	})
	t.Run("rebased", func(t *testing.T) {
		t.Parallel()
		fx := newFixture(t)
		stamp(t, fx, head)
		// The rebase onto a moved origin/main leaves HEAD off the stamp.
		rebased := strings.Repeat("r", 40)
		fx.repo.on(fx.wt, rebased+"\n", "rev-parse", "HEAD")
		fx.repo.on(fx.wt, "", "ls-tree", "-r", "--name-only", rebased, "--", ".flow/changes")
		code, _, stderr := landCall(fx)
		refused(t, fx, code, stderr, "flow-lint-green", "HEAD "+rebased)
	})
	t.Run("conflict", func(t *testing.T) {
		t.Parallel()
		fx := newFixture(t)
		stamp(t, fx, head)
		fx.repo.fail(fx.wt, 1, "CONFLICT (content): Merge conflict in docs/a.md\n", "rebase", "origin/main")
		code, _, stderr := landCall(fx)
		refused(t, fx, code, stderr, "git rebase origin/main", "git rebase --continue", "land again")
	})
	t.Run("tracked scratch", func(t *testing.T) {
		t.Parallel()
		fx := newFixture(t)
		stamp(t, fx, head)
		path := ".flow/changes/kan-1-x/land.sh"
		fx.repo.on(fx.wt, path+"\n", "ls-tree", "-r", "--name-only", head, "--", ".flow/changes")
		code, _, stderr := landCall(fx)
		refused(t, fx, code, stderr, path)
	})
	t.Run("rejected", func(t *testing.T) {
		t.Parallel()
		fx := newFixture(t)
		stamp(t, fx, head)
		fx.repo.fail(fx.wt, 1, " ! [remote rejected] HEAD -> main (pre-receive hook declined)\n", push...)
		code, _, stderr := landCall(fx)
		if code != 1 || fx.repo.count(push...) != 1 {
			t.Fatalf("exit=%d stderr=%q pushes=%d, want 1 after one push", code, stderr, fx.repo.count(push...))
		}
		failedEnd(t, fx)
	})
	t.Run("rejected once, retried", func(t *testing.T) {
		t.Parallel()
		fx := newFixture(t)
		stamp(t, fx, head)
		// The first push is refused as a moved base would be; the landing
		// re-syncs and pushes once more, inside one flow.land stage.
		fx.repo.seq(fx.wt, push, core.Result{Stderr: []byte(" ! [rejected] HEAD -> main (non-fast-forward)\n"), Code: 1}, core.Result{})
		code, stdout, stderr := landCall(fx)
		if code != 0 || fx.repo.count(push...) != 2 || !strings.Contains(stdout, "commit: "+head) {
			t.Fatalf("exit=%d pushes=%d stdout=%q stderr=%q", code, fx.repo.count(push...), stdout, stderr)
		}
		if p := fx.posts(); len(p) != 2 || p[1].body["outcome"] != "completed" {
			t.Fatalf("posts = %v, want one begin and one completed end", p)
		}
	})
	t.Run("unreachable origin", func(t *testing.T) {
		t.Parallel()
		fx := newFixture(t)
		stamp(t, fx, head)
		fx.repo.fail(fx.wt, 128, "fatal: '/origin.git' does not appear to be a git repository\n", "fetch", "origin")
		fx.repo.fail(fx.wt, 128, "fatal: '/origin.git' does not appear to be a git repository\n", "-c", "core.askpass=true", "fetch", "--quiet", "origin")
		code, _, stderr := landCall(fx)
		if code != 1 || !strings.Contains(stderr, "git fetch origin") || strings.Contains(stderr, "Conflict") {
			t.Errorf("exit=%d stderr=%q, want the bare fetch error, no Conflict hint", code, stderr)
		}
	})
	t.Run("base moved under the push", func(t *testing.T) {
		t.Parallel()
		fx := newFixture(t)
		stamp(t, fx, head)
		// The first push is rejected while main really moves: the retry's
		// rebase moves HEAD off the stamp, and with no Lint hook that is the
		// flow-lint-green refusal — one push, the stage ended failed once.
		moved := strings.Repeat("m", 40)
		fx.repo.seq(fx.wt, push, core.Result{Stderr: []byte(" ! [rejected] HEAD -> main (non-fast-forward)\n"), Code: 1}, core.Result{})
		fx.repo.seq(fx.wt, []string{"rev-parse", "HEAD"}, core.Result{Stdout: []byte(head + "\n")}, core.Result{Stdout: []byte(moved + "\n")})
		fx.repo.on(fx.wt, "", "ls-tree", "-r", "--name-only", moved, "--", ".flow/changes")
		code, _, stderr := landCall(fx)
		if code != 1 || !strings.Contains(stderr, "is not the commit a green lint list stamped") {
			t.Fatalf("exit=%d stderr=%q, want the flow-lint-green refusal", code, stderr)
		}
		if n := fx.repo.count(push...); n != 1 {
			t.Errorf("pushes = %d, want one", n)
		}
		failedEnd(t, fx)
	})
	// Refused settings are not "no lint list": nothing is pushed.
	for name, c := range map[string][3]string{
		"invalid settings":  {"project.yaml", "glosary: g.md\n", "unknown key `glosary`"},
		"outdated settings": {"project.md", "## lint\n", "merge the base branch"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fx := newFixture(t)
			stamp(t, fx, head)
			if err := os.Remove(filepath.Join(fx.wt, ".flow/project.yaml")); err != nil {
				t.Fatal(err)
			}
			writeTestFile(t, filepath.Join(fx.wt, ".flow", c[0]), c[1])
			code, _, stderr := landCall(fx)
			refused(t, fx, code, stderr, c[2])
		})
	}
	t.Run("usage", func(t *testing.T) {
		t.Parallel()
		fx := newFixture(t)
		for name, args := range map[string][]string{
			"no -n": {"-change", "kan-1-x", "-harness", "h", "-session-token", "fi-k1-20261109T100000Z"},
		} {
			if code, _, stderr := landCall(fx, args...); code != 2 {
				t.Errorf("%s: exit=%d stderr=%q, want 2", name, code, stderr)
			}
		}
		var o, e bytes.Buffer
		if code := run(context.Background(), routedDeps(), []string{"interactive"}, env.get, strings.NewReader(""), &o, &e); code != 2 {
			t.Errorf("no verb: exit=%d, want 2", code)
		}
	})
}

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
// worktree and its local and remote branch go and the change ends FINISHED.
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

// signalWriter closes hit the first time a write carries match.
type signalWriter struct {
	mu    sync.Mutex
	match string
	hit   chan struct{}
	seen  bool
}

func (w *signalWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.seen && strings.Contains(string(p), w.match) {
		w.seen = true
		close(w.hit)
	}
	return len(p), nil
}
