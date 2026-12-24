package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/tweety53/agents/stats/internal/guard/core"
	"github.com/tweety53/agents/stats/internal/guard/integrate"
	"github.com/tweety53/agents/stats/internal/guard/land"
)

// TestTaskUsage: a call that names no valid unit exits 2 before git changes
// anything; a valid one reaches the change worktree -C names.
func TestTaskUsage(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	wt := filepath.Join(t.TempDir(), "wt")
	repo := newFakeRepo(t, wt, "flow/demo")
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"no command", nil, "usage: flow task"},
		{"unknown command", []string{"bogus"}, "unknown task command"},
		{"no unit", []string{"checkout", "demo"}, "exactly two arguments"},
		{"bad change name", []string{"checkout", "../demo", "t1"}, "not a plain change name"},
		{"bad unit", []string{"clean", "demo", "t1/../x"}, "is not t<id>"},
		{"mutation without a round", []string{"clean", "demo", "mutation-"}, "is not t<id>"},
		{"base with a task", []string{"checkout", "-base", "main", "demo", "t1"}, "-base is only for r<n>"},
		{"base with clean", []string{"clean", "demo", "r1", "-base", "main"}, "not defined: -base"},
		{"merge of a mutation copy", []string{"merge", "demo", "mutation-1"}, "merge takes a t<id>"},
		{"merge of a request without a route", []string{"merge", "demo", "r1"}, "How should this land?"},
		{"unknown route", []string{"merge", "-route", "rebase", "demo", "r1"}, "unknown -route"},
		{"PR URL with merge and push", []string{"merge", "-route", "merge and push", "-pr-url", "none", "demo", "r1"}, "-pr-url is only for"},
		{"PR URL with manual", []string{"merge", "-route", "manual", "-pr-url", "https://forge.invalid/1", "demo", "r1"}, "-pr-url is only for"},
		{"bad PR URL", []string{"merge", "-route", "pull request", "-pr-url", "forge.invalid/1", "demo", "r1"}, "neither none nor"},
		{"empty PR URL", []string{"merge", "-route", "pull request", "-pr-url", "", "demo", "r1"}, "-pr-url is empty"},
		{"route with a task", []string{"merge", "-route", "manual", "demo", "t1"}, "-route"},
		{"PR URL with a task", []string{"merge", "-pr-url", "none", "demo", "t1"}, "-pr-url"},
		{"another change's worktree", []string{"checkout", "other", "t1"}, "is not a worktree of change other"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := append([]string{"task"}, tc.args...)
			if len(tc.args) > 1 {
				args = append(args, "-C", wt)
			}
			var out, errb bytes.Buffer
			if code := run(context.Background(), cmdDeps{Exec: fakeGit}, args, env.get, strings.NewReader(""), &out, &errb); code != 2 {
				t.Fatalf("exit %d, want 2; stderr %q", code, errb.String())
			}
			if !strings.Contains(errb.String(), tc.want) {
				t.Errorf("stderr %q, want %q", errb.String(), tc.want)
			}
		})
	}
	for _, c := range repo.calls {
		if strings.Contains(c, "worktree add") || strings.Contains(c, "worktree remove") || strings.Contains(c, "branch -D") || strings.Contains(c, ": git merge ") || strings.Contains(c, "fetch") || strings.Contains(c, ": git push") {
			t.Errorf("a usage error ran %q", c)
		}
	}
}

