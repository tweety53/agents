package gitops

import (
	"strings"
	"testing"

	"github.com/tweety53/agents/stats/internal/guard/core"
)

func TestResolveBaseBranch(t *testing.T) {
	const invalid = "resolve-base-branch: the resolved base branch name is invalid\n"
	usage := "usage: flow-guard resolve-base-branch [--no-fetch] <dir>\n"

	for _, tc := range []struct {
		name    string
		over    func(k func(...string) string) map[string]core.Result
		args    func(dir string) []string // {dir} when nil
		dir     func(t *testing.T) string // a fresh temp dir when nil
		wantRc  int
		wantOut string
		wantErr func(dir string) string
		reason  string
	}{
		{name: "origin/HEAD names the base", wantOut: "main\n"},
		{name: "origin/HEAD deleted, remote show answers",
			over: func(k func(...string) string) map[string]core.Result {
				return map[string]core.Result{
					k("symbolic-ref", "--quiet", "--short", "refs/remotes/origin/HEAD"): code(1),
					k("remote", "show", "origin"):                                       ok("* remote origin\n  HEAD branch: main\n"),
				}
			}, wantOut: "main\n"},
		{name: "neither resolution path answers",
			over: func(k func(...string) string) map[string]core.Result {
				return map[string]core.Result{
					k("symbolic-ref", "--quiet", "--short", "refs/remotes/origin/HEAD"): code(1),
					k("remote", "show", "origin"):                                       ok("* remote origin\n  Remote branch:\n    main tracked\n"),
				}
			}, wantRc: 1, reason: "could-not-resolve-a-base",
			wantErr: func(d string) string { return "resolve-base-branch: could not resolve a base branch in " + d + "\n" }},
		{name: "remote show unreachable",
			over: func(k func(...string) string) map[string]core.Result {
				return map[string]core.Result{
					k("symbolic-ref", "--quiet", "--short", "refs/remotes/origin/HEAD"): code(1),
					k("remote", "show", "origin"):                                       code(-1),
				}
			}, wantRc: 1, reason: "could-not-resolve-a-base",
			wantErr: func(d string) string { return "resolve-base-branch: could not resolve a base branch in " + d + "\n" }},
		{name: "detached HEAD",
			over: func(k func(...string) string) map[string]core.Result {
				return map[string]core.Result{k("branch", "--show-current"): ok("")}
			}, wantRc: 1, reason: "head-detached",
			wantErr: func(d string) string { return "resolve-base-branch: HEAD is detached in " + d + "\n" }},
		{name: "unreadable current branch",
			over: func(k func(...string) string) map[string]core.Result {
				return map[string]core.Result{k("branch", "--show-current"): code(128)}
			}, wantRc: 2, reason: "cannot-read-current-branch",
			wantErr: func(d string) string { return "resolve-base-branch: could not read the current branch in " + d + "\n" }},
		{name: "base equals the current branch",
			over: func(k func(...string) string) map[string]core.Result {
				return map[string]core.Result{k("branch", "--show-current"): ok("main\n")}
			}, wantRc: 1, reason: "base-is-current-branch",
			wantErr: func(string) string {
				return "resolve-base-branch: base branch 'main' is the same as the current branch — refusing to compare a branch with itself\n"
			}},
		{name: "no origin remote",
			over: func(k func(...string) string) map[string]core.Result {
				return map[string]core.Result{k("remote", "get-url", "origin"): code(2)}
			}, wantRc: 3, reason: "no-origin-remote",
			wantErr: func(d string) string { return "resolve-base-branch: no 'origin' remote configured in " + d + "\n" }},
		{name: "not a git worktree",
			over: func(k func(...string) string) map[string]core.Result {
				return map[string]core.Result{k("rev-parse", "--git-dir"): code(128)}
			}, wantRc: 2, reason: "not-a-worktree",
			wantErr: func(d string) string { return "resolve-base-branch: " + d + " is not a git worktree\n" }},
		{name: "directory does not exist",
			dir:    func(t *testing.T) string { return t.TempDir() + "/missing" },
			wantRc: 2, reason: "not-a-directory",
			wantErr: func(d string) string { return "resolve-base-branch: " + d + " is not a directory\n" }},
		{name: "no argument", args: func(string) []string { return nil }, wantRc: 2, reason: "usage",
			wantErr: func(string) string { return usage }},
		{name: "hostile HEAD branch: leading dash",
			over: func(k func(...string) string) map[string]core.Result {
				return map[string]core.Result{
					k("symbolic-ref", "--quiet", "--short", "refs/remotes/origin/HEAD"): code(1),
					k("remote", "show", "origin"):                                       ok("* remote origin\n  HEAD branch: -x\n"),
				}
			}, wantRc: 1, reason: "base-name-invalid", wantErr: func(string) string { return invalid }},
		{name: "hostile HEAD branch: control character",
			over: func(k func(...string) string) map[string]core.Result {
				return map[string]core.Result{
					k("symbolic-ref", "--quiet", "--short", "refs/remotes/origin/HEAD"): code(1),
					k("remote", "show", "origin"):                                       ok("* remote origin\n  HEAD branch: bad\x01name\n"),
				}
			}, wantRc: 1, reason: "base-name-invalid", wantErr: func(string) string { return invalid }},
		{name: "hostile HEAD branch: non-ASCII byte",
			over: func(k func(...string) string) map[string]core.Result {
				return map[string]core.Result{
					k("symbolic-ref", "--quiet", "--short", "refs/remotes/origin/HEAD"): code(1),
					k("remote", "show", "origin"):                                       ok("* remote origin\n  HEAD branch: main\xc3\xa9x\n"),
				}
			}, wantRc: 1, reason: "base-name-invalid", wantErr: func(string) string { return invalid }},
		{name: "recorded flowBase wins over origin/HEAD",
			over: func(k func(...string) string) map[string]core.Result {
				return map[string]core.Result{
					k("branch", "--show-current"):                        ok("flow/fixture\n"),
					k("config", "--get", "branch.flow/fixture.flowBase"): ok("feature/offline-mode\n"),
					k("-c", "core.askpass=true", "ls-remote", "--exit-code", "--heads", "origin", "refs/heads/feature/offline-mode"): ok("sha\trefs/heads/feature/offline-mode\n"),
				}
			}, wantOut: "feature/offline-mode\n"},
		{name: "recorded flowBase equals the current branch",
			over: func(k func(...string) string) map[string]core.Result {
				return map[string]core.Result{
					k("branch", "--show-current"):                        ok("flow/fixture\n"),
					k("config", "--get", "branch.flow/fixture.flowBase"): ok("flow/fixture\n"),
				}
			}, wantRc: 1, reason: "base-is-current-branch",
			wantErr: func(string) string {
				return "resolve-base-branch: base branch 'flow/fixture' is the same as the current branch — refusing to compare a branch with itself\n"
			}},
		{name: "hostile recorded flowBase",
			over: func(k func(...string) string) map[string]core.Result {
				return map[string]core.Result{
					k("branch", "--show-current"):                        ok("flow/fixture\n"),
					k("config", "--get", "branch.flow/fixture.flowBase"): ok("-x\n"),
				}
			}, wantRc: 1, reason: "base-name-invalid", wantErr: func(string) string { return invalid }},
		{name: "request branch inherits the session's flowBase",
			over: func(k func(...string) string) map[string]core.Result {
				return map[string]core.Result{
					k("branch", "--show-current"):                        ok("flow/fixture-r2\n"),
					k("config", "--get", "branch.flow/fixture.flowBase"): ok("feature/offline-mode\n"),
					k("-c", "core.askpass=true", "ls-remote", "--exit-code", "--heads", "origin", "refs/heads/feature/offline-mode"): ok("sha\n"),
				}
			}, wantOut: "feature/offline-mode\n"},
		{name: "request branch's own flowBase wins",
			over: func(k func(...string) string) map[string]core.Result {
				return map[string]core.Result{
					k("branch", "--show-current"):                                                                             ok("flow/fixture-r2\n"),
					k("config", "--get", "branch.flow/fixture.flowBase"):                                                      ok("feature/offline-mode\n"),
					k("config", "--get", "branch.flow/fixture-r2.flowBase"):                                                   ok("feature/other\n"),
					k("-c", "core.askpass=true", "ls-remote", "--exit-code", "--heads", "origin", "refs/heads/feature/other"): ok("sha\n"),
				}
			}, wantOut: "feature/other\n"},
		{name: "a recorded base gone from origin is refused",
			over: func(k func(...string) string) map[string]core.Result {
				return map[string]core.Result{
					k("config", "--get", "branch.feat.flowBase"):                                                             ok("feature/gone\n"),
					k("-c", "core.askpass=true", "ls-remote", "--exit-code", "--heads", "origin", "refs/heads/feature/gone"): code(2),
				}
			}, wantRc: 1, reason: "recorded-base-gone",
			wantErr: func(string) string {
				return "resolve-base-branch: recorded base 'feature/gone' is not on origin — point the change at a branch origin has with `git config branch.feat.flowBase <branch>` and re-run\n"
			}},
		{name: "a stalled origin never refuses a recorded base",
			over: func(k func(...string) string) map[string]core.Result {
				return map[string]core.Result{
					k("config", "--get", "branch.feat.flowBase"):               ok("main2\n"),
					k("-c", "core.askpass=true", "fetch", "--quiet", "origin"): timedOut(""),
				}
			}, wantOut: "main2\n"},
		{name: "a timed-out remote show's partial output is never parsed",
			over: func(k func(...string) string) map[string]core.Result {
				return map[string]core.Result{
					k("symbolic-ref", "--quiet", "--short", "refs/remotes/origin/HEAD"): code(1),
					k("remote", "show", "origin"):                                       timedOut("* remote origin\n  HEAD branch: main\n"),
				}
			}, wantRc: 1, reason: "could-not-resolve-a-base",
			wantErr: func(d string) string { return "resolve-base-branch: could not resolve a base branch in " + d + "\n" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if tc.dir != nil {
				dir = tc.dir(t)
			}
			k := func(a ...string) string { return "git -C " + dir + " " + strings.Join(a, " ") }
			base := map[string]core.Result{
				k("rev-parse", "--git-dir"):                                         ok(".git\n"),
				k("remote", "get-url", "origin"):                                    ok("git@example.com:x.git\n"),
				k("-c", "core.askpass=true", "fetch", "--quiet", "origin"):          ok(""),
				k("symbolic-ref", "--quiet", "--short", "refs/remotes/origin/HEAD"): ok("origin/main\n"),
				k("branch", "--show-current"):                                       ok("feat\n"),
			}
			var over map[string]core.Result
			if tc.over != nil {
				over = tc.over(k)
			}
			f := newFx(t.TempDir(), merge(base, over), nil)
			args := []string{dir}
			if tc.args != nil {
				args = tc.args(dir)
			}
			rc, stdout, stderr := f.run(ResolveBaseBranch, args...)
			wantErr := ""
			if tc.wantErr != nil {
				wantErr = tc.wantErr(dir)
			}
			if rc != tc.wantRc || stdout != tc.wantOut || stderr != wantErr {
				t.Fatalf("rc=%d stdout=%q stderr=%q; want rc %d stdout %q stderr %q", rc, stdout, stderr, tc.wantRc, tc.wantOut, wantErr)
			}
			f.wantReason(t, tc.reason)
		})
	}
}

