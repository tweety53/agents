package main

import (
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tweety53/agents/stats/internal/guard/core"
)

// fakeGit is the git every test's cmdDeps runs (routedDeps, handlerDeps):
// no process is spawned. A call's directory (its `-C`, else Call.Dir) picks
// the registered fakeRepo worktree holding it; outside every one, git
// answers as outside a repository (exit 128). In a worktree, a canned
// answer (fakeRepo.on/fail) for the argument list after `-C <dir>` wins;
// otherwise the repository-shape queries below are answered from the
// worktree list, and any other call exits 127 naming itself.
func fakeGit(c core.Call) core.Result {
	if filepath.Base(c.Name) != "git" {
		return core.Result{Stderr: []byte(c.Name + ": command not found\n"), Code: 127}
	}
	dir, args := c.Dir, c.Args
	if len(args) >= 2 && args[0] == "-C" {
		dir, args = args[1], args[2:]
	}
	repo, wt, ok := fakeRepoAt(dir)
	if !ok {
		return core.Result{Stderr: []byte("fatal: not a git repository (or any of the parent directories): .git\n"), Code: 128}
	}
	key := strings.Join(args, " ")
	repo.mu.Lock()
	repo.calls = append(repo.calls, wt.dir+": git "+key)
	var r core.Result
	seq, canned := repo.answers[wt.dir+"\x00"+key]
	if canned {
		r = seq[0]
		if len(seq) > 1 {
			repo.answers[wt.dir+"\x00"+key] = seq[1:]
		}
	}
	repo.mu.Unlock()
	if canned {
		if c.Combined {
			r.Stdout = append(append([]byte{}, r.Stdout...), r.Stderr...)
			r.Stderr = nil
		}
		return r
	}
	out := func(s string) core.Result { return core.Result{Stdout: []byte(s + "\n")} }
	gitDir := repo.gitDir(wt)
	switch {
	case key == "rev-parse --show-toplevel":
		return out(wt.dir)
	case key == "rev-parse --git-common-dir", key == "rev-parse --path-format=absolute --git-common-dir":
		return out(filepath.Join(repo.root, ".git"))
	case key == "rev-parse --git-dir", key == "rev-parse --absolute-git-dir":
		return out(gitDir)
	case strings.HasPrefix(key, "rev-parse --path-format=absolute --git-path "):
		return out(filepath.Join(gitDir, strings.TrimPrefix(key, "rev-parse --path-format=absolute --git-path ")))
	case key == "rev-parse --abbrev-ref HEAD":
		if wt.branch == "" {
			return out("HEAD")
		}
		return out(wt.branch)
	case key == "symbolic-ref --short HEAD", key == "symbolic-ref --short -q HEAD":
		if wt.branch == "" {
			return core.Result{Code: 1}
		}
		return out(wt.branch)
	case key == "branch --show-current":
		if wt.branch == "" {
			return core.Result{}
		}
		return out(wt.branch)
	case key == "worktree list --porcelain":
		var b strings.Builder
		repo.mu.Lock()
		for _, w := range repo.wts {
			fmt.Fprintf(&b, "worktree %s\nHEAD %s\n", w.dir, strings.Repeat("0", 40))
			if w.branch == "" {
				b.WriteString("detached\n\n")
			} else {
				fmt.Fprintf(&b, "branch refs/heads/%s\n\n", w.branch)
			}
		}
		repo.mu.Unlock()
		return core.Result{Stdout: []byte(b.String())}
	case len(args) == 4 && key == "show -s --format=%cI "+args[3]:
		repo.mu.Lock()
		defer repo.mu.Unlock()
		for _, c := range repo.commits {
			if c.sha == args[3] {
				return out(c.at.Format(time.RFC3339))
			}
		}
		return core.Result{Stderr: []byte("fatal: bad object " + args[3] + "\n"), Code: 128}
	case len(args) == 5 && strings.HasPrefix(args[3], "--before=") && key == "log -1 --format=%cI "+args[3]+" HEAD":
		before, err := time.Parse(time.RFC3339, strings.TrimPrefix(args[3], "--before="))
		if err != nil {
			return core.Result{Code: 128}
		}
		repo.mu.Lock()
		defer repo.mu.Unlock()
		var newest *fakeCommit
		for i, c := range repo.commits {
			if !c.at.After(before) && (newest == nil || c.at.After(newest.at)) {
				newest = &repo.commits[i]
			}
		}
		if newest == nil {
			return core.Result{}
		}
		return out(newest.at.Format(time.RFC3339))
	}
	return core.Result{Stderr: []byte("git " + key + ": not answered by the fake\n"), Code: 127}
}

// fakeRepos is every registered fakeRepo, by its main checkout.
var fakeRepos sync.Map // string -> *fakeRepo

