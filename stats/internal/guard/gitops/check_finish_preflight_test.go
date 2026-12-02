package gitops

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/tweety53/agents/stats/internal/guard/core"
	"github.com/tweety53/agents/stats/internal/guard/guardtest"
	"github.com/tweety53/agents/stats/internal/smoke"
)

// Every case of scripts/test-check-finish-preflight.sh at d71a2327, one
// subtest per ok: label, over the same main-checkout-plus-linked-worktree
// repositories, built fresh per case: a linked worktree records absolute
// paths, so it cannot be copied from a template. The guard runs in-process.

// fpFx is one case's sandbox: main is new_repo's MAIN_REPO, repo its linked
// worktree REPO on demo/branch.
type fpFx struct {
	bmFx
	main string
}

// newRepo is new_repo: MAIN_REPO on main with file.txt in one commit, and
// REPO a linked worktree of it under MAIN_REPO-worktrees/ on demo/branch at
// that commit.
func (fx *fpFx) newRepo(cloneOf string) {
	fx.main = fx.dir + "/main"
	if cloneOf == "" {
		fx.g.CopyShape(fx.main, guardtest.RepoShape{Branch: "main"})
	} else {
		fx.g.Git("", "clone", "-q", cloneOf, fx.main)
	}
	fx.g.Write(fx.main+"/file.txt", "base")
	fx.g.Git(fx.main, "add", "file.txt")
	fx.g.Git(fx.main, "commit", "-qm", "base")
	if cloneOf != "" {
		fx.g.Git(fx.main, "push", "-q", "origin", "main")
	}
	fx.recorded = fx.g.Git(fx.main, "rev-parse", "HEAD")
	fx.repo = fx.main + "-worktrees/demo"
	fx.g.Git(fx.main, "worktree", "add", "-q", "-b", "demo/branch", fx.repo, "main")
}

// withOrigin is new_repo_with_origin: newRepo over a clone of a bare origin.
func (fx *fpFx) withOrigin() {
	origin := fx.dir + "/origin"
	fx.g.CopyShape(origin, guardtest.RepoShape{Branch: "main", Bare: true})
	fx.newRepo(origin)
}

// work commits new.txt on demo/branch.
func (fx *fpFx) work() {
	fx.g.Write(fx.repo+"/new.txt", "work")
	fx.g.Git(fx.repo, "add", "new.txt")
	fx.g.Git(fx.repo, "commit", "-qm", "work")
}

// merge is merge_demo_into_main, run from MAIN_REPO, the one worktree
// allowed to hold main.
func (fx *fpFx) merge() { fx.g.Git(fx.main, "merge", "-q", "--no-ff", "-m", "merge", "demo/branch") }

// mergeOrigin is merge_demo_into_origin_main: demo/branch lands on
// origin/main while local main stays at the recorded merge base.
func (fx *fpFx) mergeOrigin() {
	fx.g.Git(fx.repo, "branch", "-q", "tmp-merge", "main")
	fx.g.Git(fx.repo, "checkout", "-q", "tmp-merge")
	fx.g.Git(fx.repo, "merge", "-q", "--no-ff", "-m", "merge", "demo/branch")
	fx.g.Git(fx.repo, "push", "-q", "origin", "tmp-merge:main")
	fx.g.Git(fx.repo, "checkout", "-q", "demo/branch")
	fx.g.Git(fx.repo, "branch", "-q", "-D", "tmp-merge")
	fx.g.Git(fx.repo, "fetch", "-q", "origin")
}

// fpEnv is the process's environment with PATH led by stub when there is
// one.
func fpEnv(dir, stub string) core.Env {
	lookup := func(k string) (string, bool) {
		switch {
		case k == "PATH" && stub != "":
			return stub + ":" + os.Getenv("PATH"), true
		}
		return os.LookupEnv(k)
	}
	return core.Env{Dir: dir, LookupEnv: lookup, Getenv: func(k string) string { v, _ := lookup(k); return v }}
}

