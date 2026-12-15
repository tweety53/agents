package gitops

import (
	"os"
	"strings"
	"testing"

	"github.com/tweety53/agents/stats/internal/guard/core"
	"github.com/tweety53/agents/stats/internal/guard/guardtest"
)

// rcwFx is a main checkout whose change branch flow/demo is merged into
// origin/main, with the change's apply worktree checked out beside it -- the
// state run 2 reaches its cleanup step in. Every git call is answered by
// FakeExec; the worktree directories are real, since the guard stats them.
type rcwFx struct {
	dir, repo, wt string
	answers       map[string]core.Result
	vars          map[string]string
	f             *fx
}

// g is the FakeExec key of `git -C <dir> <args>`.
func g(dir string, args ...string) string {
	return strings.Join(append([]string{"git", "-C", dir}, args...), " ")
}

func rcwNewFx(t *testing.T) *rcwFx {
	t.Helper()
	dir := t.TempDir()
	fx := &rcwFx{dir: dir, repo: dir + "/repo", wt: dir + "/wt/demo"}
	guardtest.Mkdir(t, fx.repo)
	guardtest.Mkdir(t, fx.wt)
	fx.answers = map[string]core.Result{
		g(fx.repo, "rev-parse", "--git-dir"):                                     ok(".git\n"),
		g(fx.repo, "worktree", "list", "--porcelain"):                            ok(rcwPorcelain(fx.repo, "main", fx.wt, "flow/demo")),
		g(fx.repo, "for-each-ref", "--format=%(refname:short)", "refs/heads/"):   ok("main\nflow/demo\n"),
		g(fx.repo, "show-ref", "--verify", "--quiet", "refs/heads/flow/demo"):    ok(""),
		g(fx.repo, "worktree", "remove", "--force", fx.wt):                       ok(""),
		g(fx.repo, "branch", "-q", "--set-upstream-to=origin/main", "flow/demo"): ok(""),
		g(fx.repo, "branch", "-d", "flow/demo"):                                  ok("Deleted branch flow/demo\n"),
		g(fx.repo, "push", "origin", "--delete", "flow/demo"):                    ok(""),
	}
	for k, v := range rcwCleanWorktree(fx.wt) {
		fx.answers[k] = v
	}
	return fx
}

// rcwCleanWorktree answers checks 1-3 for a clean worktree on flow/demo
// whose HEAD is merged into origin/main.
func rcwCleanWorktree(wt string) map[string]core.Result {
	return map[string]core.Result{
		g(wt, "status", "--porcelain", "--untracked-files=no"):                  ok(""),
		g(wt, "ls-files", "--others", "--exclude-standard"):                     ok(""),
		g(wt, "rev-parse", "--git-dir"):                                         ok(".git\n"),
		g(wt, "remote", "get-url", "origin"):                                    ok("git@example.com:x.git\n"),
		g(wt, "-c", "core.askpass=true", "fetch", "--quiet", "origin"):          ok(""),
		g(wt, "symbolic-ref", "--quiet", "--short", "refs/remotes/origin/HEAD"): ok("origin/main\n"),
		g(wt, "branch", "--show-current"):                                       ok("flow/demo\n"),
		g(wt, "merge-base", "--is-ancestor", "HEAD", "origin/main"):             ok(""),
	}
}

// rcwPorcelain is `git worktree list --porcelain` for path/branch pairs; a
// branch of "" is a detached worktree.
func rcwPorcelain(pairs ...string) string {
	var b strings.Builder
	for i := 0; i < len(pairs); i += 2 {
		b.WriteString("worktree " + pairs[i] + "\nHEAD 0123\n")
		if pairs[i+1] == "" {
			b.WriteString("detached\n\n")
		} else {
			b.WriteString("branch refs/heads/" + pairs[i+1] + "\n\n")
		}
	}
	return b.String()
}

// set lays over onto the fixture's answers.
func (fx *rcwFx) set(over map[string]core.Result) {
	for k, v := range over {
		fx.answers[k] = v
	}
}

