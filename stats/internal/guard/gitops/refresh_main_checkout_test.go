package gitops

import (
	"strings"
	"testing"

	"github.com/tweety53/agents/stats/internal/guard/core"
	"github.com/tweety53/agents/stats/internal/guard/guardtest"
)

func TestRefreshMainCheckout(t *testing.T) {
	const (
		tip    = "aaa1111"
		remote = "bbb2222"
		usage  = "usage: refresh-main-checkout <main-checkout> <base>\n"
	)
	origin := "refs/remotes/origin/main"
	// landed is the answers of a dirty checkout whose one tracked change,
	// f.txt, is byte-identical to origin's and unstaged.
	landed := func(k func(...string) string) map[string]core.Result {
		return map[string]core.Result{
			k("status", "--porcelain", "--untracked-files=no"):                                            ok(" M f.txt\n"),
			k("ls-files", "--unmerged"):                                                                   ok(""),
			k("diff", "--name-only", "-z", "--no-renames", "HEAD"):                                        ok("f.txt\x00"),
			k("diff", "--name-only", "-z", "--no-renames", "--cached", "HEAD"):                            ok(""),
			k("--literal-pathspecs", "diff", "--quiet", origin, "--", "f.txt"):                            ok(""),
			k("check-attr", "filter", "-z", "--", "f.txt"):                                                ok("f.txt\x00filter\x00unspecified\x00"),
			k("diff", "--name-only", "-z", "--no-renames", "--diff-filter=A", "HEAD", origin):             ok(""),
			k("--literal-pathspecs", "restore", "--source=HEAD", "--staged", "--worktree", "--", "f.txt"): ok(""),
		}
	}

	for _, tc := range []struct {
		name    string
		over    func(k func(...string) string) map[string]core.Result
		files   map[string]string // written under the repo before the run
		wantRc  int
		wantOut string // stdout, with {repo} for the repo path
		wantErr string // substring of stderr
		reason  string
		noMerge bool
	}{
		{name: "behind is fast-forwarded", wantOut: "REFRESH-DONE: {repo} fast-forwarded " + tip + " -> " + remote + "\n"},
		{name: "current", over: func(k func(...string) string) map[string]core.Result {
			return map[string]core.Result{k("rev-parse", "-q", "--verify", "--short", origin): ok(tip + "\n")}
		}, wantOut: "REFRESH-CURRENT: {repo} already at " + tip + "\n", noMerge: true},
		{name: "current but with tracked changes is refused", over: func(k func(...string) string) map[string]core.Result {
			return map[string]core.Result{
				k("rev-parse", "-q", "--verify", "--short", origin): ok(tip + "\n"),
				k("status", "--porcelain", "--untracked-files=no"):  ok(" M f.txt\n"),
			}
		}, wantRc: 1, wantOut: "REFRESH-REFUSED: {repo} has tracked changes — nothing touched\n", reason: "refresh-refused", noMerge: true},
		{name: "detached is refused", over: func(k func(...string) string) map[string]core.Result {
			return map[string]core.Result{k("symbolic-ref", "-q", "--short", "HEAD"): code(1)}
		}, wantRc: 1, wantOut: "REFRESH-REFUSED: {repo} is detached — nothing touched\n", reason: "refresh-refused", noMerge: true},
		{name: "another branch is refused", over: func(k func(...string) string) map[string]core.Result {
			return map[string]core.Result{k("symbolic-ref", "-q", "--short", "HEAD"): ok("other\n")}
		}, wantRc: 1, wantOut: "REFRESH-REFUSED: {repo} is on other, not main — nothing touched\n", reason: "refresh-refused", noMerge: true},
		{name: "no origin base is refused", over: func(k func(...string) string) map[string]core.Result {
			return map[string]core.Result{k("rev-parse", "-q", "--verify", "--short", origin): code(1)}
		}, wantRc: 1, wantOut: "REFRESH-REFUSED: {repo} has no origin/main — nothing touched\n", reason: "refresh-refused", noMerge: true},
		{name: "local commits origin lacks are refused", over: func(k func(...string) string) map[string]core.Result {
			return map[string]core.Result{k("merge-base", "--is-ancestor", "HEAD", origin): code(1)}
		}, wantRc: 1, wantOut: "REFRESH-REFUSED: {repo} has main commits origin/main lacks — nothing touched\n", reason: "refresh-refused", noMerge: true},
		{name: "staged work that is not a landed copy is refused", over: func(k func(...string) string) map[string]core.Result {
			return map[string]core.Result{k("status", "--porcelain", "--untracked-files=no"): ok("A  h.txt\n"),
				k("ls-files", "--unmerged"): code(128)}
		}, wantRc: 1, wantOut: "REFRESH-REFUSED: {repo} has tracked changes — nothing touched\n", reason: "refresh-refused", noMerge: true},
		{name: "unborn HEAD cannot answer", over: func(k func(...string) string) map[string]core.Result {
			return map[string]core.Result{k("rev-parse", "--short", "HEAD"): failMsg(128, "fatal: ambiguous argument 'HEAD'\n")}
		}, wantRc: 2, wantErr: "ambiguous argument", reason: "git-failed", noMerge: true},
		{name: "unreadable status cannot answer", over: func(k func(...string) string) map[string]core.Result {
			return map[string]core.Result{k("status", "--porcelain", "--untracked-files=no"): failMsg(128, "fatal: index.lock\n")}
		}, wantRc: 2, wantErr: "index.lock", reason: "git-failed", noMerge: true},
		{name: "a fast-forward git refuses cannot answer", over: func(k func(...string) string) map[string]core.Result {
			return map[string]core.Result{k("merge", "--ff-only", "-q", origin): failMsg(128, "error: untracked working tree file g.txt would be overwritten\n")}
		}, wantRc: 2, wantErr: "g.txt", reason: "fast-forward-failed"},
		{name: "landed copies are discarded, then fast-forwarded", over: landed,
			wantOut: "REFRESH-DISCARDED: {repo} 1 tracked paths identical to origin/main\nREFRESH-DONE: {repo} fast-forwarded " + tip + " -> " + remote + "\n"},
		{name: "a restore that fails cannot answer", over: func(k func(...string) string) map[string]core.Result {
			return merge(landed(k), map[string]core.Result{k("--literal-pathspecs", "restore", "--source=HEAD", "--staged", "--worktree", "--", "f.txt"): failMsg(1, "boom\n")})
		}, wantRc: 2, wantErr: "boom", reason: "restore-failed", noMerge: true},
		{name: "an unmerged entry is refused", over: func(k func(...string) string) map[string]core.Result {
			return merge(landed(k), map[string]core.Result{k("ls-files", "--unmerged"): ok("100644 abc 1\tf.txt\n")})
		}, wantRc: 1, wantOut: "REFRESH-REFUSED: {repo} has tracked changes — nothing touched\n", reason: "refresh-refused", noMerge: true},
		{name: "a worktree copy differing from origin refuses the whole set", over: func(k func(...string) string) map[string]core.Result {
			return merge(landed(k), map[string]core.Result{k("--literal-pathspecs", "diff", "--quiet", origin, "--", "f.txt"): code(1)})
		}, wantRc: 1, wantOut: "REFRESH-REFUSED: {repo} has tracked changes — nothing touched\n", reason: "refresh-refused", noMerge: true},
		{name: "an index copy differing from origin refuses", over: func(k func(...string) string) map[string]core.Result {
			return merge(landed(k), map[string]core.Result{
				k("diff", "--name-only", "-z", "--no-renames", "--cached", "HEAD"):             ok("f.txt\x00"),
				k("--literal-pathspecs", "diff", "--quiet", "--cached", origin, "--", "f.txt"): code(1),
			})
		}, wantRc: 1, wantOut: "REFRESH-REFUSED: {repo} has tracked changes — nothing touched\n", reason: "refresh-refused", noMerge: true},
		{name: "a filtered path refuses", over: func(k func(...string) string) map[string]core.Result {
			return merge(landed(k), map[string]core.Result{k("check-attr", "filter", "-z", "--", "f.txt"): ok("f.txt\x00filter\x00strip\x00")})
		}, wantRc: 1, wantOut: "REFRESH-REFUSED: {repo} has tracked changes — nothing touched\n", reason: "refresh-refused", noMerge: true},
		{name: "an untracked path origin adds refuses before discarding", over: func(k func(...string) string) map[string]core.Result {
			return merge(landed(k), map[string]core.Result{k("diff", "--name-only", "-z", "--no-renames", "--diff-filter=A", "HEAD", origin): ok("g.txt\x00")})
		}, files: map[string]string{"g.txt": "mine\n"},
			wantRc: 1, wantOut: "REFRESH-REFUSED: {repo} has untracked g.txt origin/main adds — nothing touched\n", reason: "refresh-refused", noMerge: true},
		{name: "an added path not present here does not block", over: func(k func(...string) string) map[string]core.Result {
			return merge(landed(k), map[string]core.Result{k("diff", "--name-only", "-z", "--no-renames", "--diff-filter=A", "HEAD", origin): ok("g.txt\x00")})
		}, wantOut: "REFRESH-DISCARDED: {repo} 1 tracked paths identical to origin/main\nREFRESH-DONE: {repo} fast-forwarded " + tip + " -> " + remote + "\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := t.TempDir()
			for p, body := range tc.files {
				guardtest.WriteFile(t, repo+"/"+p, body)
			}
			k := func(a ...string) string { return "git -C " + repo + " " + strings.Join(a, " ") }
			base := map[string]core.Result{
				k("-c", "core.askpass=true", "fetch", "--quiet", "origin"): ok(""),
				k("symbolic-ref", "-q", "--short", "HEAD"):                 ok("main\n"),
				k("status", "--porcelain", "--untracked-files=no"):         ok(""),
				k("rev-parse", "--short", "HEAD"):                          ok(tip + "\n"),
				k("rev-parse", "-q", "--verify", "--short", origin):        ok(remote + "\n"),
				k("merge-base", "--is-ancestor", "HEAD", origin):           ok(""),
				k("merge", "--ff-only", "-q", origin):                      ok(""),
				k("diff", "--no-renames", "--name-only", tip, remote):      ok("README.md\n"),
			}
			var over map[string]core.Result
			if tc.over != nil {
				over = tc.over(k)
			}
			f := newFx(t.TempDir(), merge(base, over), nil)
			rc, stdout, stderr := f.run(RefreshMainCheckout, repo, "main")
			wantOut := strings.ReplaceAll(tc.wantOut, "{repo}", repo)
			if rc != tc.wantRc || stdout != wantOut || !strings.Contains(stderr, tc.wantErr) {
				t.Fatalf("rc=%d stdout=%q stderr=%q; want rc %d stdout %q stderr containing %q", rc, stdout, stderr, tc.wantRc, wantOut, tc.wantErr)
			}
			if tc.noMerge && f.called(k("merge", "--ff-only", "-q", origin)) {
				t.Fatal("fast-forwarded")
			}
			f.wantReason(t, tc.reason)
		})
	}

	t.Run("usage", func(t *testing.T) {
		for _, args := range [][]string{{t.TempDir()}, {t.TempDir() + "/absent", "main"}} {
			f := newFx("", nil, nil)
			if rc, out, e := f.run(RefreshMainCheckout, args...); rc != 2 || out != "" || e != usage {
				t.Fatalf("%v: rc=%d out=%q err=%q", args, rc, out, e)
			}
			f.wantReason(t, "usage")
		}
	})
}