// TestResolveBaseBranchFetchPolicy: origin is fetched unless --no-fetch.
func TestResolveBaseBranchFetchPolicy(t *testing.T) {
	for _, tc := range []struct {
		name      string
		flags     []string
		wantFetch bool
	}{
		{"default fetches", nil, true},
		{"--no-fetch does not", []string{"--no-fetch"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			k := func(a ...string) string { return "git -C " + dir + " " + strings.Join(a, " ") }
			fetch := k("-c", "core.askpass=true", "fetch", "--quiet", "origin")
			f := newFx(t.TempDir(), map[string]core.Result{
				k("rev-parse", "--git-dir"):      ok(".git\n"),
				k("remote", "get-url", "origin"): ok("u\n"),
				fetch:                            ok(""),
				k("symbolic-ref", "--quiet", "--short", "refs/remotes/origin/HEAD"): ok("origin/main\n"),
				k("branch", "--show-current"):                                       ok("feat\n"),
			}, nil)
			if rc, out, e := f.run(ResolveBaseBranch, append(tc.flags, dir)...); rc != 0 || out != "main\n" {
				t.Fatalf("rc=%d out=%q err=%q", rc, out, e)
			}
			if got := f.called(fetch); got != tc.wantFetch {
				t.Fatalf("fetched %v, want %v", got, tc.wantFetch)
			}
		})
	}
}