// run runs remove-change-worktrees in-process.
func (fx *rcwFx) run(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	fx.f = newFx(fx.dir, fx.answers, fx.vars)
	return fx.f.run(RemoveChangeWorktrees, append([]string{fx.repo, "demo"}, args...)...)
}

// assertUntouched is "any failed check leaves every worktree alone".
func (fx *rcwFx) assertUntouched(t *testing.T) {
	t.Helper()
	for _, prefix := range []string{
		"git -C " + fx.repo + " worktree remove",
		"git -C " + fx.repo + " branch -",
		"git -C " + fx.repo + " push",
	} {
		if fx.f.calledPrefix(prefix) {
			t.Errorf("%q ran", prefix)
		}
	}
}

func rcwLines(out, prefix string) []string {
	var got []string
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(l, prefix) {
			got = append(got, l)
		}
	}
	return got
}

// TestRemoveChangeWorktreesCleanRemoval: the worktree, then the branch, then
// the remote branch; -d judges the branch against origin/<base>, its
// upstream pointed there first, so a forge merge the main checkout has not
// pulled still counts.
func TestRemoveChangeWorktreesCleanRemoval(t *testing.T) {
	t.Parallel()
	fx := rcwNewFx(t)
	rc, out, errb := fx.run(t)
	if rc != 0 {
		t.Fatalf("exit %d\nstdout:\n%s\nstderr:\n%s", rc, out, errb)
	}
	if out != "REMOVED: "+fx.wt+"\nREMOVED: flow/demo\nREMOTE-DELETED: origin/flow/demo\n" {
		t.Errorf("stdout %q", out)
	}
	if !fx.f.called(g(fx.repo, "branch", "-q", "--set-upstream-to=origin/main", "flow/demo")) {
		t.Error("the branch's upstream was not pointed at origin/main before -d")
	}
	if !fx.f.called(g(fx.repo, "worktree", "prune")) {
		t.Error("the worktree registrations were not pruned")
	}
}

// TestRemoveChangeWorktreesRemoteGone: a remote branch the forge already
// deleted is REMOTE-GONE and its stale tracking ref is pruned; a failing
// prune is said on stderr and does not fail the run.
func TestRemoveChangeWorktreesRemoteGone(t *testing.T) {
	t.Parallel()
	for _, prune := range []core.Result{ok(""), code(1)} {
		fx := rcwNewFx(t)
		fx.set(map[string]core.Result{
			g(fx.repo, "push", "origin", "--delete", "flow/demo"): failMsg(1, "error: unable to delete 'flow/demo': remote ref does not exist\n"),
			g(fx.repo, "fetch", "--prune", "--quiet", "origin"):   prune,
		})
		rc, out, errb := fx.run(t)
		if rc != 0 || len(rcwLines(out, "REMOTE-GONE: origin/flow/demo")) != 1 {
			t.Fatalf("exit %d\nstdout:\n%s\nstderr:\n%s", rc, out, errb)
		}
		if failed := strings.Contains(errb, "fetch --prune failed"); failed != (prune.Code != 0) {
			t.Errorf("prune exit %d: stderr %q", prune.Code, errb)
		}
	}
}

// TestRemoveChangeWorktreesRemoteRefused: any other push failure is
// REMOTE-REFUSED, its message flattened; it is reported, never a failure.
func TestRemoveChangeWorktreesRemoteRefused(t *testing.T) {
	t.Parallel()
	fx := rcwNewFx(t)
	fx.set(map[string]core.Result{g(fx.repo, "push", "origin", "--delete", "flow/demo"): failMsg(1, "fatal: denied\nby hook\n")})
	rc, out, _ := fx.run(t)
	if rc != 0 || len(rcwLines(out, "REMOTE-REFUSED: origin/flow/demo — fatal: denied; by hook")) != 1 {
		t.Fatalf("exit %d, stdout %q", rc, out)
	}
	fx.f.wantReason(t, "")
}

