package gitops

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tweety53/agents/stats/internal/guard/core"
	"github.com/tweety53/agents/stats/internal/guard/guardtest"
	"github.com/tweety53/agents/stats/internal/smoke"
)

// Every case of scripts/test-resolve-base-branch.sh at c5379c0a: one subtest
// per harness case, and inside it one subtest per ok: label -- exit, stdout,
// stderr. The harness asserted a stderr substring; each stderr here is the
// whole text the bash printed at c5379c0a. Fixture repositories are built
// once (rbbMasters) and copied per case. The harness's PATH-shimmed git is
// the same stub on Env's PATH here: the guard resolves git over env's PATH,
// as the bash did.

// rbbFixture is the master trees, built once: a bare remote, a clone of it
// on spectre/fixture with and without refs/remotes/origin/HEAD, and a
// repository with no remote at all -- the harness's new_worktree,
// new_worktree_no_head and new_worktree_no_origin.
type rbbFixture struct{ remote, wt, noHead, noOrigin string }

var rbbMasters = sync.OnceValues(func() (rbbFixture, error) {
	dir, err := os.MkdirTemp(guardtest.ExecFixtures.Dir, "resolve-base-branch-master")
	if err != nil {
		return rbbFixture{}, err
	}
	f := rbbFixture{dir + "/remote", dir + "/wt", dir + "/nohead", dir + "/noorigin"}
	seed := dir + "/seed"
	git := func(args ...string) error {
		cmd := exec.Command(guardtest.FixtureGit, args...)
		cmd.Env = append(append(os.Environ(), guardtest.FixtureGitEnv...),
			"GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.invalid",
			"GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@example.invalid")
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("git %v: %v\n%s", args, err, out)
		}
		return nil
	}
	for dir, s := range map[string]guardtest.RepoShape{
		f.remote:   {Branch: "main", Bare: true},
		seed:       {Branch: "main"},
		f.noOrigin: {Branch: "spectre/fixture"},
	} {
		if err := guardtest.CopyShape(dir, s); err != nil {
			return f, err
		}
	}
	for _, d := range []string{seed, f.noOrigin} {
		if err := os.WriteFile(d+"/file.txt", []byte("base\n"), 0o644); err != nil {
			return f, err
		}
	}
	steps := [][]string{
		{"-C", seed, "add", "file.txt"},
		{"-C", seed, "commit", "-qm", "base"},
		{"-C", seed, "remote", "add", "origin", f.remote},
		{"-C", seed, "push", "-q", "origin", "main"},
		{"-C", seed, "push", "-q", "origin", "main:feature/offline-mode"},
		{"-C", seed, "push", "-q", "origin", "main:feature/other"},
		{"-C", f.noOrigin, "add", "file.txt"},
		{"-C", f.noOrigin, "commit", "-qm", "base"},
	}
	for _, wt := range []string{f.wt, f.noHead} {
		steps = append(steps, []string{"clone", "-q", f.remote, wt},
			[]string{"-C", wt, "remote", "set-head", "origin", "-a"},
			[]string{"-C", wt, "checkout", "-q", "-b", "spectre/fixture"})
	}
	steps = append(steps, []string{"-C", f.noHead, "remote", "set-head", "origin", "-d"})
	for _, s := range steps {
		if err := git(s...); err != nil {
			return f, err
		}
	}
	return f, nil
})

// rbbCopy is one case's own copy of a master tree.
func rbbCopy(t *testing.T, master string) string {
	t.Helper()
	dst := t.TempDir() + "/wt"
	if err := os.CopyFS(dst, os.DirFS(master)); err != nil {
		t.Fatal(err)
	}
	return dst
}

// rbbShim is the harness's shim_git: `fetch --quiet origin` is a no-op (so a
// deleted origin/HEAD survives the guard's own fetch), `remote show origin`
// answers from a `show` file beside the stub when there is one, and every
// other call reaches the real git. It returns the PATH entry holding it.
func rbbShim(t *testing.T, show string) string {
	t.Helper()
	bin := t.TempDir()
	guardtest.WriteExec(t, bin+"/git", `#!/usr/bin/env bash
d="$(dirname -- "$0")"
case "$*" in
  *"fetch --quiet origin"*) exit 0 ;;
  *"remote show origin"*) if [ -f "$d/show" ]; then cat "$d/show"; exit 0; fi ;;
esac
exec `+strconv.Quote(guardtest.FixtureGit)+` "$@"
`)
	if show != "" {
		guardtest.WriteFile(t, bin+"/show", show)
	}
	return bin
}

func rbbGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command(guardtest.FixtureGit, append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), guardtest.FixtureGitEnv...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func TestResolveBaseBranch(t *testing.T) {
	smoke.Heavy(t)
	t.Parallel()
	const invalid = "resolve-base-branch: the resolved base branch name is invalid\n"
	type res struct {
		label   string
		args    []string
		pathDir string // prepended to PATH; "" for none
		code    int
		out     string // the harness's expected branch; "" for a refusal
		err     string
		skip    string
	}
	cases := []struct {
		name  string
		setup func(t *testing.T, fx rbbFixture) res
	}{
		{"1", func(t *testing.T, fx rbbFixture) res {
			wt := rbbCopy(t, fx.wt)
			return res{label: "origin/HEAD set", args: []string{wt}, out: "main"}
		}},
		{"2", func(t *testing.T, fx rbbFixture) res {
			wt := rbbCopy(t, fx.noHead)
			return res{label: "origin/HEAD deleted, remote show answers", args: []string{wt}, pathDir: rbbShim(t, ""), out: "main"}
		}},
		{"3", func(t *testing.T, fx rbbFixture) res {
			wt := rbbCopy(t, fx.wt)
			rbbGit(t, wt, "checkout", "-q", "--detach", "main")
			return res{label: "detached HEAD", args: []string{wt}, code: 1, err: "resolve-base-branch: HEAD is detached in " + wt + "\n"}
		}},
		{"4", func(t *testing.T, fx rbbFixture) res {
			wt := rbbCopy(t, fx.wt)
			rbbGit(t, wt, "checkout", "-q", "main")
			return res{label: "base equals current branch", args: []string{wt}, code: 1,
				err: "resolve-base-branch: base branch 'main' is the same as the current branch — refusing to compare a branch with itself\n"}
		}},
		{"5", func(t *testing.T, fx rbbFixture) res {
			wt := rbbCopy(t, fx.noHead)
			show := "* remote origin\n  Fetch URL: " + fx.remote + "\n  Remote branch:\n    main tracked\n"
			return res{label: "neither resolution path answers", args: []string{wt}, pathDir: rbbShim(t, show), code: 1,
				err: "resolve-base-branch: could not resolve a base branch in " + wt + "\n"}
		}},
		{"6", func(t *testing.T, fx rbbFixture) res {
			wt := rbbCopy(t, fx.noOrigin)
			return res{label: "no origin remote", args: []string{wt}, code: 3,
				err: "resolve-base-branch: no 'origin' remote configured in " + wt + "\n"}
		}},
		{"7", func(t *testing.T, fx rbbFixture) res {
			dir := t.TempDir()
			return res{label: "plain directory, not a worktree", args: []string{dir}, code: 2,
				err: "resolve-base-branch: " + dir + " is not a git worktree\n"}
		}},
		{"8", func(t *testing.T, fx rbbFixture) res {
			dir := t.TempDir() + "/missing"
			return res{label: "directory does not exist", args: []string{dir}, code: 2,
				err: "resolve-base-branch: " + dir + " is not a directory\n"}
		}},
		{"9", func(t *testing.T, fx rbbFixture) res {
			return res{label: "no argument", code: 2, err: "usage: flow-guard resolve-base-branch [--fetch] <dir>\n"}
		}},
		{"10", func(t *testing.T, fx rbbFixture) res {
			wt := rbbCopy(t, fx.noHead)
			return res{label: "hostile HEAD branch value: leading dash", args: []string{wt},
				pathDir: rbbShim(t, "* remote origin\n  HEAD branch: -x\n"), code: 1, err: invalid}
		}},
		{"11", func(t *testing.T, fx rbbFixture) res {
			wt := rbbCopy(t, fx.noHead)
			return res{label: "hostile HEAD branch value: control character", args: []string{wt},
				pathDir: rbbShim(t, "* remote origin\n  HEAD branch: bad\x01name\n"), code: 1, err: invalid}
		}},
		// The bash pinned LC_ALL=C because its `case` ranges collated; the
		// port compares bytes, so the caller's locale cannot reach the
		// validation at all, and git's children still get LC_ALL=C.
		{"12", func(t *testing.T, fx rbbFixture) res {
			wt := rbbCopy(t, fx.noHead)
			return res{label: "hostile HEAD branch value: non-ASCII byte under a UTF-8 locale", args: []string{wt},
				pathDir: rbbShim(t, "* remote origin\n  HEAD branch: main\xc3\xa9x\n"), code: 1, err: invalid}
		}},
		// Skipped, as the harness skipped it, where this process can read a
		// mode-000 file or git stores the ref packed.
		{"13", func(t *testing.T, fx rbbFixture) res {
			wt := rbbCopy(t, fx.wt)
			r := res{label: "current branch ref unreadable", args: []string{wt}, code: 2,
				err: "resolve-base-branch: could not read the current branch in " + wt + "\n"}
			ref := wt + "/.git/refs/heads/spectre/fixture"
			if _, err := os.Stat(ref); err != nil {
				r.skip = "this git stores the ref packed rather than loose"
				return r
			}
			if err := os.Chmod(ref, 0); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(ref, 0o644) })
			if f, err := os.Open(ref); err == nil {
				f.Close()
				r.skip = "this process can read a mode-000 file"
			}
			return r
		}},
		// A base recorded on the branch at kickoff (branch.<cur>.flowBase)
		// wins over origin/HEAD, and passes the same refusals a remote one
		// does.
		{"14", func(t *testing.T, fx rbbFixture) res {
			wt := rbbCopy(t, fx.wt)
			rbbGit(t, wt, "config", "branch.spectre/fixture.flowBase", "feature/offline-mode")
			return res{label: "recorded flowBase wins over origin/HEAD", args: []string{wt}, out: "feature/offline-mode"}
		}},
		{"15", func(t *testing.T, fx rbbFixture) res {
			wt := rbbCopy(t, fx.wt)
			rbbGit(t, wt, "config", "branch.spectre/fixture.flowBase", "spectre/fixture")
			return res{label: "recorded flowBase equals current branch", args: []string{wt}, code: 1,
				err: "resolve-base-branch: base branch 'spectre/fixture' is the same as the current branch — refusing to compare a branch with itself\n"}
		}},
		{"16", func(t *testing.T, fx rbbFixture) res {
			wt := rbbCopy(t, fx.wt)
			rbbGit(t, wt, "config", "branch.spectre/fixture.flowBase", "-x")
			return res{label: "hostile recorded flowBase: leading dash", args: []string{wt}, code: 1, err: invalid}
		}},
		// A request branch `<session>-r<n>` inherits its session branch's
		// recorded base; its own record wins.
		{"17", func(t *testing.T, fx rbbFixture) res {
			wt := rbbCopy(t, fx.wt)
			rbbGit(t, wt, "config", "branch.spectre/fixture.flowBase", "feature/offline-mode")
			rbbGit(t, wt, "checkout", "-q", "-b", "spectre/fixture-r2")
			return res{label: "request branch inherits the session flowBase", args: []string{wt}, out: "feature/offline-mode"}
		}},
		{"18", func(t *testing.T, fx rbbFixture) res {
			wt := rbbCopy(t, fx.wt)
			rbbGit(t, wt, "config", "branch.spectre/fixture.flowBase", "feature/offline-mode")
			rbbGit(t, wt, "checkout", "-q", "-b", "spectre/fixture-r2")
			rbbGit(t, wt, "config", "branch.spectre/fixture-r2.flowBase", "feature/other")
			return res{label: "request branch's own flowBase wins over the session's", args: []string{wt}, out: "feature/other"}
		}},
	}
	fn := core.Registry["resolve-base-branch"]
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if fn == nil {
				t.Fatal("resolve-base-branch is not registered")
			}
			fx, err := rbbMasters()
			if err != nil {
				t.Fatal(err)
			}
			r := c.setup(t, fx)
			if r.skip != "" {
				t.Skip(r.skip)
			}
			env := core.Env{Dir: t.TempDir(), Getenv: os.Getenv}
			if r.pathDir != "" {
				env.Getenv = guardtest.PathEnv(r.pathDir)
			}
			var out, errb bytes.Buffer
			code := fn(r.args, env, &out, &errb)
			wantOut := ""
			if r.out != "" {
				wantOut = r.out + "\n"
			}
			exitLabel, outLabel, errLabel := r.label+": exit "+strconv.Itoa(r.code), r.label+": stdout empty", r.label+": stderr names the failure"
			if r.code == 0 {
				outLabel, errLabel = r.label+": stdout is '"+r.out+"'", r.label+": stderr empty"
			}
			t.Run(exitLabel, func(t *testing.T) {
				if code != r.code {
					t.Fatalf("exit %d, want %d; stdout %q stderr %q", code, r.code, out.String(), errb.String())
				}
			})
			t.Run(outLabel, func(t *testing.T) {
				if out.String() != wantOut {
					t.Fatalf("stdout %q, want %q", out.String(), wantOut)
				}
			})
			t.Run(errLabel, func(t *testing.T) {
				if errb.String() != r.err {
					t.Fatalf("stderr %q, want %q", errb.String(), r.err)
				}
			})
		})
	}
}