// TestResolveBaseBranchBoundsEveryCallToOrigin pins kan-1132's self-review,
// F2: the calls that reach origin carry the rbbRemoteTimeout bound, and run
// with the credential-free, prompt-free environment.
func TestResolveBaseBranchBoundsEveryCallToOrigin(t *testing.T) {
	dir := t.TempDir()
	k := func(a ...string) string { return "git -C " + dir + " " + strings.Join(a, " ") }
	f := newFx(t.TempDir(), map[string]core.Result{
		k("rev-parse", "--git-dir"):                                                                      ok(".git\n"),
		k("remote", "get-url", "origin"):                                                                 ok("u\n"),
		k("-c", "core.askpass=true", "fetch", "--quiet", "origin"):                                       ok(""),
		k("symbolic-ref", "--quiet", "--short", "refs/remotes/origin/HEAD"):                              code(1),
		k("remote", "show", "origin"):                                                                    ok("  HEAD branch: main\n"),
		k("branch", "--show-current"):                                                                    ok("feat\n"),
		k("config", "--get", "branch.feat.flowBase"):                                                     ok("main\n"),
		k("-c", "core.askpass=true", "ls-remote", "--exit-code", "--heads", "origin", "refs/heads/main"): ok("sha\n"),
	}, nil)
	if rc, out, e := f.run(ResolveBaseBranch, dir); rc != 0 || out != "main\n" {
		t.Fatalf("rc=%d out=%q err=%q", rc, out, e)
	}
	remote := 0
	for _, c := range f.fe.Calls {
		line := strings.Join(c.Args, " ")
		reaches := strings.Contains(line, " fetch ") || strings.Contains(line, "remote show") || strings.Contains(line, "ls-remote")
		if reaches != (c.Timeout == rbbRemoteTimeout) {
			t.Errorf("%q: Timeout %v, reaches origin %v", line, c.Timeout, reaches)
		}
		if reaches {
			remote++
		}
	}
	if remote != 3 {
		t.Fatalf("%d calls reached origin, want 3 (fetch, remote show, ls-remote)", remote)
	}
}