// fakeRepo is one repository fakeGit answers for: its main checkout and
// linked worktrees, each on a branch ("" detached), and canned answers.
type fakeRepo struct {
	root string // the main checkout, symlinks resolved

	mu      sync.Mutex
	wts     []fakeWT                 // wts[0] is the main checkout
	answers map[string][]core.Result // each call takes the first; the last repeats
	calls   []string
	commits []fakeCommit // answers `show -s --format=%cI` and `log -1 --before`
}

type fakeWT struct{ dir, branch string }

type fakeCommit struct {
	sha string
	at  time.Time
}

// commit records a commit whose committer time is at (RFC 3339) and
// returns its sha.
func (r *fakeRepo) commit(t *testing.T, at string) string {
	t.Helper()
	when, err := time.Parse(time.RFC3339, at)
	if err != nil {
		t.Fatal(err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	sum := sha1.Sum([]byte(fmt.Sprintf("%s %d %s", r.root, len(r.commits), at)))
	c := fakeCommit{hex.EncodeToString(sum[:]), when}
	r.commits = append(r.commits, c)
	return c.sha
}

// newFakeRepo registers a repository whose main checkout is dir (created
// with an empty .git/, so files git keeps there can be written) on branch,
// until t ends.
func newFakeRepo(t *testing.T, dir, branch string) *fakeRepo {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(dir, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	root := physical(dir)
	r := &fakeRepo{root: root, wts: []fakeWT{{root, branch}}, answers: map[string][]core.Result{}}
	fakeRepos.Store(root, r)
	t.Cleanup(func() { fakeRepos.Delete(root) })
	return r
}

// repoOf is the registered repository dir belongs to.
func repoOf(t *testing.T, dir string) *fakeRepo {
	t.Helper()
	r, _, ok := fakeRepoAt(dir)
	if !ok {
		t.Fatalf("%s is in no fake repository", dir)
	}
	return r
}

// fakeRepoAt is the repository and worktree holding dir (the deepest
// worktree when they nest).
func fakeRepoAt(dir string) (*fakeRepo, fakeWT, bool) {
	p := physical(dir)
	var best *fakeRepo
	var bestWT fakeWT
	fakeRepos.Range(func(_, v any) bool {
		r := v.(*fakeRepo)
		r.mu.Lock()
		defer r.mu.Unlock()
		for _, w := range r.wts {
			if (p == w.dir || strings.HasPrefix(p, w.dir+"/")) && len(w.dir) > len(bestWT.dir) {
				best, bestWT = r, w
			}
		}
		return true
	})
	return best, bestWT, best != nil
}

// physical is p absolute with symlinks resolved, as git prints paths; a
// path that does not exist yet resolves its nearest existing parent.
func physical(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		return p
	}
	if r, err := filepath.EvalSymlinks(abs); err == nil {
		return r
	}
	if parent := filepath.Dir(abs); parent != abs {
		return filepath.Join(physical(parent), filepath.Base(abs))
	}
	return abs
}

// gitDir is wt's own git directory: .git for the main checkout,
// .git/worktrees/<base> for a linked one.
func (r *fakeRepo) gitDir(wt fakeWT) string {
	if wt.dir == r.root {
		return filepath.Join(r.root, ".git")
	}
	return filepath.Join(r.root, ".git", "worktrees", filepath.Base(wt.dir))
}

// addWorktree links a worktree at dir on branch, creating dir and its git
// directory, and returns dir.
func (r *fakeRepo) addWorktree(t *testing.T, dir, branch string) string {
	t.Helper()
	wt := fakeWT{physical(dir), branch}
	for _, d := range []string{dir, r.gitDir(wt)} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	wt.dir = physical(dir)
	r.mu.Lock()
	r.wts = append(r.wts, wt)
	r.mu.Unlock()
	return dir
}

// checkout puts the worktree holding dir on branch ("" detaches it).
func (r *fakeRepo) checkout(dir, branch string) {
	p := physical(dir)
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := range r.wts {
		if r.wts[i].dir == p {
			r.wts[i].branch = branch
		}
	}
}

// on answers `git -C <dir> <args>` with stdout out, exit 0.
func (r *fakeRepo) on(dir, out string, args ...string) {
	r.answer(dir, core.Result{Stdout: []byte(out)}, args)
}

// fail answers `git -C <dir> <args>` with exit code and stderr msg.
func (r *fakeRepo) fail(dir string, code int, msg string, args ...string) {
	r.answer(dir, core.Result{Stderr: []byte(msg), Code: code}, args)
}

func (r *fakeRepo) answer(dir string, res core.Result, args []string) {
	r.seq(dir, args, res)
}

// seq answers successive `git -C <dir> <args>` calls with res in order,
// the last for every call after.
func (r *fakeRepo) seq(dir string, args []string, res ...core.Result) {
	_, wt, _ := fakeRepoAt(dir)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.answers[wt.dir+"\x00"+strings.Join(args, " ")] = res
}

// count is how many calls so far ran exactly args, in any worktree.
func (r *fakeRepo) count(args ...string) int {
	want := ": git " + strings.Join(args, " ")
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, c := range r.calls {
		if strings.HasSuffix(c, want) {
			n++
		}
	}
	return n
}