// TestRefreshMainCheckoutRestartsFlowd: a refresh that moved a stats/ path
// restarts the live flowd when this checkout's stats/Makefile and
// stats/cmd/flowd exist; a failed restart is exit 2 with make's output.
func TestRefreshMainCheckoutRestartsFlowd(t *testing.T) {
	const tip, remote = "aaa1111", "bbb2222"
	for _, tc := range []struct {
		name     string
		moved    string
		files    []string
		make     core.Result
		wantRc   int
		wantLine string
		wantMake bool
		wantErr  string
	}{
		{"a stats/ refresh restarts flowd", "stats/x.go\n", []string{"stats/Makefile", "stats/cmd/flowd/main.go"}, ok(""), 0, "FLOWD-RESTARTED: ", true, ""},
		{"a failed restart is exit 2", "stats/x.go\n", []string{"stats/Makefile", "stats/cmd/flowd/main.go"}, failMsg(1, "make: boom\n"), 2, "FLOWD-RESTART-FAILED: ", true, "make: boom"},
		{"nothing under stats/ moved", "README.md\n", []string{"stats/Makefile", "stats/cmd/flowd/main.go"}, ok(""), 0, "", false, ""},
		{"another project's stats/ has no flowd", "stats/x.go\n", []string{"stats/Makefile"}, ok(""), 0, "", false, ""},
		{"no stats/Makefile", "stats/x.go\n", []string{"stats/cmd/flowd/main.go"}, ok(""), 0, "", false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := t.TempDir()
			for _, p := range tc.files {
				guardtest.WriteFile(t, repo+"/"+p, "x\n")
			}
			k := func(a ...string) string { return "git -C " + repo + " " + strings.Join(a, " ") }
			makeKey := "make -C " + repo + "/stats restart"
			f := newFx(t.TempDir(), map[string]core.Result{
				k("-c", "core.askpass=true", "fetch", "--quiet", "origin"):              ok(""),
				k("symbolic-ref", "-q", "--short", "HEAD"):                              ok("main\n"),
				k("status", "--porcelain", "--untracked-files=no"):                      ok(""),
				k("rev-parse", "--short", "HEAD"):                                       ok(tip + "\n"),
				k("rev-parse", "-q", "--verify", "--short", "refs/remotes/origin/main"): ok(remote + "\n"),
				k("merge-base", "--is-ancestor", "HEAD", "refs/remotes/origin/main"):    ok(""),
				k("merge", "--ff-only", "-q", "refs/remotes/origin/main"):               ok(""),
				k("diff", "--no-renames", "--name-only", tip, remote):                   ok(tc.moved),
				makeKey: tc.make,
			}, nil)
			rc, stdout, stderr := f.run(RefreshMainCheckout, repo, "main")
			if rc != tc.wantRc || !strings.Contains(stdout, "REFRESH-DONE: ") || !strings.Contains(stdout, tc.wantLine) || !strings.Contains(stderr, tc.wantErr) {
				t.Fatalf("rc=%d stdout=%q stderr=%q", rc, stdout, stderr)
			}
			if f.called(makeKey) != tc.wantMake {
				t.Fatalf("make ran = %v, want %v", f.called(makeKey), tc.wantMake)
			}
			if tc.wantRc == 2 {
				f.wantReason(t, "flowd-restart-failed")
			}
		})
	}
}
