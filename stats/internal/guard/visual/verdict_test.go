package visual

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tweety53/agents/stats/internal/guard/core"
	"github.com/tweety53/agents/stats/internal/guard/guardtest"
)

func TestVisualVerdictLifecycle(t *testing.T) {
	t.Parallel()
	repo := t.TempDir() + "/r"
	var g guardtest.FxGit
	g.CopyShape(repo, guardtest.RepoShape{Branch: "main", Commit: "base"})
	if g.Err != nil {
		t.Fatal(g.Err)
	}
	env := core.Env{Getenv: os.Getenv, Dir: repo}

	// Missing verdict fails check.
	if r := runGuard("visual-verdict", []string{repo, "check"}, env); r.Rc != 1 || !strings.Contains(r.Err, "MISSING") {
		t.Fatalf("missing verdict: rc=%d err=%q, want 1 and MISSING", r.Rc, r.Err)
	}

	// Recording fail exits 1 and check reports FAIL.
	if r := runGuard("visual-verdict", []string{repo, "fail", "home", "settings"}, env); r.Rc != 1 || !strings.Contains(r.Stdout, "VISUAL-VERDICT: FAIL") {
		t.Fatalf("record fail: rc=%d out=%q err=%q", r.Rc, r.Stdout, r.Err)
	}
	if r := runGuard("visual-verdict", []string{repo}, env); r.Rc != 1 || !strings.Contains(r.Err, "FAIL") || !strings.Contains(r.Err, "home") {
		t.Fatalf("check after fail: rc=%d err=%q, want 1 and FAIL home", r.Rc, r.Err)
	}

	// A later pass at the same HEAD replaces the FAIL: the fix may live in a sibling repo.
	if r := runGuard("visual-verdict", []string{repo, "pass"}, env); r.Rc != 0 || !strings.Contains(r.Stdout, "VISUAL-VERDICT: PASS") {
		t.Fatalf("record pass over FAIL: rc=%d out=%q err=%q", r.Rc, r.Stdout, r.Err)
	}
	if r := runGuard("visual-verdict", []string{repo, "check"}, env); r.Rc != 0 || !strings.Contains(r.Stdout, "VISUAL-VERDICT: PASS") {
		t.Fatalf("check after pass: rc=%d out=%q err=%q", r.Rc, r.Stdout, r.Err)
	}

	// Advancing HEAD makes the recorded PASS stale.
	g.Write(repo+"/new.txt", "hello")
	g.Git(repo, "add", "new.txt")
	g.Git(repo, "commit", "-q", "-m", "advance")
	if g.Err != nil {
		t.Fatal(g.Err)
	}
	if r := runGuard("visual-verdict", []string{repo, "check"}, env); r.Rc != 1 || !strings.Contains(r.Err, "STALE") {
		t.Fatalf("check after commit: rc=%d err=%q, want 1 and STALE", r.Rc, r.Err)
	}
}

func TestVisualVerdictErrorsAndNonGit(t *testing.T) {
	t.Parallel()
	// Non-git directory exits 2.
	nonGit := t.TempDir()
	env := core.Env{Getenv: os.Getenv, Dir: nonGit}
	if r := runGuard("visual-verdict", []string{nonGit, "check"}, env); r.Rc != 2 || !strings.Contains(r.Err, "HEAD") {
		t.Fatalf("non-git dir: rc=%d err=%q, want 2 naming HEAD", r.Rc, r.Err)
	}

	// Corrupt JSON in verdict stamp includes unmarshal error detail.
	repo := t.TempDir() + "/r"
	var g guardtest.FxGit
	g.CopyShape(repo, guardtest.RepoShape{Branch: "main", Commit: "base"})
	if g.Err != nil {
		t.Fatal(g.Err)
	}
	stamp := filepath.Join(repo, ".git", "flow-visual-verdict")
	guardtest.WriteFile(t, stamp, "{not-json")
	repoEnv := core.Env{Getenv: os.Getenv, Dir: repo}
	if r := runGuard("visual-verdict", []string{repo, "check"}, repoEnv); r.Rc != 1 || !strings.Contains(r.Err, "invalid character") {
		t.Fatalf("corrupt json: rc=%d err=%q, want 1 with json error", r.Rc, r.Err)
	}

	// Non-ENOENT read error (stamp path is a directory) reports read error detail.
	if err := os.Remove(stamp); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(stamp, 0o755); err != nil {
		t.Fatal(err)
	}
	if r := runGuard("visual-verdict", []string{repo, "check"}, repoEnv); r.Rc != 1 || !strings.Contains(r.Err, "directory") {
		t.Fatalf("dir at stamp path: rc=%d err=%q, want 1 naming directory error", r.Rc, r.Err)
	}
}

