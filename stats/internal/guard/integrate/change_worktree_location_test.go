package integrate

import (
	"bytes"
	"slices"
	"strings"
	"testing"

	"github.com/tweety53/agents/stats/internal/guard/core"
	"github.com/tweety53/agents/stats/internal/guard/guardtest"
)

// TestChangeWorktreeLocation: a linked worktree on flow/<name> (or the
// legacy spectre/<name>) passes; a main checkout, another change's branch or
// a detached HEAD is refused at exit 1; a path git cannot answer for is exit 2.
func TestChangeWorktreeLocation(t *testing.T) {
	wt := t.TempDir()
	ok := func(s string) core.Result { return core.Result{Stdout: []byte(s + "\n")} }
	const linked, common = "/repo/.git/worktrees/demo", "/repo/.git"
	cases := []struct {
		name        string
		args        []string
		inside      core.Result
		gitDir      core.Result
		branch      core.Result
		wantRc      int
		wantOut     string
		wantReasons []string
	}{
		{name: "linked worktree on flow/<name>", gitDir: ok(linked), branch: ok("flow/demo"),
			wantOut: "WORKTREE-LOCATION-OK: " + wt + " on flow/demo"},
		{name: "legacy spectre/<name> is the wrong branch", gitDir: ok(linked), branch: ok("spectre/demo"), wantRc: 1,
			wantOut: "WORKTREE-LOCATION-WRONG-BRANCH: " + wt + " on spectre/demo — expected flow/demo", wantReasons: []string{"worktree-location-wrong"}},
		{name: "main checkout on its change branch", gitDir: ok(common), branch: ok("flow/demo"), wantRc: 1,
			wantOut: "WORKTREE-LOCATION-MAIN-CHECKOUT: " + wt + "\n", wantReasons: []string{"worktree-location-wrong"}},
		{name: "another change's branch", gitDir: ok(linked), branch: ok("flow/other"), wantRc: 1,
			wantOut: "WORKTREE-LOCATION-WRONG-BRANCH: " + wt + " on flow/other — expected flow/demo", wantReasons: []string{"worktree-location-wrong"}},
		{name: "detached HEAD", gitDir: ok(linked), branch: core.Result{Code: 1}, wantRc: 1,
			wantOut: "on detached — expected flow/demo", wantReasons: []string{"worktree-location-wrong"}},
		{name: "not a work tree", inside: core.Result{Code: 128}, wantRc: 2, wantReasons: []string{"not-a-git-work-tree"}},
		{name: "git dir unreadable", gitDir: core.Result{Code: 128}, wantRc: 2, wantReasons: []string{"cannot-resolve-the-git-dir"}},
		{name: "usage", args: []string{wt}, wantRc: 2, wantReasons: []string{"usage"}},
		{name: "missing directory", args: []string{wt + "/gone", "demo"}, wantRc: 2, wantReasons: []string{"not-a-readable-directory"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.args == nil {
				tc.args = []string{wt, "demo"}
			}
			if tc.inside.Stdout == nil && tc.inside.Code == 0 {
				tc.inside = ok("true")
			}
			fx := &guardtest.FakeExec{Answers: map[string]core.Result{
				"git -C " + wt + " rev-parse --is-inside-work-tree":                   tc.inside,
				"git -C " + wt + " rev-parse --path-format=absolute --git-dir":        tc.gitDir,
				"git -C " + wt + " rev-parse --path-format=absolute --git-common-dir": ok(common),
				"git -C " + wt + " symbolic-ref --short -q HEAD":                      tc.branch,
			}}
			reasons := &core.Reasons{}
			child := []string{"FLOW_CHILD=1"}
			env := core.Env{Getenv: func(string) string { return "" }, Exec: fx.Run, Reasons: reasons, Environ: func() []string { return child }}
			var out, errb bytes.Buffer
			rc := checkChangeWorktreeLocation(tc.args, env, &out, &errb)
			if rc != tc.wantRc || !strings.Contains(out.String(), tc.wantOut) {
				t.Fatalf("rc %d, out %q, err %q; want rc %d carrying %q", rc, out.String(), errb.String(), tc.wantRc, tc.wantOut)
			}
			if tc.wantRc == 2 && out.Len() != 0 {
				t.Errorf("exit 2 printed %q on stdout, want nothing", out.String())
			}
			if !slices.Equal(reasons.IDs(), tc.wantReasons) {
				t.Errorf("reasons %q, want %q", reasons.IDs(), tc.wantReasons)
			}
			for _, c := range fx.Calls {
				if !slices.Equal(c.Env, child) {
					t.Errorf("git %q ran under %q, want the child environment %q", c.Args, c.Env, child)
				}
			}
		})
	}
}