// TestResolveBaseBranchRefusesARecordedBaseGoneFromOrigin pins KAN-911: a
// recorded base origin no longer carries -- merged and deleted -- is refused
// by name rather than resolved.
func TestResolveBaseBranchRefusesARecordedBaseGoneFromOrigin(t *testing.T) {
	t.Parallel()
	fx, err := rbbMasters()
	if err != nil {
		t.Fatal(err)
	}
	wt := rbbCopy(t, fx.wt)
	rbbGit(t, wt, "config", "branch.spectre/fixture.flowBase", "feature/gone")
	var out, errb bytes.Buffer
	code := core.Registry["resolve-base-branch"]([]string{wt}, core.Env{Dir: t.TempDir(), Getenv: os.Getenv}, &out, &errb)
	if code != 1 || out.String() != "" || !strings.Contains(errb.String(), "recorded base 'feature/gone' is not on origin") {
		t.Fatalf("exit %d stdout %q stderr %q, want exit 1 naming the gone base", code, out.String(), errb.String())
	}
}

// TestResolveBaseBranchBoundsAStalledRemote pins kan-1132's self-review, F2:
// an origin whose ssh connection stalls holds each call to it no longer than
// rbbRemoteTimeout, and the recorded base still resolves. The stalled ssh is
// a GIT_SSH_COMMAND stub, deterministic where a TCP timeout is not.
func TestResolveBaseBranchBoundsAStalledRemote(t *testing.T) {
	wt := t.TempDir()
	for _, args := range [][]string{
		{"init", "-q", "-b", "feat"},
		{"commit", "-q", "--allow-empty", "-m", "one"},
		{"config", "branch.feat.flowBase", "main"},
		{"remote", "add", "origin", "ssh://example.invalid/x.git"},
	} {
		rbbGit(t, wt, args...)
	}
	stub := t.TempDir() + "/ssh"
	guardtest.WriteExec(t, stub, "#!/bin/sh\nexec sleep 60\n")
	t.Setenv("GIT_SSH_COMMAND", stub)
	old := rbbRemoteTimeout
	rbbRemoteTimeout = 100 * time.Millisecond
	t.Cleanup(func() { rbbRemoteTimeout = old })

	start := time.Now()
	var out, errb bytes.Buffer
	code := core.Registry["resolve-base-branch"]([]string{wt}, core.Env{Dir: t.TempDir(), Getenv: os.Getenv}, &out, &errb)
	if code != 0 || out.String() != "main\n" {
		t.Errorf("exit %d stdout %q stderr %q, want exit 0 and main", code, out.String(), errb.String())
	}
	if d := time.Since(start); d >= 20*time.Second {
		t.Errorf("took %s against a stalled remote, want under 20s", d)
	}
}
