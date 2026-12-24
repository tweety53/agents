package gitops

import (
	"cmp"
	"slices"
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

	for _, tc := range []struct {
		name    string
		over    func(k func(...string) string) map[string]core.Result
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
		{name: "a dirty checkout behind its remote is refused", over: func(k func(...string) string) map[string]core.Result {
			return map[string]core.Result{k("status", "--porcelain", "--untracked-files=no"): ok(" M f.txt\n")}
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
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := t.TempDir()
			k := func(a ...string) string { return "git -C " + repo + " " + strings.Join(a, " ") }
			base := map[string]core.Result{
				k("-c", "core.askpass=true", "fetch", "--quiet", "origin"): ok(""),
				k("symbolic-ref", "-q", "--short", "HEAD"):                 ok("main\n"),
				k("status", "--porcelain", "--untracked-files=no"):         ok(""),
				k("rev-parse", "--short", "HEAD"):                          ok(tip + "\n"),
				k("rev-parse", "-q", "--verify", "--short", origin):        ok(remote + "\n"),
				k("merge-base", "--is-ancestor", "HEAD", origin):           ok(""),
				k("merge", "--ff-only", "-q", origin):                      ok(""),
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

// TestRefreshMainCheckoutPostLand: a fast-forward runs HEAD's `post_land`
// block as one script in the main checkout with the old and new commit.
func TestRefreshMainCheckoutPostLand(t *testing.T) {
	const tip, remote = "aaa1111", "bbb2222"
	const section = "post_land:\n  commands: |\n    if stub-one; then\n\n      stub-two\n    fi\n"
	const script = "bash -e -c if stub-one; then\n\n  stub-two\nfi\n"
	type postLandCase struct {
		name    string
		file    string // the settings file in the working tree, project.yaml when empty
		body    string
		head    string // the settings at HEAD, "" for none
		run     core.Result
		wantRc  int
		wantRun bool
		wantErr string
		reason  string
	}
	cases := []postLandCase{
		{name: "the command runs with both commits", body: section, run: ok(""), wantRun: true},
		{name: "HEAD wins over the working tree", body: "post_land:\n  commands: |\n    uncommitted\n", head: section, run: ok(""), wantRun: true, wantErr: "refresh-main-checkout: WARNING: "},
		{name: "no settings file runs nothing"},
		{name: "no section runs nothing", body: "glossary: g.md\n"},
		{name: "a failing command is exit 2", body: section, run: failMsg(3, "stub: boom\n"), wantRc: 2, wantRun: true, wantErr: "stub: boom", reason: "post-land-failed"},
	}
	for _, b := range brokenSettings {
		cases = append(cases, postLandCase{name: b.name, file: b.file, body: b.body, wantRc: 2, wantErr: b.want, reason: "project-settings-refused"})
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repo := t.TempDir()
			k := func(a ...string) string { return "git -C " + repo + " " + strings.Join(a, " ") }
			if tc.body != "" {
				guardtest.WriteFile(t, repo+"/.flow/"+cmp.Or(tc.file, "project.yaml"), tc.body)
			}
			answers := map[string]core.Result{
				k("-c", "core.askpass=true", "fetch", "--quiet", "origin"):              ok(""),
				k("symbolic-ref", "-q", "--short", "HEAD"):                              ok("main\n"),
				k("status", "--porcelain", "--untracked-files=no"):                      ok(""),
				k("rev-parse", "--short", "HEAD"):                                       ok(tip + "\n"),
				k("rev-parse", "-q", "--verify", "--short", "refs/remotes/origin/main"): ok(remote + "\n"),
				k("merge-base", "--is-ancestor", "HEAD", "refs/remotes/origin/main"):    ok(""),
				k("merge", "--ff-only", "-q", "refs/remotes/origin/main"):               ok(""),
				script: tc.run,
			}
			if tc.head != "" {
				answers = merge(answers, headSettings(repo, tc.head))
			}
			f := newFx(t.TempDir(), answers, nil)
			f.env.Environ = func() []string { return []string{"A=1"} }
			rc, stdout, stderr := f.run(RefreshMainCheckout, repo, "main")
			wantOut := "REFRESH-DONE: " + repo + " fast-forwarded " + tip + " -> " + remote + "\n"
			if tc.reason == "post-land-failed" {
				wantOut += "POST-LAND-FAILED: " + repo + " — exit 3\n"
			}
			if rc != tc.wantRc || stdout != wantOut || !strings.Contains(stderr, tc.wantErr) || (tc.wantErr == "" && stderr != "") {
				t.Fatalf("rc=%d stdout=%q stderr=%q", rc, stdout, stderr)
			}
			f.wantReason(t, tc.reason)
			if f.called(script) != tc.wantRun || f.calledPrefix("bash ") != tc.wantRun {
				t.Fatalf("command ran = %v, want %v", f.called(script), tc.wantRun)
			}
			for _, c := range f.fe.Calls {
				if c.Name != "bash" {
					continue
				}
				wantEnv := []string{"A=1", "FLOW_POST_LAND_FROM=" + tip, "FLOW_POST_LAND_TO=" + remote}
				if c.Dir != repo || !slices.Equal(c.Env, wantEnv) {
					t.Fatalf("dir=%q env=%v", c.Dir, c.Env)
				}
			}
		})
	}
}