// TestRemoveChangeWorktreesRefusedDelete: -d refusing a branch origin/<base>
// does not carry leaves it with the upstream it had, or none, never
// origin/<base>.
func TestRemoveChangeWorktreesRefusedDelete(t *testing.T) {
	t.Parallel()
	refused := failMsg(1, "error: the branch 'flow/demo' is not fully merged\n")

	t.Run("restores the branch's upstream", func(t *testing.T) {
		t.Parallel()
		fx := rcwNewFx(t)
		fx.set(map[string]core.Result{
			g(fx.repo, "branch", "-d", "flow/demo"):                  refused,
			g(fx.repo, "config", "--get", "branch.flow/demo.remote"): ok("origin\n"),
			g(fx.repo, "config", "--get", "branch.flow/demo.merge"):  ok("refs/heads/flow/demo\n"),
		})
		rc, out, _ := fx.run(t)
		if rc != 1 || len(rcwLines(out, "REFUSED: flow/demo — git branch -d: error: the branch")) != 1 {
			t.Fatalf("exit %d, stdout %q", rc, out)
		}
		for _, k := range []string{
			g(fx.repo, "config", "branch.flow/demo.remote", "origin"),
			g(fx.repo, "config", "branch.flow/demo.merge", "refs/heads/flow/demo"),
		} {
			if !fx.f.called(k) {
				t.Errorf("%q did not run", k)
			}
		}
	})

	// Check 3 refuses an unmerged worktree with no upstream: only a re-run
	// whose worktree is already gone reaches -d this way, its base read
	// from origin/HEAD.
	t.Run("unsets an upstream the branch never had", func(t *testing.T) {
		t.Parallel()
		fx := rcwNewFx(t)
		if err := os.RemoveAll(fx.wt); err != nil {
			t.Fatal(err)
		}
		fx.set(map[string]core.Result{
			g(fx.repo, "branch", "-d", "flow/demo"):                                      refused,
			g(fx.repo, "symbolic-ref", "--quiet", "--short", "refs/remotes/origin/HEAD"): ok("origin/main\n"),
		})
		rc, out, _ := fx.run(t)
		if rc != 1 || len(rcwLines(out, "REFUSED: flow/demo — git branch -d")) != 1 {
			t.Fatalf("exit %d, stdout %q", rc, out)
		}
		if !fx.f.called(g(fx.repo, "branch", "-q", "--set-upstream-to=origin/main", "flow/demo")) ||
			!fx.f.called(g(fx.repo, "branch", "-q", "--unset-upstream", "flow/demo")) {
			t.Error("the upstream was not pointed at origin/main, then unset")
		}
	})
}

// TestRemoveChangeWorktreesRecordedBase: with every worktree gone, the base
// recorded on the branch outranks origin/HEAD's.
func TestRemoveChangeWorktreesRecordedBase(t *testing.T) {
	t.Parallel()
	fx := rcwNewFx(t)
	if err := os.RemoveAll(fx.wt); err != nil {
		t.Fatal(err)
	}
	fx.set(map[string]core.Result{
		g(fx.repo, "symbolic-ref", "--quiet", "--short", "refs/remotes/origin/HEAD"): ok("origin/main\n"),
		g(fx.repo, "config", "--get", "branch.flow/demo.flowBase"):                   ok("release\n"),
	})
	fx.run(t)
	if !fx.f.called(g(fx.repo, "branch", "-q", "--set-upstream-to=origin/release", "flow/demo")) {
		t.Error("the branch's upstream was not pointed at origin/release")
	}
}

// TestRemoveChangeWorktreesLegacyBranch: a change still on spectre/<name> has
// that branch deleted.
func TestRemoveChangeWorktreesLegacyBranch(t *testing.T) {
	t.Parallel()
	fx := rcwNewFx(t)
	fx.set(map[string]core.Result{
		g(fx.repo, "worktree", "list", "--porcelain"):                               ok(rcwPorcelain(fx.repo, "main", fx.wt, "spectre/demo")),
		g(fx.repo, "show-ref", "--verify", "--quiet", "refs/heads/flow/demo"):       code(1),
		g(fx.repo, "show-ref", "--verify", "--quiet", "refs/heads/spectre/demo"):    ok(""),
		g(fx.repo, "branch", "-q", "--set-upstream-to=origin/main", "spectre/demo"): ok(""),
		g(fx.repo, "branch", "-d", "spectre/demo"):                                  ok(""),
		g(fx.repo, "push", "origin", "--delete", "spectre/demo"):                    ok(""),
	})
	rc, out, errb := fx.run(t)
	if rc != 0 || out != "REMOVED: "+fx.wt+"\nREMOVED: spectre/demo\nREMOTE-DELETED: origin/spectre/demo\n" {
		t.Fatalf("exit %d\nstdout:\n%s\nstderr:\n%s", rc, out, errb)
	}
}