func TestVisualVerdictUsage(t *testing.T) {
	t.Parallel()
	env := core.Env{Getenv: os.Getenv, Dir: t.TempDir()}
	if r := runGuard("visual-verdict", nil, env); r.Rc != 2 || !strings.Contains(r.Err, "usage:") {
		t.Errorf("no args: rc=%d err=%q, want 2 and usage", r.Rc, r.Err)
	}
	// In a real repository, so the refusal is the usage check's and not git's.
	repo := t.TempDir() + "/r"
	var g guardtest.FxGit
	g.CopyShape(repo, guardtest.RepoShape{Branch: "main", Commit: "base"})
	if g.Err != nil {
		t.Fatal(g.Err)
	}
	if r := runGuard("visual-verdict", []string{repo, "fail"}, core.Env{Getenv: os.Getenv, Dir: repo}); r.Rc != 2 || !strings.Contains(r.Err, "<screen>") {
		t.Errorf("fail without screen: rc=%d err=%q, want 2 naming <screen>", r.Rc, r.Err)
	}
	if r := runGuard("visual-verdict", []string{t.TempDir(), "bogus"}, env); r.Rc != 2 {
		t.Errorf("unknown action: rc=%d, want 2", r.Rc)
	}
}

// vvRepos is a root holding main checkouts <root>/<name>, each cloned from
// a bare origin seeded with files, and their worktrees
// <root>/<name>-worktrees/req-r1.
type vvRepos struct {
	t    *testing.T
	root string
}

func newVVRepos(t *testing.T) vvRepos {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return vvRepos{t, root}
}

// vvProject is a canonical project whose `ui paths` name the web repo.
var vvProject = map[string]string{".flow/project.md": "## visual verification\n\n| Setting | Value |\n|---------|-------|\n| `ui paths` | `web/src/**` |\n"}

func (v vvRepos) repo(name string, files map[string]string) (wt string) {
	t := v.t
	seed := filepath.Join(v.root, name+"-seed")
	guardtest.WriteFile(t, filepath.Join(seed, "README"), "x\n")
	for f, body := range files {
		guardtest.WriteFile(t, filepath.Join(seed, f), body)
	}
	guardtest.FixtureRepo(t, seed, guardtest.RepoShape{Branch: "main"})
	rvlGit(t, seed, "add", "-A")
	rvlGit(t, seed, "commit", "-q", "-m", "base")
	rvlGit(t, v.root, "clone", "-q", "--bare", seed, filepath.Join(v.root, name+".git"))
	rvlGit(t, v.root, "clone", "-q", filepath.Join(v.root, name+".git"), filepath.Join(v.root, name))
	wt = filepath.Join(v.root, name+"-worktrees", "req-r1")
	rvlGit(t, filepath.Join(v.root, name), "worktree", "add", "-q", "-b", "req-r1", wt)
	return wt
}

func (v vvRepos) commit(wt, file string) {
	guardtest.WriteFile(v.t, filepath.Join(wt, file), "x\n")
	rvlGit(v.t, wt, "add", "-A")
	rvlGit(v.t, wt, "commit", "-q", "-m", "change")
}

// stamp writes verdict for wt's current HEAD, as a PASS recorded by hand in
// one repository only would.
func (v vvRepos) stamp(wt, verdict string) {
	head := rvlGit(v.t, wt, "rev-parse", "HEAD")
	guardtest.WriteFile(v.t, rvlGit(v.t, wt, "rev-parse", "--path-format=absolute", "--git-path", "flow-visual-verdict"), `{"head":"`+head+`","verdict":"`+verdict+`"}`)
}

// TestVisualVerdictCoversEverySiblingWithAUIDiff pins that a multi-repo
// change's visual verdict is stamped and checked in every change worktree
// whose own diff matches the canonical project's `ui paths`: a UI commit in a
// sibling with no PASS at its HEAD fails the check, and a worktree whose diff
// misses `ui paths` needs no stamp.
func TestVisualVerdictCoversEverySiblingWithAUIDiff(t *testing.T) {
	t.Parallel()
	v := newVVRepos(t)
	app := v.repo("app", vvProject)
	web := v.repo("web", nil)
	docs := v.repo("docs", nil)
	env := core.Env{Getenv: os.Getenv, Dir: app}

	// Nothing has a UI diff yet: check passes with no stamp anywhere.
	v.commit(docs, "guide.md")
	if r := runGuard("visual-verdict", []string{app, "check"}, env); r.Rc != 0 || !strings.Contains(r.Stdout, "no change worktree") {
		t.Fatalf("no UI diff: rc=%d out=%q err=%q, want 0", r.Rc, r.Stdout, r.Err)
	}

	// Only the canonical worktree stamped: the sibling UI commit is unchecked.
	v.commit(web, "src/a.tsx")
	v.stamp(app, "PASS")
	if r := runGuard("visual-verdict", []string{app, "check"}, env); r.Rc != 1 || !strings.Contains(r.Err, "MISSING") || !strings.Contains(r.Err, web) {
		t.Fatalf("sibling UI commit unstamped: rc=%d out=%q err=%q, want 1 and MISSING naming %s", r.Rc, r.Stdout, r.Err, web)
	}

	// pass stamps every worktree whose diff matches, so the check passes.
	if r := runGuard("visual-verdict", []string{app, "pass"}, env); r.Rc != 0 {
		t.Fatalf("pass: rc=%d out=%q err=%q", r.Rc, r.Stdout, r.Err)
	}
	if r := runGuard("visual-verdict", []string{app, "check"}, env); r.Rc != 0 || !strings.Contains(r.Stdout, web) || strings.Contains(r.Stdout, docs) || strings.Contains(r.Stdout, app+"\n") {
		t.Fatalf("check after pass: rc=%d out=%q err=%q, want 0 covering only %s", r.Rc, r.Stdout, r.Err, web)
	}

	// A later sibling UI commit makes its PASS stale.
	v.commit(web, "src/b.tsx")
	if r := runGuard("visual-verdict", []string{app, "check"}, env); r.Rc != 1 || !strings.Contains(r.Err, "STALE") {
		t.Fatalf("sibling advanced: rc=%d err=%q, want 1 and STALE", r.Rc, r.Err)
	}
}

