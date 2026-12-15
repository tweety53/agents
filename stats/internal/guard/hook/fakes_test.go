package hook

import (
	"bytes"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/tweety53/agents/stats/internal/guard/core"
	"github.com/tweety53/agents/stats/internal/guard/guardtest"
)

// hookFake is the world a hook runs in under test: its variables, flowd, the `flow` CLI and git,
// all in process. No command starts and no socket opens.
type hookFake struct {
	vars   map[string]string
	store  http.Handler // flowd; nil is unreachable
	rows   string       // `flow record dispatches`' answer; "" is []
	policy string       // `flow policy get`'s answer; "" fails it

	mu    sync.Mutex
	calls []string // every other flow call, its args joined
}

// flowLog is every flow call the hook made but `record dispatches` and `policy get`, one a line.
func (h *hookFake) flowLog() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	var b strings.Builder
	for _, c := range h.calls {
		b.WriteString(c + "\n")
	}
	return b.String()
}

func (h *hookFake) flow(args []string) core.Result {
	switch strings.Join(args[:min(2, len(args))], " ") {
	case "record dispatches":
		rows := h.rows
		if rows == "" {
			rows = "[]"
		}
		return core.Result{Stdout: []byte(rows + "\n")}
	case "policy get":
		if h.policy == "" {
			return core.Result{Code: 1}
		}
		return core.Result{Stdout: []byte(h.policy)}
	}
	h.mu.Lock()
	h.calls = append(h.calls, strings.Join(args, " "))
	h.mu.Unlock()
	return core.Result{}
}

// unreachable is a flowd no request reaches.
type unreachable struct{}

func (unreachable) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("connection refused")
}

// env is h's core.Env reading payload: PATH holds an empty `git` and `flow` (found, never run),
// HOME a fresh directory unless h sets one.
func (h *hookFake) env(t *testing.T, payload string) core.Env {
	t.Helper()
	bin := t.TempDir()
	for _, n := range []string{"git", "flow"} {
		if err := os.WriteFile(filepath.Join(bin, n), nil, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	vars := map[string]string{"PATH": bin, "HOME": t.TempDir(), "FLOW_ADDR": "http://flowd.test"}
	for k, v := range h.vars {
		vars[k] = v
	}
	var tr http.RoundTripper = unreachable{}
	if h.store != nil {
		tr = guardtest.Handler{Handler: h.store}
	}
	return core.Env{
		Getenv:    func(k string) string { return vars[k] },
		LookupEnv: func(k string) (string, bool) { v, ok := vars[k]; return v, ok },
		Environ:   func() []string { return []string{"PATH=" + vars["PATH"]} },
		Stdin:     strings.NewReader(payload),
		HTTP:      tr,
		Exec: func(c core.Call) core.Result {
			switch filepath.Base(c.Name) {
			case "git":
				return fakeGit(c.Args)
			case "flow":
				return h.flow(c.Args)
			}
			return core.Result{Code: 127}
		},
	}
}

// runHook runs `flow-guard hook <name>` on payload in h's world (nil: an empty one).
func runHook(t *testing.T, name, payload string, h *hookFake) (string, int) {
	t.Helper()
	if h == nil {
		h = &hookFake{}
	}
	var out, errb bytes.Buffer
	rc := core.Registry["hook"]([]string{name}, h.env(t, payload), &out, &errb)
	return out.String(), rc
}

// fakeGit answers `git -C <dir> <args>` from the .git files repoFixture and addWorktree write, as
// git would: a main checkout's .git directory, a linked worktree's `gitdir:` file, each HEAD, and
// the main checkout's origin/HEAD. A directory in no repository exits 128.
func fakeGit(args []string) core.Result {
	if len(args) < 2 || args[0] != "-C" {
		return core.Result{Code: 129}
	}
	top := filepath.Clean(args[1])
	for {
		if _, err := os.Lstat(filepath.Join(top, ".git")); err == nil {
			break
		}
		if filepath.Dir(top) == top {
			return core.Result{Stderr: []byte("fatal: not a git repository\n"), Code: 128}
		}
		top = filepath.Dir(top)
	}
	gitDir := filepath.Join(top, ".git")
	if b, err := os.ReadFile(gitDir); err == nil {
		gitDir = strings.TrimSpace(strings.TrimPrefix(string(b), "gitdir:"))
	}
	common := gitDir
	if filepath.Base(filepath.Dir(gitDir)) == "worktrees" {
		common = filepath.Dir(filepath.Dir(gitDir))
	}
	ok := func(s string) core.Result { return core.Result{Stdout: []byte(s + "\n")} }
	read := func(p string) string { b, _ := os.ReadFile(p); return strings.TrimSpace(string(b)) }
	switch strings.Join(args[2:], " ") {
	case "rev-parse --show-toplevel":
		return ok(top)
	case "rev-parse --path-format=absolute --absolute-git-dir":
		return ok(gitDir)
	case "rev-parse --path-format=absolute --git-common-dir":
		return ok(common)
	case "branch --show-current":
		b, onBranch := strings.CutPrefix(read(filepath.Join(gitDir, "HEAD")), "ref: refs/heads/")
		if !onBranch { // detached
			b = ""
		}
		return ok(b)
	case "symbolic-ref -q --short refs/remotes/origin/HEAD":
		if r, found := strings.CutPrefix(read(filepath.Join(common, "refs", "remotes", "origin", "HEAD")), "ref: refs/remotes/"); found {
			return ok(r)
		}
		return core.Result{Code: 1}
	}
	return core.Result{Stderr: []byte("fakeGit: unexpected " + strings.Join(args, " ") + "\n"), Code: 1}
}

// fixtureSHA is the commit a detached fixture worktree sits on.
const fixtureSHA = "0123456789abcdef0123456789abcdef01234567"

// repoFixture is a main checkout on main whose origin/HEAD is main, and linked worktrees of it
// under <main>-worktrees/ on branches x and y: directories and .git files only.
func repoFixture(t *testing.T) (main, linked string) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	main = filepath.Join(root, "repo")
	writeFile(t, filepath.Join(main, ".git", "HEAD"), "ref: refs/heads/main\n")
	writeFile(t, filepath.Join(main, ".git", "refs", "remotes", "origin", "HEAD"), "ref: refs/remotes/origin/main\n")
	linked = filepath.Join(root, "repo-worktrees", "x")
	addWorktree(t, main, linked, "x")
	addWorktree(t, main, filepath.Join(root, "repo-worktrees", "y"), "y")
	return main, linked
}

// addWorktree adds a linked worktree of main at path on branch ("": detached at fixtureSHA).
func addWorktree(t *testing.T, main, path, branch string) {
	t.Helper()
	gitDir := filepath.Join(main, ".git", "worktrees", filepath.Base(path))
	head := fixtureSHA
	if branch != "" {
		head = "ref: refs/heads/" + branch
	}
	writeFile(t, filepath.Join(gitDir, "HEAD"), head+"\n")
	writeFile(t, filepath.Join(path, ".git"), "gitdir: "+gitDir+"\n")
}

func writeFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}