func TestCheckFinishPreflight(t *testing.T) {
	smoke.Heavy(t)
	t.Parallel()
	notVerdict := []string{"RUN1", "RUN2", "REFUSE"}
	merged := func(fx *fpFx) { fx.newRepo(""); fx.work(); fx.merge() }

	type fpCase struct {
		setup  func(fx *fpFx)                                // nil: nothing
		prep   func(t *testing.T, fx *fpFx)                  // runs in the parent, before any subtest
		stub   string                                        // StubGit condition; "" runs with no shim
		msg    string                                        // the stub's fatal message
		args   func(fx *fpFx) []string                       // nil: {repo, main, recorded}
		run    func(fx *fpFx) (guardtest.GuardResult, error) // replaces the guard run entirely
		checks []bmCheck
	}
	cases := []fpCase{
		// 1: HEAD is still the merge base, so the ancestor test alone says "merged".
		{setup: func(fx *fpFx) {
			fx.newRepo("")
			fx.g.Write(fx.repo+"/new.txt", "staged")
			fx.g.Git(fx.repo, "add", "new.txt")
		}, checks: []bmCheck{
			bmPrefix("zero-commit branch with staged work -> RUN1", "RUN1"),
			bmRC("zero-commit branch: exit 0", 0)}},
		// 1b: signal (b) needs only HEAD and the recorded merge base.
		{setup: func(fx *fpFx) {
			fx.newRepo("")
			fx.g.Write(fx.repo+"/new.txt", "staged")
			fx.g.Git(fx.repo, "add", "new.txt")
		}, args: func(fx *fpFx) []string { return []string{fx.repo, "no-such-base", fx.recorded} }, checks: []bmCheck{
			bmPrefix("zero-commit branch, unresolvable base ref -> RUN1", "RUN1")}},
		// 1c: every other signal points the wrong way; (b) alone stands
		// between this worktree and run 2.
		{setup: func(fx *fpFx) { fx.newRepo("") }, checks: []bmCheck{
			bmPrefix("zero-commit branch with a clean tree -> RUN1", "RUN1"),
			bmRC("zero-commit clean branch: exit 0", 0)}},
		{setup: merged, checks: []bmCheck{
			bmPrefix("merged with clean tree -> RUN2", "RUN2"),
			bmRC("merged clean: exit 0", 0)}},
		{setup: func(fx *fpFx) { merged(fx); fx.g.Write(fx.repo+"/file.txt", "dirty") }, checks: []bmCheck{
			bmPrefix("merged but dirty -> REFUSE", "REFUSE"),
			bmRC("merged dirty: exit 0 — the verdict carries the answer", 0)}},
		{setup: func(fx *fpFx) { fx.newRepo(""); fx.work(); fx.g.Write(fx.repo+"/file.txt", "dirty") }, checks: []bmCheck{
			bmPrefix("unmerged and dirty -> RUN1", "RUN1")}},
		// 5: the reason, not just the prefix — `-^{commit}` would REFUSE too.
		{setup: merged, args: func(fx *fpFx) []string { return []string{fx.repo, "main", "-"} }, checks: []bmCheck{
			bmPrefix("absent merge base -> REFUSE", "REFUSE"),
			bmHas("absent merge base: the refusal says the record is absent", "no merge base recorded"),
			bmLacks("absent merge base: not reported as a ref-resolution failure", "does not resolve")}},
		{setup: merged, args: func(fx *fpFx) []string {
			return []string{fx.repo, "main", fx.g.Git(fx.repo, "rev-parse", "--short", fx.recorded)}
		}, checks: []bmCheck{bmPrefix("abbreviated merge base -> RUN2", "RUN2")}},
		{setup: func(fx *fpFx) { fx.newRepo(""); fx.work() },
			args: func(fx *fpFx) []string { return []string{fx.repo, "main", strings.Repeat("0", 40)} }, checks: []bmCheck{
				bmPrefix("unresolvable merge base -> REFUSE", "REFUSE"),
				bmRC("unresolvable merge base: exit 0", 0)}},
		{setup: func(fx *fpFx) { fx.newRepo(""); fx.work() },
			args: func(fx *fpFx) []string { return []string{fx.repo, "no-such-base", fx.recorded} }, checks: []bmCheck{
				bmPrefix("unresolvable base ref -> REFUSE", "REFUSE")}},
		{args: func(fx *fpFx) []string { return []string{fx.dir, "main", "deadbeef"} }, checks: []bmCheck{
			bmRC("non-repository -> exit 2", 2),
			noVerdict("non-repository: emits no verdict line", notVerdict...)}},
		// 8b: signal (d) is the last thing between a merged branch and run 2.
		{setup: merged, stub: `has status "$@"`, msg: "simulated index.lock contention", checks: []bmCheck{
			bmRC("unreadable worktree status -> exit 2", 2),
			noVerdict("unreadable status: emits no verdict line", notVerdict...),
			bmHas("unreadable status: names the failure", "check-finish-preflight:"),
			shimFired("unreadable status")}},
		// 8c: only exit 1 from the ancestor test means "not an ancestor".
		{setup: func(fx *fpFx) { fx.newRepo(""); fx.work() },
			stub: `has merge-base "$@"`, msg: "simulated repository corruption", checks: []bmCheck{
				bmRC("merge-base failing (not 'not an ancestor') -> exit 2", 2),
				noVerdict("merge-base failure: emits no verdict line", notVerdict...),
				bmHas("merge-base failure: names the failure", "check-finish-preflight:"),
				shimFired("merge-base failure")}},
		// 8d: HEAD_SHA's own capture guard.
		{setup: func(fx *fpFx) { fx.newRepo("") },
			stub: `has 'HEAD^{commit}' "$@"`, msg: "simulated unresolvable HEAD", checks: []bmCheck{
				bmRC("unresolvable HEAD -> exit 2", 2),
				noVerdict("unresolvable HEAD: emits no verdict line", notVerdict...),
				bmHas("unresolvable HEAD: names the failure", "cannot resolve HEAD"),
				shimFired("unresolvable HEAD")}},
		{args: func(*fpFx) []string { return []string{"", "", ""} }, checks: []bmCheck{
			bmRC("missing arguments -> exit 2", 2)}},
		// 10: merged into origin/main, local main left behind; handed the
		// bare name — the KAN-88 regression.
		{setup: func(fx *fpFx) { fx.withOrigin(); fx.work(); fx.mergeOrigin() }, checks: []bmCheck{
			bmPrefix("KAN-88: bare 'main' behind origin, merged into origin/main -> RUN2", "RUN2"),
			bmHas("KAN-88: RUN2 verdict names origin/main", "origin/main")}},
		// 11: the same shape handed origin/main explicitly is unchanged.
		{setup: func(fx *fpFx) { fx.withOrigin(); fx.work(); fx.mergeOrigin() },
			args: func(fx *fpFx) []string { return []string{fx.repo, "origin/main", fx.recorded} }, checks: []bmCheck{
				bmPrefix("KAN-88: explicit origin/main -> RUN2, unchanged", "RUN2"),
				bmHas("KAN-88: explicit origin/main verdict names origin/main", "origin/main")}},
		{setup: func(fx *fpFx) { fx.withOrigin(); fx.work() }, checks: []bmCheck{
			bmPrefix("KAN-88: bare 'main' resolved to origin/main, unmerged -> RUN1", "RUN1"),
			bmHas("KAN-88: RUN1 verdict names origin/main", "origin/main")}},
		// 13 (F9): resolveRemoteBase over a dash-prefixed base ref, both ways.
		{setup: func(fx *fpFx) {
			fx.withOrigin()
			fx.g.Git(fx.repo, "update-ref", "refs/remotes/origin/-weird", fx.g.Git(fx.repo, "rev-parse", "HEAD"))
		}, run: func(fx *fpFx) (guardtest.GuardResult, error) {
			git := core.EnvGit(core.Env{Dir: fx.dir, Getenv: os.Getenv})
			return guardtest.GuardResult{Out: ResolveRemoteBase(git, fx.repo, "-weird") + "|" +
				ResolveRemoteBase(git, fx.repo, "-no-such-ref")}, nil
		}, checks: []bmCheck{
			bmPrefix("F9: dash-prefixed base ref with an origin/ counterpart resolves to origin/-weird", "origin/-weird|"),
			{"F9: dash-prefixed base ref with no origin/ counterpart passes through unchanged", func(r guardtest.GuardResult, _ *bmFx) bool {
				return strings.HasSuffix(r.Out, "|-no-such-ref")
			}}}},
		// 14 (F9): no input can make --end-of-options observable (the fixed
		// refs/remotes/origin/ prefix), so the source carries the pin. The
		// label is the harness's; resolve-remote-base.sh's function now lives
		// in git.go.
		{run: func(*fpFx) (guardtest.GuardResult, error) {
			b, err := os.ReadFile("git.go")
			return guardtest.GuardResult{Out: string(b)}, err
		}, checks: []bmCheck{
			bmHas("F9: resolve-remote-base.sh's rev-parse call still carries --end-of-options", `"rev-parse", "--verify", "--end-of-options",`)}},
		// 15 (F14): the stub's match is exact equality against one argument.
		{prep: func(t *testing.T, fx *fpFx) {
			fx.stub = fx.dir + "/shim"
			guardtest.StubGit(t, fx.stub, `has abc "$@"`, "should never fire")
		}, run: func(fx *fpFx) (guardtest.GuardResult, error) {
			out, err := exec.Command(fx.stub+"/git", "xabcx").CombinedOutput()
			rc := 0
			if ee, ok := err.(*exec.ExitError); ok {
				rc = ee.ExitCode()
			} else if err != nil {
				return guardtest.GuardResult{}, err
			}
			return guardtest.GuardResult{Rc: rc, Out: string(out)}, nil
		}, checks: []bmCheck{
			bmLacks("F14: an argument that merely contains the match arg is not intercepted", "should never fire"),
			{"F14: superstring argument did not exit 128 (the shim's own fatal exit)", func(r guardtest.GuardResult, _ *bmFx) bool { return r.Rc != 128 }},
			{"F14: superstring argument left no .fired sentinel", func(_ guardtest.GuardResult, fx *bmFx) bool {
				_, err := os.Stat(fx.stub + "/.fired")
				return os.IsNotExist(err)
			}}}},
		// 17-18: the main checkout's branch and tracked state are not
		// asserted — run 2 only fast-forwards it — so neither turns a RUN2
		// into a REFUSE.
		{setup: func(fx *fpFx) { merged(fx); fx.g.Git(fx.main, "checkout", "-q", "-b", "other") }, checks: []bmCheck{
			bmPrefix("main checkout off base -> RUN2", "RUN2"),
			bmRC("main checkout off base: exit 0", 0)}},
		{setup: func(fx *fpFx) { merged(fx); fx.g.AppendLine(fx.main+"/file.txt", "dirty") }, checks: []bmCheck{
			bmPrefix("main checkout has tracked changes -> RUN2", "RUN2")}},
		// A relative worktree argument resolves against the working directory.
		{setup: merged, args: func(fx *fpFx) []string { return []string{"main-worktrees/demo", "main", fx.recorded} },
			checks: []bmCheck{
				{"port: a relative worktree resolves against the working directory", func(r guardtest.GuardResult, _ *bmFx) bool {
					return r.Rc == 0 && strings.HasPrefix(r.Stdout, "RUN2: ")
				}}}},
	}

	for i, c := range cases {
		// The sandbox belongs to the parent test, so it outlives the
		// parallel subtest reading this case's one run.
		fx := &fpFx{bmFx: bmFx{dir: t.TempDir()}}
		if c.stub != "" {
			fx.stub = fx.dir + "/shim"
			guardtest.StubGit(t, fx.stub, c.stub, c.msg)
		}
		if c.prep != nil {
			c.prep(t, fx)
		}
		run := func() (guardtest.GuardResult, error) {
			if c.setup != nil {
				c.setup(fx)
			}
			var args []string
			if c.args != nil {
				args = c.args(fx)
			} else {
				args = []string{fx.repo, "main", fx.recorded}
			}
			if fx.g.Err != nil {
				return guardtest.GuardResult{}, fx.g.Err
			}
			if c.run != nil {
				return c.run(fx)
			}
			return runGuard("check-finish-preflight", args, fpEnv(fx.dir, fx.stub)), nil
		}
		// One parallel subtest runs the case, its checks nested beneath it:
		// a parallel subtest per check held a -parallel slot apiece while
		// the one running the case worked and the rest waited on it.
		t.Run(fmt.Sprint("run ", i), func(t *testing.T) {
			t.Parallel()
			r, err := run()
			for _, chk := range c.checks {
				t.Run(chk.label, func(t *testing.T) {
					if err != nil {
						t.Fatal(err)
					}
					if !chk.ok(r, &fx.bmFx) {
						t.Fatalf("rc=%d out=%s", r.Rc, r.Out)
					}
				})
			}
		})
	}
}

