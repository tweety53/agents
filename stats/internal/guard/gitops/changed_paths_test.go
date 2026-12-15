package gitops

import (
	"bytes"
	"strings"
	"testing"

	"github.com/tweety53/agents/stats/internal/guard/core"
	"github.com/tweety53/agents/stats/internal/guard/guardtest"
)

func TestChangedPaths(t *testing.T) {
	ok := func(out string) core.Result { return core.Result{Stdout: []byte(out)} }
	fail := core.Result{Code: 1}
	answers := func(diff, untracked string) map[string]core.Result {
		return map[string]core.Result{
			"git -C /r symbolic-ref --short HEAD":                     ok("feat\n"),
			"git -C /r config --get branch.feat.flowBase":             ok("main\n"),
			"git -C /r merge-base HEAD main":                          ok("abc\n"),
			"git -C /r diff --name-only --no-renames abc":             ok(diff),
			"git -C /r ls-files --others --exclude-standard":          ok(untracked),
			"git -C /r symbolic-ref --short refs/remotes/origin/HEAD": ok("origin/main\n"),
			"npm test": {Stdout: []byte("tests ran\n"), Code: 3},
		}
	}
	with := func(m map[string]core.Result, kv ...any) map[string]core.Result {
		for i := 0; i < len(kv); i += 2 {
			m[kv[i].(string)] = kv[i+1].(core.Result)
		}
		return m
	}
	noBase := "git -C /r config --get branch.feat.flowBase"
	globs := []string{"/r", "stats/web/**", "stats/internal/api/**"}
	gate := append(append([]string{}, globs...), "--", "npm", "test")

	for _, tc := range []struct {
		name     string
		args     []string
		answers  map[string]core.Result
		full     string
		panicGit bool
		wantRc   int
		wantWarn bool
		wantReas string
		wantRan  bool // the gated command ran
	}{
		{name: "committed or uncommitted match", args: globs, answers: answers("stats/web/src/a.ts\n", ""), wantRc: 0},
		{name: "untracked match", args: globs, answers: answers("", "stats/internal/api/new.go\n"), wantRc: 0},
		// --no-renames lists a move out of stats/web at its source too.
		{name: "rename source matches", args: globs, answers: answers("stats/format.ts\nstats/web/src/format.ts\n", ""), wantRc: 0},
		{name: "no match skips", args: globs, answers: answers("README.md\n", "docs/x.md\n"), wantRc: 1, wantReas: "changed-paths-no-match"},
		{name: "full run", args: globs, answers: answers("README.md\n", ""), full: "1", wantRc: 0},
		{name: "missing base", args: globs, answers: with(answers("", ""), noBase, fail), wantRc: 0, wantWarn: true},
		{name: "origin/HEAD fallback resolves the base", args: globs,
			answers: with(answers("", ""), noBase, fail, "git -C /r merge-base HEAD origin/main", ok("abc\n"), "git -C /r diff --name-only --no-renames abc", ok("README.md\n")),
			wantRc:  1, wantReas: "changed-paths-no-match"},
		{name: "request branch inherits the session's base", args: globs,
			answers: with(answers("", ""), "git -C /r symbolic-ref --short HEAD", ok("feat-r1\n"), "git -C /r diff --name-only --no-renames abc", ok("README.md\n")),
			wantRc:  1, wantReas: "changed-paths-no-match"},
		{name: "missing base and origin head", args: globs, answers: with(answers("", ""), noBase, fail, "git -C /r symbolic-ref --short refs/remotes/origin/HEAD", fail), wantRc: 0, wantWarn: true},
		{name: "git diff error", args: globs, answers: with(answers("", ""), "git -C /r diff --name-only --no-renames abc", core.Result{Code: 128}), wantRc: 0, wantWarn: true},
		{name: "git ls-files error", args: globs, answers: with(answers("README.md\n", ""), "git -C /r ls-files --others --exclude-standard", core.Result{Code: 128}), wantRc: 0, wantWarn: true},
		{name: "usage", args: []string{"/r"}, answers: answers("", ""), wantRc: 2, wantWarn: true, wantReas: "usage"},
		{name: "gate: no match skips the command", args: gate, answers: answers("README.md\n", ""), wantRc: 0, wantReas: "changed-paths-no-match"},
		{name: "gate: a match runs it, exiting with its code", args: gate, answers: answers("stats/web/a.ts\n", ""), wantRc: 3, wantRan: true},
		{name: "gate: a git error runs it", args: gate, answers: with(answers("", ""), "git -C /r diff --name-only --no-renames abc", core.Result{Code: 128}), wantRc: 3, wantWarn: true, wantRan: true},
		{name: "gate: a usage error runs it", args: []string{"/r", "--", "npm", "test"}, answers: answers("", ""), wantRc: 3, wantWarn: true, wantReas: "usage", wantRan: true},
		{name: "gate: a panic runs it", args: gate, answers: answers("README.md\n", ""), panicGit: true, wantRc: 3, wantWarn: true, wantRan: true},
		{name: "gate: no command is usage", args: append(append([]string{}, globs...), "--"), answers: answers("", ""), wantRc: 2, wantWarn: true, wantReas: "usage"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fx := &guardtest.FakeExec{Answers: tc.answers}
			reasons := &core.Reasons{}
			env := core.Env{
				Getenv:  func(k string) string { return map[string]string{"FLOW_VERIFY_FULL": tc.full}[k] },
				Exec:    fx.Run,
				Reasons: reasons,
			}
			if tc.panicGit {
				env.Exec = func(c core.Call) core.Result {
					if c.Name == "git" {
						panic("boom")
					}
					return fx.Run(c)
				}
			}
			var o, e bytes.Buffer
			rc := changedPaths(tc.args, env, &o, &e)
			if rc != tc.wantRc {
				t.Fatalf("rc = %d, want %d (stderr %q)", rc, tc.wantRc, e.String())
			}
			if (e.Len() > 0) != tc.wantWarn {
				t.Fatalf("stderr = %q, want warning %v", e.String(), tc.wantWarn)
			}
			if got := strings.Join(reasons.IDs(), ","); got != tc.wantReas {
				t.Fatalf("reasons = %q, want %q", got, tc.wantReas)
			}
			if ran := o.String() == "tests ran\n"; ran != tc.wantRan {
				t.Fatalf("stdout = %q, want the command run %v", o.String(), tc.wantRan)
			}
		})
	}
}