// TestRemoveChangeWorktreesGates: a failed check removes nothing, and says
// which check failed.
func TestRemoveChangeWorktreesGates(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		over func(wt string) map[string]core.Result
		want string
	}{
		{"check 1 — uncommitted tracked changes", func(wt string) map[string]core.Result {
			return map[string]core.Result{g(wt, "status", "--porcelain", "--untracked-files=no"): ok(" M work.txt\n")}
		}, "check 1: uncommitted tracked changes:  M work.txt"},
		{"check 1 — git status failed", func(wt string) map[string]core.Result {
			return map[string]core.Result{g(wt, "status", "--porcelain", "--untracked-files=no"): code(128)}
		}, "check 1: git status failed"},
		{"check 2 — untracked files", func(wt string) map[string]core.Result {
			return map[string]core.Result{g(wt, "ls-files", "--others", "--exclude-standard"): ok("new.txt\n")}
		}, "check 2: untracked files: new.txt"},
		{"check 2 — git ls-files failed", func(wt string) map[string]core.Result {
			return map[string]core.Result{g(wt, "ls-files", "--others", "--exclude-standard"): code(128)}
		}, "check 2: git ls-files failed"},
		{"check 3 — a commit its upstream lacks", func(wt string) map[string]core.Result {
			return map[string]core.Result{
				g(wt, "merge-base", "--is-ancestor", "HEAD", "origin/main"):               code(1),
				g(wt, "rev-parse", "--abbrev-ref", "--symbolic-full-name", "@{upstream}"): ok("origin/flow/demo\n"),
				g(wt, "log", "--oneline", "origin/flow/demo..HEAD"):                       ok("abc1234 unpushed\n"),
			}
		}, "check 3: commits not on origin/flow/demo: abc1234 unpushed"},
		{"check 3 — unmerged with no upstream", func(wt string) map[string]core.Result {
			return map[string]core.Result{
				g(wt, "merge-base", "--is-ancestor", "HEAD", "origin/main"):               code(1),
				g(wt, "rev-parse", "--abbrev-ref", "--symbolic-full-name", "@{upstream}"): code(128),
			}
		}, "check 3: not merged, and no upstream — cannot prove these commits exist anywhere else"},
		{"check 3 — an unreadable log", func(wt string) map[string]core.Result {
			return map[string]core.Result{
				g(wt, "merge-base", "--is-ancestor", "HEAD", "origin/main"):               code(1),
				g(wt, "rev-parse", "--abbrev-ref", "--symbolic-full-name", "@{upstream}"): ok("origin/flow/demo\n"),
				g(wt, "log", "--oneline", "origin/flow/demo..HEAD"):                       code(128),
			}
		}, "check 3: cannot read origin/flow/demo..HEAD"},
		{"check 3 — an unresolvable base", func(wt string) map[string]core.Result {
			return map[string]core.Result{g(wt, "branch", "--show-current"): ok("")}
		}, "check 3: cannot resolve the base branch (resolve-base-branch exit 1) — stop and ask"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fx := rcwNewFx(t)
			fx.set(tc.over(fx.wt))
			rc, out, _ := fx.run(t)
			if rc != 1 || out != "REFUSED: "+fx.wt+" — "+tc.want+"\n" {
				t.Fatalf("exit %d, stdout %q; want 1 and %q", rc, out, tc.want)
			}
			fx.assertUntouched(t)
			if ids := fx.f.reasons.IDs(); ids[len(ids)-1] != "removal-failed" {
				t.Errorf("reasons %v, want removal-failed last", ids)
			}
		})
	}
}