// TestFinishPreflightIsAValue: integrate-change prepare reads the verdict
// from a field, never from a line.
func TestFinishPreflightIsAValue(t *testing.T) {
	fx := &fpFx{bmFx: bmFx{dir: t.TempDir()}}
	fx.newRepo("")
	fx.work()
	p, rc := FinishPreflight(fpEnv(fx.dir, ""), fx.repo, "main", fx.recorded, os.Stderr)
	if rc != 0 || p.Kind != "RUN1" {
		t.Fatalf("FinishPreflight = %+v, %d; want RUN1", p, rc)
	}
}

type bmCheck struct {
	label string
	ok    func(r guardtest.GuardResult, fx *bmFx) bool
}

func bmRC(label string, want int) bmCheck {
	return bmCheck{label, func(r guardtest.GuardResult, _ *bmFx) bool { return r.Rc == want }}
}

func bmPrefix(label, p string) bmCheck {
	return bmCheck{label, func(r guardtest.GuardResult, _ *bmFx) bool { return strings.HasPrefix(r.Out, p) }}
}

func bmHas(label, s string) bmCheck {
	return bmCheck{label, func(r guardtest.GuardResult, _ *bmFx) bool { return strings.Contains(r.Out, s) }}
}

func bmLacks(label, s string) bmCheck {
	return bmCheck{label, func(r guardtest.GuardResult, _ *bmFx) bool { return !strings.Contains(r.Out, s) }}
}