// TestOpenTaskPlan: the plan is read and ticked in the worktree that holds it,
// which for a second repository of the change is the one flowd records, never
// the one of another project's change of the same name.
func TestOpenTaskPlan(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	own, second, foreign := filepath.Join(root, "own"), filepath.Join(root, "second"), filepath.Join(root, "foreign")
	const unticked = "- [ ] 1. First\n- [x] 2. Second\n"
	for _, wt := range []string{own, foreign} {
		writeTestFile(t, filepath.Join(wt, ".flow/changes/demo/tasks.md"), unticked)
	}
	deps := handlerDeps(genuineDaemon(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"records":[{"projectKey":"f","name":"demo","worktrees":{%q:"a"}},{"projectKey":"o","name":"demo","worktrees":{%q:"a",%q:"b"}}]}`, foreign, own, second)
	}))
	open := func(wt, id string) (integrate.TaskPlan, error) {
		return openTaskPlan(context.Background(), deps, newTestEnv(t).get, wt, "demo", id)
	}
	plan, err := open(second, "1")
	if err != nil || plan.Ticked {
		t.Fatalf("task 1 = %+v, %v, want it unticked", plan, err)
	}
	if err := plan.Tick(); err != nil {
		t.Fatal(err)
	}
	for wt, want := range map[string]string{own: "- [x] 1. First\n- [x] 2. Second\n", foreign: unticked} {
		if got, _ := os.ReadFile(filepath.Join(wt, ".flow/changes/demo/tasks.md")); string(got) != want {
			t.Errorf("%s holds %q, want %q", wt, got, want)
		}
	}
	if plan, err := open(own, "1"); err != nil || !plan.Ticked {
		t.Errorf("task 1 = %+v, %v, want it ticked", plan, err)
	}
	if _, err := open(own, "9"); !errors.Is(err, ErrTaskNotFound) {
		t.Errorf("err = %v, want ErrTaskNotFound", err)
	}
	if _, err := open(filepath.Join(root, "unknown"), "1"); err == nil {
		t.Error("a worktree no record names found a plan")
	}
}

// TestTaskLand: `flow task merge` of a request refuses, on every route, work
// that is not ready, and marks flow.land around the push. Git is fakeGit: the
// worktree's answers stand for origin, the rebase and the push.
func TestTaskLand(t *testing.T) {
	t.Parallel()
	type post struct {
		path string
		body map[string]any
	}
	type fixture struct {
		main, wt string
		repo     *fakeRepo
		env      testEnv
		posts    func() []post
		gh       func(args string) core.Result // nil: gh is not installed
	}
	base, head := strings.Repeat("b", 40), strings.Repeat("h", 40)
	pushes := map[string][]string{
		"merge and push": {"push", "origin", "HEAD:main"},
		"pull request":   {"push", "--force-with-lease", "--force-if-includes", "origin", "kan-1-x-r3"},
		"manual":         {"push", "--force-with-lease", "--force-if-includes", "origin", "kan-1-x-r3"},
	}
	newFixture := func(t *testing.T, push []string) *fixture {
		t.Helper()
		root := physical(t.TempDir())
		main := filepath.Join(root, "main")
		repo := newFakeRepo(t, main, "main")
		wt := repo.addWorktree(t, filepath.Join(root, "main-worktrees", "kan-1-x-r3"), "kan-1-x-r3")
		writeTestFile(t, filepath.Join(wt, ".flow/project.yaml"), "lint:\n  commands: |\n    true\n")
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

		bin := t.TempDir()
		writeTestFile(t, filepath.Join(bin, "gh"), "")
		if err := os.Chmod(filepath.Join(bin, "gh"), 0o755); err != nil {
			t.Fatal(err)
		}
		var mu sync.Mutex
		var got []post
		srv := newInProc(genuineDaemon(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/v1/changes/find" {
				_, _ = w.Write([]byte(`{"records":[{"projectKey":"the-changes-own","name":"kan-1-x"}]}`))
				return
			}
			b, _ := readAll(r)
			var body map[string]any
			_ = json.Unmarshal(b, &body)
			mu.Lock()
			got = append(got, post{r.URL.Path, body})
			mu.Unlock()
			_, _ = w.Write([]byte(`{"stageRunId":1,"attempt":1}`))
		}))
		t.Cleanup(srv.Close)
		env := newTestEnv(t)
		env["PATH"], env["FLOW_RECORDS_ADDR"] = bin, srv.URL
		return &fixture{main: main, wt: wt, repo: repo, env: env, posts: func() []post {
			mu.Lock()
			defer mu.Unlock()
			return append([]post(nil), got...)
		}}
	}
	stamp := func(t *testing.T, fx *fixture, sha string) {
		t.Helper()
		writeTestFile(t, filepath.Join(fx.main, ".git/worktrees/kan-1-x-r3/flow-lint-green"), sha+"\n")
	}
	call := func(fx *fixture, stderr io.Writer, route string, extra ...string) (int, string) {
		deps := routedDeps()
		deps.Exec = func(c core.Call) core.Result {
			if filepath.Base(c.Name) != "gh" {
				return fakeGit(c)
			}
			if fx.gh == nil {
				return core.Result{Stdout: []byte("gh: not logged in\n"), Code: 4}
			}
			return fx.gh(strings.Join(c.Args, " "))
		}
		args := append([]string{"task", "merge", "-C", fx.main, "-route", route, "kan-1-x", "r3"}, extra...)
		var o bytes.Buffer
		code := run(context.Background(), deps, args, fx.env.get, strings.NewReader(""), &o, stderr)
		return code, o.String()
	}
	ended := func(t *testing.T, fx *fixture, outcome string) {
		t.Helper()
		p := fx.posts()
		if len(p) != 2 || p[0].path != "/api/v1/stages/begin" || p[1].path != "/api/v1/stages/end" || p[1].body["outcome"] != outcome {
			t.Fatalf("posts = %v, want a begin and a %s end", p, outcome)
		}
		for _, m := range p {
			if m.body["stage"] != "flow.land" || m.body["request"] != float64(3) || m.body["projectKey"] != "the-changes-own" {
				t.Errorf("mark = %v, want flow.land of request 3 on the change's own project", m.body)
			}
		}
		if m, _ := p[1].body["metrics"].(map[string]any); outcome == "failed" && (m == nil || m["reason"] == nil || m["reason"] == "") {
			t.Errorf("end = %v, want a reason", p[1].body)
		}
	}
	rejected := core.Result{Stderr: []byte(" ! [rejected] (non-fast-forward)\n"), Code: 1}
	moved := strings.Repeat("m", 40)

	for route, push := range pushes {
		for _, tc := range []struct {
			name    string
			prepare func(t *testing.T, fx *fixture)
			want    []string
		}{
			{"dirty", func(t *testing.T, fx *fixture) {
				fx.repo.on(fx.wt, "?? stray.txt\n", "status", "--porcelain", "--untracked-files=all")
			}, []string{"not clean", "stray.txt"}},
			{"not stamped", func(t *testing.T, fx *fixture) {
				if err := os.Remove(filepath.Join(fx.main, ".git/worktrees/kan-1-x-r3/flow-lint-green")); err != nil {
					t.Fatal(err)
				}
			}, []string{"flow-lint-green", "run-verify-list"}},
			{"rebased off the stamp", func(t *testing.T, fx *fixture) {
				fx.repo.on(fx.wt, moved+"\n", "rev-parse", "HEAD")
				fx.repo.on(fx.wt, "", "ls-tree", "-r", "--name-only", moved, "--", ".flow/changes")
			}, []string{"flow-lint-green", "HEAD " + moved}},
			{"conflict", func(t *testing.T, fx *fixture) {
				fx.repo.fail(fx.wt, 1, "CONFLICT (content): Merge conflict in docs/a.md\n", "rebase", "origin/main")
			}, []string{"git rebase origin/main", "git rebase --continue"}},
			{"tracked scratch", func(t *testing.T, fx *fixture) {
				fx.repo.on(fx.wt, ".flow/changes/kan-1-x/land.sh\n", "ls-tree", "-r", "--name-only", head, "--", ".flow/changes")
			}, []string{".flow/changes/kan-1-x/land.sh"}},
			{"unreachable origin", func(t *testing.T, fx *fixture) {
				fx.repo.fail(fx.wt, 128, "fatal: '/origin.git' does not appear to be a git repository\n", "fetch", "origin")
			}, []string{"git fetch origin"}},
			{"invalid settings", func(t *testing.T, fx *fixture) {
				writeTestFile(t, filepath.Join(fx.wt, ".flow/project.yaml"), "glosary: g.md\n")
			}, []string{"unknown key `glosary`"}},
			{"outdated settings", func(t *testing.T, fx *fixture) {
				if err := os.Remove(filepath.Join(fx.wt, ".flow/project.yaml")); err != nil {
					t.Fatal(err)
				}
				writeTestFile(t, filepath.Join(fx.wt, ".flow/project.md"), "## lint\n")
			}, []string{"merge the base branch"}},
		} {
			t.Run(route+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				fx := newFixture(t, push)
				stamp(t, fx, head)
				tc.prepare(t, fx)
				var stderr bytes.Buffer
				if code, stdout := call(fx, &stderr, route); code != 1 || stdout != "" {
					t.Errorf("exit=%d stdout=%q stderr=%q, want 1 and no output", code, stdout, stderr.String())
				}
				for _, w := range tc.want {
					if !strings.Contains(stderr.String(), w) {
						t.Errorf("stderr=%q, want it naming %q", stderr.String(), w)
					}
				}
				if n, p := fx.repo.count(push...), fx.posts(); n != 0 || len(p) != 0 {
					t.Errorf("a refused landing pushed %d time(s) and posted %v", n, p)
				}
			})
		}

		for _, tc := range []struct {
			name    string
			answers []core.Result
			moves   bool // the base's new tip takes HEAD off the lint stamp
			pushes  int
			want    string // "" lands
		}{
			{"declined", []core.Result{{Stderr: []byte(" ! [remote rejected] (pre-receive hook declined)\n"), Code: 1}}, false, 1, "hook declined"},
			{"rejected once", []core.Result{rejected, {}}, false, 2, ""},
			{"rejected twice", []core.Result{rejected}, false, 2, "push rejected"},
			{"base moved under the push", []core.Result{rejected, {}}, true, 1, "flow-lint-green"},
		} {
			t.Run(route+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				fx := newFixture(t, push)
				stamp(t, fx, head)
				fx.repo.seq(fx.wt, push, tc.answers...)
				if tc.moves {
					fx.repo.seq(fx.wt, []string{"rev-parse", "HEAD"}, core.Result{Stdout: []byte(head + "\n")}, core.Result{Stdout: []byte(moved + "\n")})
					fx.repo.on(fx.wt, "", "ls-tree", "-r", "--name-only", moved, "--", ".flow/changes")
				}
				fx.gh = func(string) core.Result { return core.Result{Stdout: []byte("https://forge.invalid/1\n")} }
				code, outcome := 0, "completed"
				if tc.want != "" {
					code, outcome = 1, "failed"
				}
				var stderr bytes.Buffer
				if got, _ := call(fx, &stderr, route); got != code || fx.repo.count(push...) != tc.pushes || !strings.Contains(stderr.String(), tc.want) {
					t.Fatalf("exit=%d pushes=%d stderr=%q, want %d after %d naming %q", got, fx.repo.count(push...), stderr.String(), code, tc.pushes, tc.want)
				}
				ended(t, fx, outcome)
			})
		}
	}

	landed := "commit: " + head + "\nbase: " + base + "\n"
	const view = "pr view kan-1-x-r3 --json state,url -q select(.state == \"OPEN\") | .url"
	const create = "pr create --fill --base main --head kan-1-x-r3"
	gh := func(answers map[string]string) func(string) core.Result {
		return func(args string) core.Result {
			out, ok := answers[args]
			if !ok {
				return core.Result{Stderr: []byte("unexpected gh " + args), Code: 1}
			}
			return core.Result{Stdout: []byte(out)}
		}
	}
	for _, tc := range []struct {
		name, route string
		extra       []string
		gh          func(string) core.Result
		want        string // "" is refused after the push
	}{
		{"merge and push", "merge and push", nil, nil, landed},
		{"manual", "manual", nil, nil, landed},
		{"open PR reused", "pull request", nil, gh(map[string]string{view: "https://forge.invalid/7\n"}), landed + "pr: https://forge.invalid/7\n"},
		{"PR created", "pull request", nil, gh(map[string]string{view: "", create: "Creating\nhttps://forge.invalid/8\n"}), landed + "pr: https://forge.invalid/8\n"},
		{"no usable gh", "pull request", nil, nil, ""},
		{"PR given", "pull request", []string{"-pr-url", "https://forge.invalid/9"}, nil, landed + "pr: https://forge.invalid/9\n"},
		{"no PR", "pull request", []string{"-pr-url", "none"}, nil, landed + "pr: none\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			push := pushes[tc.route]
			fx := newFixture(t, push)
			stamp(t, fx, head)
			fx.gh = tc.gh
			code, outcome := 0, "completed"
			if tc.want == "" {
				code, outcome = 1, "failed"
			}
			var stderr bytes.Buffer
			got, stdout := call(fx, &stderr, tc.route, tc.extra...)
			if got != code || stdout != tc.want || fx.repo.count(push...) != 1 {
				t.Fatalf("exit=%d stdout=%q pushes=%d stderr=%q, want %d and %q after one push", got, stdout, fx.repo.count(push...), stderr.String(), code, tc.want)
			}
			if tc.want == "" && !strings.Contains(stderr.String(), "-pr-url <url|none>") {
				t.Errorf("stderr=%q, want the re-run with -pr-url", stderr.String())
			}
			if tc.route != "merge and push" && fx.repo.count(pushes["merge and push"]...) != 0 {
				t.Error("the base branch was pushed")
			}
			ended(t, fx, outcome)
		})
	}

	t.Run("waits for the landing lock", func(t *testing.T) {
		t.Parallel()
		push := pushes["merge and push"]
		fx := newFixture(t, push)
		stamp(t, fx, head)
		release, err := land.Lock(fakeGit, nil, fx.wt, nil)
		if err != nil {
			t.Fatal(err)
		}
		waiting := &signalWriter{match: "waiting for the landing lock", hit: make(chan struct{})}
		done := make(chan int)
		go func() {
			code, _ := call(fx, waiting, "merge and push")
			done <- code
		}()
		select {
		case code := <-done:
			release()
			t.Fatalf("exit %d while another landing held the lock", code)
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