// TestRemoveChangeWorktreesAlreadyGone: a worktree already removed is
// success, its registration pruned.
func TestRemoveChangeWorktreesAlreadyGone(t *testing.T) {
	t.Parallel()
	fx := rcwNewFx(t)
	if err := os.RemoveAll(fx.wt); err != nil {
		t.Fatal(err)
	}
	fx.set(map[string]core.Result{g(fx.repo, "symbolic-ref", "--quiet", "--short", "refs/remotes/origin/HEAD"): ok("origin/main\n")})
	rc, out, errb := fx.run(t)
	if rc != 0 || out != "REMOVED: "+fx.wt+" — already gone\nREMOVED: flow/demo\nREMOTE-DELETED: origin/flow/demo\n" {
		t.Fatalf("exit %d\nstdout:\n%s\nstderr:\n%s", rc, out, errb)
	}
	if fx.f.calledPrefix(g(fx.repo, "worktree", "remove")) {
		t.Error("a gone worktree was removed")
	}
}

// TestRemoveChangeWorktreesRemoveFails: a refused `git worktree remove` is
// reported, and the run goes on to the branch.
func TestRemoveChangeWorktreesRemoveFails(t *testing.T) {
	t.Parallel()
	fx := rcwNewFx(t)
	fx.set(map[string]core.Result{g(fx.repo, "worktree", "remove", "--force", fx.wt): failMsg(128, "fatal: locked\n")})
	rc, out, _ := fx.run(t)
	if rc != 1 || len(rcwLines(out, "REFUSED: "+fx.wt+" — git worktree remove: fatal: locked")) != 1 {
		t.Fatalf("exit %d, stdout %q", rc, out)
	}
}

// TestRemoveChangeWorktreesCannotAnswer: exit 2 with nothing on stdout.
func TestRemoveChangeWorktreesCannotAnswer(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		args func(fx *rcwFx) []string
		over func(fx *rcwFx) map[string]core.Result
		why  string
	}{
		{"one argument", func(fx *rcwFx) []string { return []string{fx.repo} }, nil, "usage"},
		{"three arguments", func(fx *rcwFx) []string { return []string{fx.repo, "demo", "--force"} }, nil, "usage"},
		{"not a plain change name", func(fx *rcwFx) []string { return []string{fx.repo, "../demo"} }, nil, "bad-change-name"},
		{"not a directory", func(fx *rcwFx) []string { return []string{fx.dir + "/absent", "demo"} }, nil, "not-a-git-repository"},
		{"not a git repository", nil, func(fx *rcwFx) map[string]core.Result {
			return map[string]core.Result{g(fx.repo, "rev-parse", "--git-dir"): code(128)}
		}, "not-a-git-repository"},
		{"an unreadable worktree list", nil, func(fx *rcwFx) map[string]core.Result {
			return map[string]core.Result{g(fx.repo, "worktree", "list", "--porcelain"): code(128)}
		}, "cannot-list-the-worktrees"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fx := rcwNewFx(t)
			if tc.over != nil {
				fx.set(tc.over(fx))
			}
			fx.f = newFx(fx.dir, fx.answers, nil)
			args := []string{fx.repo, "demo"}
			if tc.args != nil {
				args = tc.args(fx)
			}
			rc, out, _ := fx.f.run(RemoveChangeWorktrees, args...)
			if rc != 2 || out != "" {
				t.Fatalf("exit %d, stdout %q; want 2 and nothing on stdout", rc, out)
			}
			fx.f.wantReason(t, tc.why)
			fx.assertUntouched(t)
		})
	}
}