// noVerdict is the harness's `case "$OUT" in <verdict>*) fail`.
func noVerdict(label string, prefixes ...string) bmCheck {
	return bmCheck{label, func(r guardtest.GuardResult, _ *bmFx) bool {
		for _, p := range prefixes {
			if strings.HasPrefix(r.Out, p) {
				return false
			}
		}
		return true
	}}
}

// shimFired is assert_shim_fired.
func shimFired(label string) bmCheck {
	return bmCheck{label + ": shim actually intercepted the call", func(_ guardtest.GuardResult, fx *bmFx) bool {
		_, err := os.Stat(fx.stub + "/.fired")
		return err == nil
	}}
}

// bmFx is one case's sandbox: repo is new_repo's REPO (a copy of the
// template), recorded its RECORDED_BASE, stub the case's shim directory.
type bmFx struct {
	dir, repo, recorded, stub string
	g                         guardtest.FxGit
}

// advanceBase is advance_base: one commit per file on main, then back to demo.
func (fx *bmFx) advanceBase(files ...string) {
	fx.g.Git(fx.repo, "checkout", "-q", "main")
	for _, f := range files {
		fx.g.AppendLine(fx.repo+"/"+f, "moved")
		fx.g.Git(fx.repo, "add", f)
		fx.g.Git(fx.repo, "commit", "-qm", "advance: "+f)
	}
	fx.g.Git(fx.repo, "checkout", "-q", "demo")
}