// TestVisualVerdictCoversWhatItCannotAnswer pins fail-closed coverage: a
// sibling whose base does not resolve, or whose UI path git would quote, is
// covered, so its unstamped UI commit fails the check.
func TestVisualVerdictCoversWhatItCannotAnswer(t *testing.T) {
	t.Parallel()
	for name, prep := range map[string]func(v vvRepos, web string){
		"no origin": func(v vvRepos, web string) {
			v.commit(web, "src/a.tsx")
			rvlGit(t, web, "remote", "remove", "origin")
		},
		"detached HEAD with no base": func(v vvRepos, web string) {
			v.commit(web, "src/a.tsx")
			rvlGit(t, web, "remote", "remove", "origin")
			rvlGit(t, web, "checkout", "-q", "--detach")
		},
		"non-ASCII path": func(v vvRepos, web string) {
			v.commit(web, "src/é.tsx")
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			v := newVVRepos(t)
			app := v.repo("app", vvProject)
			web := v.repo("web", nil)
			prep(v, web)
			if r := runGuard("visual-verdict", []string{app, "check"}, core.Env{Getenv: os.Getenv, Dir: app}); r.Rc != 1 || !strings.Contains(r.Err, web) {
				t.Fatalf("rc=%d out=%q err=%q, want 1 naming %s", r.Rc, r.Stdout, r.Err, web)
			}
		})
	}
}

// TestVisualVerdictReadsTheChangeRecord pins -change: the worktrees and
// bases come from `flow state get -C <worktree> <change>`, a worktree
// recorded with no base is covered, and a recorded worktree that is gone
// names the way out.
func TestVisualVerdictReadsTheChangeRecord(t *testing.T) {
	t.Parallel()
	v := newVVRepos(t)
	app := v.repo("app", vvProject)
	web := v.repo("web", nil)
	v.commit(web, "src/a.tsx")
	gone := filepath.Join(v.root, "gone")
	run := func(state map[string]string) guardtest.GuardResult {
		stub, log := rvlFlowStub(t, rvlStateJSON(t, state), 0)
		env := core.Env{Dir: app, Getenv: func(k string) string {
			if k == "PATH" {
				return stub + ":" + os.Getenv("PATH")
			}
			return os.Getenv(k)
		}}
		r := runGuard("visual-verdict", []string{"-change", "kan-9", app, "check"}, env)
		if calls, _ := os.ReadFile(log); !strings.Contains(string(calls), "state get -C "+app+" kan-9") {
			t.Fatalf("flow calls %q, want state get for kan-9", calls)
		}
		return r
	}
	appBase := rvlGit(t, app, "rev-parse", "HEAD")
	if r := run(map[string]string{app: appBase, web: ""}); r.Rc != 1 || !strings.Contains(r.Err, "MISSING") || !strings.Contains(r.Err, web) {
		t.Fatalf("recorded sibling without base: rc=%d out=%q err=%q, want 1 naming %s", r.Rc, r.Stdout, r.Err, web)
	}
	if r := run(map[string]string{app: appBase, gone: appBase}); r.Rc != 2 || !strings.Contains(r.Err, "flow state") {
		t.Fatalf("gone worktree: rc=%d err=%q, want 2 naming the record", r.Rc, r.Err)
	}
}

func TestVisualVerdictUsageErrors(t *testing.T) {
	t.Parallel()
	env := core.Env{Getenv: os.Getenv, Dir: t.TempDir()}
	for _, args := range [][]string{
		{"-change"},
		{"-change", "", "/x"},
		{"/x", "-change", "kan-9"},
		{"/x", "check", "extra"},
		{"/x", "pass", "extra"},
		{"-change", "kan-9", "-change", "kan-9", "/x"},
	} {
		if r := runGuard("visual-verdict", args, env); r.Rc != 2 || !strings.Contains(r.Err, "usage") {
			t.Errorf("%q: rc=%d err=%q, want 2 usage", args, r.Rc, r.Err)
		}
	}
}