// TestRemoveChangeWorktreesDeletesACopyBranch pins that a copy made by
// `git worktree add -b flow-copy/...`, on its own flow-copy branch, is
// removed before the worktree it was copied from and its branch deleted.
func TestRemoveChangeWorktreesDeletesACopyBranch(t *testing.T) {
	t.Parallel()
	fx := rcwNewFx(t)
	c := fx.wt + "-mutation-2"
	guardtest.Mkdir(t, c)
	fx.set(map[string]core.Result{
		g(fx.repo, "worktree", "list", "--porcelain"):                                     ok(rcwPorcelain(fx.repo, "main", fx.wt, "flow/demo", c, "flow-copy/demo-mutation-2")),
		g(fx.repo, "worktree", "remove", "--force", c):                                    ok(""),
		g(fx.repo, "rev-parse", "--verify", "-q", "refs/heads/flow-copy/demo-mutation-2"): ok("0123\n"),
		g(fx.repo, "branch", "-D", "flow-copy/demo-mutation-2"):                           ok(""),
	})
	rc, out, errb := fx.run(t)
	if rc != 0 || len(rcwLines(out, "REMOVED: ")) != 3 || rcwLines(out, "REMOVED: ")[0] != "REMOVED: "+c {
		t.Fatalf("exit %d\nstdout:\n%s\nstderr:\n%s", rc, out, errb)
	}
	if !fx.f.called(g(fx.repo, "branch", "-D", "flow-copy/demo-mutation-2")) {
		t.Error("the copy's flow-copy branch was not deleted")
	}
}

// TestRemoveChangeWorktreesRemovesACopyUnasked pins that a detached mutation
// copy is removed without its checks, before the worktree it was copied from.
func TestRemoveChangeWorktreesRemovesACopyUnasked(t *testing.T) {
	t.Parallel()
	fx := rcwNewFx(t)
	c := fx.wt + "-mutation-2"
	guardtest.Mkdir(t, c)
	fx.set(map[string]core.Result{
		g(fx.repo, "worktree", "list", "--porcelain"):  ok(rcwPorcelain(fx.repo, "main", fx.wt, "flow/demo", c, "")),
		g(fx.repo, "worktree", "remove", "--force", c): ok(""),
	})
	rc, out, errb := fx.run(t)
	if rc != 0 || out != "REMOVED: "+c+"\nREMOVED: "+fx.wt+"\nREMOVED: flow/demo\nREMOTE-DELETED: origin/flow/demo\n" {
		t.Fatalf("exit %d\nstdout:\n%s\nstderr:\n%s", rc, out, errb)
	}
	if fx.f.calledPrefix(g(c, "status")) {
		t.Error("the copy was checked")
	}
}

// TestRemoveChangeWorktreesRemovesTaskWorktrees pins that a leftover task worktree
// `<wt>-t<id>` on branch `<name>-t<id>` is removed with its branch, and that a task
// branch left without a worktree is deleted too; another change's `-t` branch stays.
func TestRemoveChangeWorktreesRemovesTaskWorktrees(t *testing.T) {
	t.Parallel()
	fx := rcwNewFx(t)
	task := fx.wt + "-t3"
	guardtest.Mkdir(t, task)
	fx.set(map[string]core.Result{
		g(fx.repo, "worktree", "list", "--porcelain"):                          ok(rcwPorcelain(fx.repo, "main", fx.wt, "flow/demo", task, "demo-t3")),
		g(fx.repo, "worktree", "remove", "--force", task):                      ok(""),
		g(fx.repo, "for-each-ref", "--format=%(refname:short)", "refs/heads/"): ok("main\nflow/demo\ndemo-t3\ndemo-t4\ndemox-t5\n"),
		g(fx.repo, "branch", "-D", "demo-t3"):                                  ok(""),
		g(fx.repo, "branch", "-D", "demo-t4"):                                  ok(""),
	})
	rc, out, errb := fx.run(t)
	if rc != 0 || len(rcwLines(out, "REMOVED: demo-t")) != 2 {
		t.Fatalf("exit %d\nstdout:\n%s\nstderr:\n%s", rc, out, errb)
	}
	if fx.f.called(g(fx.repo, "branch", "-D", "demox-t5")) {
		t.Error("another change's task branch was deleted")
	}
	if fx.f.calledPrefix(g(task, "status")) {
		t.Error("the task worktree was checked")
	}
}

// TestTaskBranches: only `<name>-t<digits>` branches are the change's task branches.
func TestTaskBranches(t *testing.T) {
	t.Parallel()
	got := TaskBranches("demo-t3\ndemo-t\ndemo-tx\ndemox-t5\ndemo-t12\n", "demo")
	if strings.Join(got, ",") != "demo-t3,demo-t12" {
		t.Errorf("TaskBranches = %q", got)
	}
}