// withOrigin is new_repo_with_origin, built fresh: a clone carries its
// origin's absolute path, so it cannot be copied from a template.
func (fx *bmFx) withOrigin() {
	origin := fx.dir + "/origin"
	fx.repo = fx.dir + "/clone"
	fx.g.CopyShape(origin, guardtest.RepoShape{Branch: "main", Bare: true})
	fx.g.Git("", "clone", "-q", origin, fx.repo)
	fx.g.Write(fx.repo+"/base.txt", "base")
	fx.g.Write(fx.repo+"/shared.txt", "shared-base")
	fx.g.Git(fx.repo, "add", "base.txt", "shared.txt")
	fx.g.Git(fx.repo, "commit", "-qm", "base")
	fx.g.Git(fx.repo, "push", "-q", "origin", "main")
	fx.recorded = fx.g.Git(fx.repo, "rev-parse", "HEAD")
	fx.g.Git(fx.repo, "checkout", "-q", "-b", "demo")
}

// wide is case 6's files: n tracked files, each touched by the base and by
// this change.
func (fx *bmFx) wide(n int) {
	var files []string
	for i := 1; i <= n; i++ {
		files = append(files, fmt.Sprintf("wide%02d.txt", i))
	}
	fx.overlap(files...)
}

// overlap commits files on both sides: added, then touched by the base and
// by this change.
func (fx *bmFx) overlap(files ...string) {
	for _, f := range files {
		fx.g.Write(fx.repo+"/"+f, "wide-base")
	}
	fx.g.Git(fx.repo, append([]string{"add"}, files...)...)
	fx.g.Git(fx.repo, "commit", "-qm", "add wide files")
	fx.advanceBase(files...)
	for _, f := range files {
		fx.g.AppendLine(fx.repo+"/"+f, "demo-wide")
		fx.g.Git(fx.repo, "add", f)
	}
	fx.g.Git(fx.repo, "commit", "-qm", "demo touches all wide files")
}

// TestRunGuardMergesAChildsTwoStreams pins the lock on runGuard's merged
// buffer: a child process given both writers copies each on its own
// goroutine, which the race detector reports without the lock.
func TestRunGuardMergesAChildsTwoStreams(t *testing.T) {
	core.Registry["test-two-streams"] = func(_ []string, _ core.Env, stdout, stderr io.Writer) int {
		c := exec.Command("sh", "-c", "i=0; while [ $i -lt 200 ]; do echo out; echo err >&2; i=$((i+1)); done")
		c.Stdout, c.Stderr = stdout, stderr
		if c.Run() != nil {
			return 1
		}
		return 0
	}
	t.Cleanup(func() { delete(core.Registry, "test-two-streams") })
	r := runGuard("test-two-streams", nil, core.Env{})
	if r.Rc != 0 || strings.Count(r.Out, "out")+strings.Count(r.Out, "err") != 400 {
		t.Fatalf("runGuard = rc %d, %d lines merged; want rc 0 and 400", r.Rc, strings.Count(r.Out, "out")+strings.Count(r.Out, "err"))
	}
}
