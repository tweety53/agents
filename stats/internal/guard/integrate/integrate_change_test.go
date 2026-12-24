package integrate

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/tweety53/agents/stats/internal/guard/core"
	"github.com/tweety53/agents/stats/internal/guard/gitops"
	"github.com/tweety53/agents/stats/internal/guard/guardtest"
)

func ok(s string) core.Result { return core.Result{Stdout: []byte(s + "\n")} }

// icBin is a PATH directory holding the commands integrate-change resolves
// (git, gh, bash) as empty executables: found, never run.
func icBin(t *testing.T) string {
	t.Helper()
	bin := t.TempDir()
	for _, n := range []string{"git", "gh", "bash"} {
		if err := os.WriteFile(filepath.Join(bin, n), nil, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return bin
}

// icUnit is an ic on fx, its commands resolved over bin, its output in out
// and errb.
func icUnit(t *testing.T, bin string, fx *guardtest.FakeExec) (*ic, *bytes.Buffer, *bytes.Buffer) {
	t.Helper()
	var out, errb bytes.Buffer
	env := core.Env{Getenv: func(k string) string {
		if k == "PATH" {
			return bin
		}
		return ""
	}, Environ: func() []string { return []string{"K=V"} }, Exec: fx.Run, Flow: fx.Flow, Nest: fx.Nest}
	return &ic{env: env, stdout: &out, stderr: &errb, prog: "integrate-change", main: "/m", name: "demo",
		harness: "test", token: "tok", base: "main", childEnv: []string{"K=V"}}, &out, &errb
}

// TestICStopMarksTheLand: a stop inside flow.land leaves land-stopped in the
// canonical worktree's change folder; the retry begins the stage again and
// clears it.
func TestICStopMarksTheLand(t *testing.T) {
	begin := "flow stage begin -C /m -command /flow -stage flow.land -harness test -session-token tok demo"
	fx := &guardtest.FakeExec{Answers: map[string]core.Result{
		begin: {},
		"flow stage end -C /m -command /flow -stage flow.land -outcome stopped -reason STOP: conflict demo": {},
	}}
	c, _, _ := icUnit(t, icBin(t), fx)
	c.canon, c.openStage, c.stopOutcome = t.TempDir(), "flow.land", "stopped"
	marker := filepath.Join(c.canon, ".flow/changes/demo/land-stopped")
	if err := c.stop("conflict", "text"); err == nil || !core.IsFile(marker) {
		t.Fatalf("stop: err %v, want an error and %s", err, marker)
	}
	c.reopenLand()
	if c.openStage != "flow.land" || core.IsFile(marker) {
		t.Errorf("reopened stage %q, marker left %v; want flow.land and no marker", c.openStage, core.IsFile(marker))
	}
}

// TestIntegrateChangeParse: every argument refusal exits 2 with its reason.
func TestIntegrateChangeParse(t *testing.T) {
	m := t.TempDir()
	cases := []struct {
		name   string
		args   []string
		reason string
	}{
		{"usage", []string{"prepare", m}, "usage"},
		{"not a directory", []string{"prepare", m + "/gone", "demo"}, "not-a-directory"},
		{"change name not plain", []string{"prepare", m, "Demo"}, "change-name-not-plain"},
		{"empty pr url", []string{"land", m, "demo", "--pr-url", "/w="}, "bad-pr-url"},
		{"unknown argument", []string{"land", m, "demo", "--bogus"}, "unknown-argument"},
		{"no harness", []string{"prepare", m, "demo"}, "harness-or-token-missing"},
		{"unknown subcommand", []string{"bogus", m, "demo", "--harness", "h", "--session-token", "t"}, "unknown-subcommand"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			reasons := &core.Reasons{}
			env := core.Env{Getenv: func(string) string { return "" }, LookupEnv: func(string) (string, bool) { return "", false },
				Reasons: reasons, Dir: "/"}
			var out, errb bytes.Buffer
			if rc := integrateChange(tc.args, env, &out, &errb); rc != 2 {
				t.Fatalf("rc %d, want 2; stderr %q", rc, errb.String())
			}
			if !slices.Equal(reasons.IDs(), []string{tc.reason}) {
				t.Errorf("reasons %q, want %q", reasons.IDs(), tc.reason)
			}
		})
	}
}

// TestICRunsThroughExec: every child runs through env.Exec with the child
// environment, its stderr passed through; a command not on env's PATH is
// 127 without running.
func TestICRunsThroughExec(t *testing.T) {
	bin := icBin(t)
	fx := &guardtest.FakeExec{Answers: map[string]core.Result{
		bin + "/git -C /w rev-parse HEAD": {Stdout: []byte("abc\n\n"), Stderr: []byte("warn\n")},
	}}
	c, _, errb := icUnit(t, bin, fx)
	if out, ok := c.git("-C", "/w", "rev-parse", "HEAD"); !ok || out != "abc" {
		t.Errorf("git = %q, %v; want abc, true", out, ok)
	}
	if errb.String() != "warn\n" {
		t.Errorf("stderr %q, want git's warn passed through", errb.String())
	}
	if got := fx.Calls[0]; got.Dir != "/" || !slices.Equal(got.Env, []string{"K=V"}) {
		t.Errorf("call dir %q env %q, want / and the child environment", got.Dir, got.Env)
	}
	if _, ok := c.gitQuiet("-C", "/w", "rev-parse", "HEAD"); !ok || errb.String() != "warn\n" {
		t.Errorf("gitQuiet passed stderr through: %q", errb.String())
	}
	c.env.Getenv = func(string) string { return t.TempDir() }
	if _, rc := c.out("/", "gh", "pr", "view"); rc != 127 || len(fx.Calls) != 2 {
		t.Errorf("missing command: rc %d after %d calls, want 127 and no call", rc, len(fx.Calls))
	}
}

// TestICFlowCalls pins the flow verbs' answers: the stage marks warn on a
// failure, flow state set gets the record on stdin, and flow stage completed
// maps 0/1/other to done/not done/unknown.
func TestICFlowCalls(t *testing.T) {
	bin := icBin(t)
	completed := "flow stage completed -C /m -stage flow.self-review demo"
	for _, tc := range []struct {
		code     int
		done, ok bool
	}{{0, true, true}, {1, false, true}, {2, false, false}} {
		fx := &guardtest.FakeExec{Answers: map[string]core.Result{completed: {Code: tc.code}}}
		c, _, _ := icUnit(t, bin, fx)
		if done, ok := c.selfReviewCompleted(); done != tc.done || ok != tc.ok {
			t.Errorf("exit %d: done %v ok %v, want %v %v", tc.code, done, ok, tc.done, tc.ok)
		}
	}
	fx := &guardtest.FakeExec{Answers: map[string]core.Result{}}
	c, _, errb := icUnit(t, bin, fx)
	c.markBegin("flow.land")
	c.markEnd("flow.land", "stopped", "STOP: x")
	for _, want := range []string{"integrate-change: warning: flow stage begin flow.land failed\n", "integrate-change: warning: flow stage end flow.land failed\n"} {
		if !strings.Contains(errb.String(), want) {
			t.Errorf("stderr %q, want %q", errb.String(), want)
		}
	}
	if got := strings.Join(fx.Calls[1].Args, " "); got != "stage end -C /m -command /flow -stage flow.land -outcome stopped -reason STOP: x demo" {
		t.Errorf("stage end args %q", got)
	}
	fx.Answers["flow state get -C /m demo"] = ok(`{"state":"IN_PROGRESS","prUrl":null}`)
	fx.Answers["flow state set -C /m demo"] = core.Result{}
	if !c.writeState("FINISHED", nil, "") {
		t.Fatalf("writeState failed: %s", errb.String())
	}
	last := fx.Calls[len(fx.Calls)-1]
	b := new(bytes.Buffer)
	b.ReadFrom(last.Stdin)
	if !strings.Contains(b.String(), `"state":"FINISHED"`) {
		t.Errorf("state set stdin %q, want the FINISHED record", b.String())
	}
}

// TestICWorkspaceRemoval: cleanup and workspace-remove read the commands from
// HEAD's settings, git running in `/`. cleanup also removes each task
// worktree's workspace and the orphans. Settings that cannot be read are a
// failed removal, never "none declared", and run nothing.
func TestICWorkspaceRemoval(t *testing.T) {
	bin := icBin(t)
	const declared = "workspace_isolation:\n  remove: |\n    drop <id> <id_underscored>\n  orphans: |\n    list\n"
	const skipped = "WORKSPACE: {m} — skipped, no remove command declared\n"
	const removed = "WORKSPACE-REMOVED: {m}\nWORKSPACE-REMOVED: {m}\nWORKSPACE-ORPHAN-REMOVED: o1\n"
	drop := func(id string) string {
		return bin + "/bash -c drop " + id + " " + strings.ReplaceAll(id, "-", "_")
	}
	id, task := gitops.WorkspaceID("demo"), gitops.WorkspaceID("demo-t1")
	for _, tc := range []struct {
		name, file, body, head string
		remove                 core.Result
		// cleanup's and workspace-remove's WORKSPACE lines
		cleanup, one, wantErr string
		failed, runs          bool
	}{
		{name: "declared", file: "project.yaml", body: declared, runs: true, cleanup: removed, one: "WORKSPACE-REMOVED: {m}\n"},
		{name: "HEAD wins", file: "project.yaml", body: "glossary: g.md\n", head: declared, runs: true, cleanup: removed, one: "WORKSPACE-REMOVED: {m}\n", wantErr: ": WARNING: "},
		{name: "the command fails", file: "project.yaml", body: declared, remove: core.Result{Code: 3}, runs: true, failed: true,
			cleanup: "WORKSPACE-REMOVE-FAILED: {m} — exit 3\nWORKSPACE-REMOVE-FAILED: {m} — exit 3\nWORKSPACE-ORPHAN-REMOVED: o1\n", one: "WORKSPACE-REMOVE-FAILED: {m} — exit 3\n"},
		{name: "none declared", file: "project.yaml", body: "glossary: g.md\n", cleanup: skipped, one: skipped},
		{name: "no settings file", cleanup: skipped, one: skipped},
		{name: "invalid", file: "project.yaml", body: declared + "nope: 1\n", failed: true, cleanup: "WORKSPACE-REMOVE-FAILED: {m} — {m}/.flow/project.yaml: line 6: unknown key `nope`\n"},
		{name: "outdated", file: "project.md", body: "## lint\n", failed: true, cleanup: "WORKSPACE-REMOVE-FAILED: {m} — {m}/.flow/project.md is no longer read — merge the base branch to get .flow/project.yaml\n"},
	} {
		if tc.one == "" {
			tc.one = tc.cleanup
		}
		for _, caller := range []string{"cleanup", "workspace-remove"} {
			t.Run(caller+"/"+tc.name, func(t *testing.T) {
				m := t.TempDir()
				if tc.file != "" {
					guardtest.WriteFile(t, m+"/.flow/"+tc.file, tc.body)
				}
				git := bin + "/git -C " + m + " "
				fx := &guardtest.FakeExec{Answers: map[string]core.Result{
					drop(id):              tc.remove,
					drop(task):            tc.remove,
					drop("o1"):            {},
					bin + "/bash -c list": ok("o1"),

					"flow state get -C /m demo": ok(`{"state":"IN_PROGRESS","worktrees":{}}`),
				}}
				if tc.head != "" {
					fx.Answers["git -C "+m+" ls-tree HEAD .flow/project.yaml .flow/project.md"] = ok("100644 blob abc\t.flow/project.yaml")
					fx.Answers["git -C "+m+" cat-file blob abc"] = ok(tc.head)
				}
				c, out, errb := icUnit(t, bin, fx)
				want := tc.cleanup
				if caller == "cleanup" {
					c.main, c.mains = m, []string{m}
					fx.Answers["flow state get -C "+m+" demo"] = fx.Answers["flow state get -C /m demo"]
					fx.Answers["flow state set -C "+m+" demo"] = core.Result{}
					fx.Answers["flow stage completed -C "+m+" -stage flow.self-review demo"] = core.Result{Code: 1}
					fx.Answers[bin+"/git for-each-ref --format=%(refname:short) refs/heads/"] = ok("main\ndemo-t1")
					fx.Answers[git+"rev-parse --git-dir"] = ok(".git")
					fx.Answers[git+"worktree list --porcelain"] = ok("worktree " + m + "\nbranch refs/heads/main")
					fx.Answers[git+"branch -D demo-t1"] = core.Result{}
					fx.Answers[git+"push origin --delete flow/demo"] = core.Result{}
					if err := c.cleanup(); err != nil {
						t.Fatalf("cleanup: %v\nstdout:\n%s\nstderr:\n%s", err, out, errb)
					}
				} else {
					want = tc.one
					fx.Answers[git+"rev-parse --git-dir"] = ok(".git")
					fx.Answers[git+"worktree list --porcelain"] = ok("worktree " + m + "\nbranch refs/heads/main")
					fx.Answers[git+"ls-remote --exit-code --heads origin demo"] = core.Result{Code: 2}
					wantRc := 0
					if tc.failed {
						wantRc = 1
					}
					if rc := workspaceRemove([]string{m, "demo"}, c.env, out, errb); rc != wantRc {
						t.Errorf("rc %d, want %d", rc, wantRc)
					}
				}
				got := ""
				for l := range strings.Lines(out.String()) {
					if strings.HasPrefix(l, "WORKSPACE") {
						got += l
					}
				}
				if want = strings.ReplaceAll(want, "{m}", m); got != want {
					t.Errorf("stdout %q: workspace lines %q, want %q", out, got, want)
				}
				if warned := strings.Contains(errb.String(), ": WARNING: "); warned != (tc.wantErr != "") {
					t.Errorf("stderr %q, want warning %q", errb, tc.wantErr)
				}
				ran := false
				var dropped, wantDropped []string
				for _, call := range fx.Calls {
					if cmd := call.Args[len(call.Args)-1]; call.Name == bin+"/bash" && strings.HasPrefix(cmd, "drop ") {
						dropped = append(dropped, strings.Fields(cmd)[1])
					}
					if (slices.Contains(call.Args, "ls-tree") || slices.Contains(call.Args, "cat-file")) && call.Dir != "/" {
						t.Errorf("%v ran in %q, want /", call.Args, call.Dir)
					}
					ran = ran || call.Name == bin+"/bash"
				}
				if ran != tc.runs {
					t.Errorf("a command ran: %v, want %v", ran, tc.runs)
				}
				if tc.runs {
					wantDropped = []string{id}
					if caller == "cleanup" {
						wantDropped = []string{id, task, "o1"}
					}
				}
				if !slices.Equal(dropped, wantDropped) {
					t.Errorf("removed workspaces %q, want %q", dropped, wantDropped)
				}
			})
		}
	}
}

// TestICRebaseLint: run-verify-list's exit decides the rebase lint.
func TestICRebaseLint(t *testing.T) {
	bin := icBin(t)
	for _, tc := range []struct {
		rc    int
		want  string
		stops bool
	}{
		{0, "REBASE-LINT-PASSED: /w", false},
		{3, "REBASE-LINT-NONE: /w", false},
		{1, "report\nboom\n", true},
	} {
		fx := &guardtest.FakeExec{Answers: map[string]core.Result{
			"flow-guard prepare-workspace /w":    {},
			"flow-guard run-verify-list /w lint": {Stdout: []byte("report\n"), Stderr: []byte("boom\n"), Code: tc.rc},
		}}
		c, out, _ := icUnit(t, bin, fx)
		if err := c.rebaseLint("/w", ""); (err != nil) != tc.stops || !strings.Contains(out.String(), tc.want) {
			t.Errorf("exit %d: err %v, stdout %q; want stop %v with %q", tc.rc, err, out.String(), tc.stops, tc.want)
		}
	}
}

// TestICRebaseLintWorkspace: run-verify-list gets the variables
// prepare-workspace prints over the caller's own, and a failed prepare stops
// before any lint runs.
func TestICRebaseLintWorkspace(t *testing.T) {
	bin := icBin(t)
	fx := &guardtest.FakeExec{Answers: map[string]core.Result{
		"flow-guard prepare-workspace /w":    ok("WORKSPACE_ID=w-1\nK=W"),
		"flow-guard run-verify-list /w lint": {},
	}}
	c, _, _ := icUnit(t, bin, fx)
	var lintEnv core.Env
	c.env.Nest = func(name string, fn core.Func, args []string, env core.Env, stdout, stderr io.Writer) int {
		if name == "run-verify-list" {
			lintEnv = env
		}
		return fx.Nest(name, fn, args, env, stdout, stderr)
	}
	if err := c.rebaseLint("/w", ""); err != nil {
		t.Fatal(err)
	}
	if id, vars := lintEnv.Getenv("WORKSPACE_ID"), core.ChildEnv(lintEnv); id != "w-1" || !slices.Equal(vars, []string{"K=V", "WORKSPACE_ID=w-1", "K=W"}) {
		t.Errorf("WORKSPACE_ID %q, environment %q; want prepare-workspace's variables last", id, vars)
	}

	fx.Calls = nil
	fx.Answers["flow-guard prepare-workspace /w"] = core.Result{Stdout: []byte("ISOLATION-INVALID\n"), Code: 1}
	c, out, _ := icUnit(t, bin, fx)
	if err := c.rebaseLint("/w", ""); err == nil || !strings.Contains(out.String(), "ISOLATION-INVALID") || !strings.Contains(out.String(), "STOP: rebase-lint") {
		t.Errorf("failed prepare: err %v, stdout %q; want a rebase-lint stop", err, out.String())
	}
	for _, call := range fx.Calls {
		if slices.Contains(call.Args, "run-verify-list") {
			t.Error("lint ran after a failed prepare")
		}
	}
}

// TestICFlowFailuresStop: a store that cannot say whether the self-review ran
// removes nothing, and a record write that fails stops the landing.
func TestICFlowFailuresStop(t *testing.T) {
	wt := t.TempDir()
	guardtest.WriteFile(t, wt+"/.flow/changes/demo/tasks.md", "# Tasks\n")
	bin := icBin(t)
	git := bin + "/git -C " + wt + " "
	for _, tc := range []struct {
		name         string
		run          func(*ic) error
		over         map[string]core.Result
		reason, last string
		wantRc       int
	}{
		{"stage completed exit 2", (*ic).cleanup, map[string]core.Result{"flow stage completed -C /m -stage flow.self-review demo": {Code: 2}},
			"self-review-state-unknown", "stage completed", 2},
		{"state set fails", (*ic).land, map[string]core.Result{"flow state set -C /m demo": {Code: 1}},
			"state-write-failed", "stage end", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fx := &guardtest.FakeExec{Answers: map[string]core.Result{
				"flow state get -C /m demo":                         ok(`{"state":"IN_PROGRESS","worktrees":{"` + wt + `":"abc"}}`),
				git + "rev-parse --verify abc^{commit}":             ok("abc"),
				git + "rev-parse HEAD":                              ok("abc"),
				git + "status --porcelain --untracked-files=normal": ok(""),
			}}
			for k, v := range tc.over {
				fx.Answers[k] = v
			}
			c, out, errb := icUnit(t, bin, fx)
			c.route, c.stopOutcome, c.env.Reasons = "manual", "stopped", &core.Reasons{}
			if rc := core.ExitCodeOf(tc.run(c)); rc != tc.wantRc || !slices.Equal(c.env.Reasons.IDs(), []string{tc.reason}) {
				t.Fatalf("rc %d, reasons %q; want %d, %s\nstdout:\n%s\nstderr:\n%s", rc, c.env.Reasons.IDs(), tc.wantRc, tc.reason, out, errb)
			}
			if got := strings.Join(fx.Calls[len(fx.Calls)-1].Args, " "); !strings.HasPrefix(got, tc.last) {
				t.Errorf("last call %q, want %s: nothing runs after the failure", got, tc.last)
			}
		})
	}
}

// TestICCleanupNeedsACompletedPass: once flow.self-review completed, cleanup
// goes on when any attempt of the pass completed, and stops when none did.
func TestICCleanupNeedsACompletedPass(t *testing.T) {
	wt := t.TempDir()
	guardtest.WriteFile(t, wt+"/.flow/changes/demo/tasks.md", "# Tasks\n")
	bin := icBin(t)
	for _, tc := range []struct {
		name, rows string
		stops      bool
	}{
		{"attempt 1 completed, 2 aborted", `[{"kind":"self-review","attempt":1,"outcome":"completed"},{"kind":"self-review","attempt":2,"outcome":"aborted"}]`, false},
		{"attempt 1 aborted, 2 completed", `[{"kind":"self-review","attempt":1,"outcome":"aborted"},{"kind":"self-review","attempt":2,"outcome":"completed"}]`, false},
		{"none completed", `[{"kind":"self-review","attempt":1,"outcome":"aborted"},{"kind":"task","attempt":1,"outcome":"completed"}]`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fx := &guardtest.FakeExec{Answers: map[string]core.Result{
				"flow state get -C /m demo":                               ok(`{"state":"IN_PROGRESS","worktrees":{"` + wt + `":"abc"}}`),
				"flow stage completed -C /m -stage flow.self-review demo": {},
				"flow record dispatches -change demo -C /m":               ok(tc.rows),
			}}
			c, out, errb := icUnit(t, bin, fx)
			c.env.Reasons = &core.Reasons{}
			_ = c.cleanup() // past the check it stops on what this fake leaves out
			began := slices.ContainsFunc(fx.Calls, func(call core.Call) bool {
				return strings.Contains(strings.Join(call.Args, " "), "-stage flow.cleanup")
			})
			if stopped := slices.Contains(c.env.Reasons.IDs(), "self-review-pass-missing"); stopped != tc.stops || began == tc.stops {
				t.Fatalf("stopped %v, cleanup began %v; want stopped %v\nstdout:\n%s\nstderr:\n%s", stopped, began, tc.stops, out, errb)
			}
		})
	}
}

// TestICLandNeedsARoute: land without --route stops naming no route, an
// unknown one stops with the accepted values, and neither runs a git push.
// Both end flow.land, for the next land to reopen. commit's NEXT asks for the
// route and names none.
func TestICLandNeedsARoute(t *testing.T) {
	accepted := []string{"merge and push", "pull request", "manual"}
	bin := icBin(t)
	for _, tc := range []struct {
		name, route, reason string
		lists               bool
	}{
		{"no route", "", "landing-route-not-given", false},
		{"unknown route", "merge it", "landing-route-unknown", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wt := t.TempDir()
			guardtest.WriteFile(t, wt+"/.flow/changes/demo/tasks.md", "# Tasks\n")
			fx := &guardtest.FakeExec{Answers: map[string]core.Result{
				"flow state get -C /m demo": ok(`{"state":"IN_PROGRESS","worktrees":{"` + wt + `":"abc"}}`),
				"flow stage end -C /m -command /flow -stage flow.land -outcome stopped -reason STOP: landing-route demo": {},
			}}
			c, out, _ := icUnit(t, bin, fx)
			c.route, c.stopOutcome, c.env.Reasons = tc.route, "stopped", &core.Reasons{}
			if rc := core.ExitCodeOf(c.land()); rc != 1 || !slices.Equal(c.env.Reasons.IDs(), []string{tc.reason}) {
				t.Fatalf("rc %d, reasons %q; want 1, %s", rc, c.env.Reasons.IDs(), tc.reason)
			}
			for _, r := range accepted {
				if strings.Contains(out.String(), r) != tc.lists {
					t.Errorf("stdout %q: names %q %v, want %v", out, r, !tc.lists, tc.lists)
				}
			}
			if !core.IsFile(wt + "/.flow/changes/demo/land-stopped") {
				t.Error("no land-stopped marker")
			}
			for _, call := range fx.Calls {
				if slices.Contains(call.Args, "push") {
					t.Errorf("%v ran without a route", call.Args)
				}
			}
		})
	}
	t.Run("commit's next step", func(t *testing.T) {
		wt := t.TempDir()
		guardtest.WriteFile(t, wt+"/.flow/changes/demo/tasks.md", "# Tasks\n")
		git := bin + "/git -C " + wt + " "
		fx := &guardtest.FakeExec{Answers: map[string]core.Result{
			"flow state get -C /m demo":                         ok(`{"state":"IN_PROGRESS","worktrees":{"` + wt + `":"abc"}}`),
			git + "rev-parse --verify abc^{commit}":             ok("abc"),
			git + "rev-parse HEAD":                              ok("abc"),
			git + "status --porcelain --untracked-files=normal": ok(""),
		}}
		c, out, _ := icUnit(t, bin, fx)
		if err := c.commit(); err != nil {
			t.Fatal(err)
		}
		if want := `NEXT: flow-guard integrate-change land /m demo --route "<the route the operator named in this session>" --harness test --session-token tok`; !strings.Contains(out.String(), want) {
			t.Errorf("stdout %q, want %q", out, want)
		}
		for _, r := range accepted {
			if strings.Contains(out.String(), r) {
				t.Errorf("stdout %q names route %q", out, r)
			}
		}
	})
}

// TestICGitHub: gh pr create answers its last output line, stderr folded
// in; a missing gh reads as bash's "command not found"; gh pr view answers
// the URL.
func TestICGitHub(t *testing.T) {
	bin := icBin(t)
	fx := &guardtest.FakeExec{Answers: map[string]core.Result{
		bin + "/git -C /w branch --show-current":                  ok("flow/demo"),
		bin + "/gh pr create --fill --base main --head flow/demo": {Stdout: []byte("https://forge.invalid/1\n"), Stderr: []byte("warn\n"), Code: 0},
		bin + "/gh pr view flow/demo --json url -q .url":          ok(" https://forge.invalid/1 "),
	}}
	c, _, _ := icUnit(t, bin, fx)
	if last, ok := c.ghPRCreate("/w"); !ok || last != "warn" {
		t.Errorf("ghPRCreate = %q, %v; want the folded last line warn, true", last, ok)
	}
	if call := fx.Calls[len(fx.Calls)-1]; call.Name != bin+"/gh" || call.Dir != "/w" {
		t.Errorf("gh pr create ran %q in %q, want gh in the worktree /w", call.Name, call.Dir)
	}
	if url, ok := c.ghPRView("/w"); !ok || url != "https://forge.invalid/1" {
		t.Errorf("ghPRView = %q, %v", url, ok)
	}
	if err := os.Remove(bin + "/gh"); err != nil {
		t.Fatal(err)
	}
	if last, ok := c.ghPRCreate("/w"); ok || last != "gh: command not found" {
		t.Errorf("no gh: %q, %v", last, ok)
	}
}

// TestRecordLandBase: the pre-push merge base is recorded once; a re-land
// keeps the first base.
func TestRecordLandBase(t *testing.T) {
	bin := icBin(t)
	get := bin + "/git -C /w config --get branch.flow/demo.flowLandBase"
	set := bin + "/git -C /w config branch.flow/demo.flowLandBase mb1"
	for _, tc := range []struct {
		name    string
		have    core.Result
		wantSet bool
	}{{"first land records", core.Result{Code: 1}, true}, {"re-land keeps", ok("first"), false}} {
		t.Run(tc.name, func(t *testing.T) {
			fx := &guardtest.FakeExec{Answers: map[string]core.Result{
				bin + "/git -C /w branch --show-current": ok("flow/demo"),
				get:                                      tc.have,
				bin + "/git -C /w merge-base HEAD origin/main": ok("mb1"),
				set: {},
			}}
			c, _, _ := icUnit(t, bin, fx)
			c.recordLandBase("/w")
			did := slices.ContainsFunc(fx.Calls, func(k core.Call) bool { return strings.HasSuffix(strings.Join(k.Args, " "), "flowLandBase mb1") })
			if did != tc.wantSet {
				t.Errorf("set %v, want %v", did, tc.wantSet)
			}
		})
	}
}

// TestRebaseOntoBase: a rebase or merge in progress is a conflict (rc 1),
// even on a re-run; an ancestor base is CLEAN; a clean rebase answers the
// onto commit; a conflicting one leaves a rebase in progress (rc 1); one
// git refuses to start is rc 2.
func TestRebaseOntoBase(t *testing.T) {
	bin := icBin(t)
	cases := []struct {
		name      string
		midBefore bool
		ancestor  int
		rebase    int
		midAfter  bool
		wantRc    int
		wantOnto  string
	}{
		{name: "in progress", midBefore: true, wantRc: 1},
		{name: "already on base", ancestor: 0, wantRc: 0},
		{name: "rebased", ancestor: 1, rebase: 0, wantRc: 0, wantOnto: "abc"},
		{name: "conflict", ancestor: 1, rebase: 1, midAfter: true, wantRc: 1},
		{name: "refused", ancestor: 1, rebase: 1, wantRc: 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gd := t.TempDir()
			fx := &guardtest.FakeExec{Answers: map[string]core.Result{
				bin + "/git -C /w merge-base --is-ancestor origin/main HEAD": {Code: tc.ancestor},
				bin + "/git -C /w rev-parse --verify origin/main^{commit}":   ok("abc"),
				bin + "/git -C /w rebase abc":                                {Code: tc.rebase},
			}}
			for _, n := range []string{"rebase-merge", "rebase-apply", "MERGE_HEAD", "CHERRY_PICK_HEAD"} {
				fx.Answers[bin+"/git -C /w rev-parse --path-format=absolute --git-path "+n] = ok(gd + "/" + n)
			}
			if tc.midBefore {
				guardtest.Mkdir(t, gd+"/rebase-merge")
			}
			c, _, _ := icUnit(t, bin, fx)
			c.env.Exec = func(k core.Call) core.Result {
				r := fx.Run(k)
				if tc.midAfter && slices.Contains(k.Args, "rebase") {
					guardtest.Mkdir(t, gd+"/rebase-apply")
				}
				return r
			}
			if onto, rc := c.rebaseOntoBase("/w", "main"); rc != tc.wantRc || onto != tc.wantOnto {
				t.Errorf("onto %q rc %d, want %q %d", onto, rc, tc.wantOnto, tc.wantRc)
			}
		})
	}
}

// TestFindCanonical: integrate-change reads the change's plan from a
// worktree's disk only.
func TestFindCanonical(t *testing.T) {
	wt := t.TempDir()
	c := &ic{wt: []string{wt + "/gone", wt}, name: "demo"}
	if c.findCanonical() {
		t.Fatalf("found %q with no plan on disk", c.canon)
	}
	guardtest.WriteFile(t, wt+"/.flow/changes/demo/tasks.md", "# Tasks\n")
	if !c.findCanonical() || c.canon != wt || c.spec != ".flow" {
		t.Fatalf("canon %q spec %q, want %q .flow", c.canon, c.spec, wt)
	}
}

// TestMainCheckoutDrift: the findings a status and branch read name, and
// every inability as an error rather than a verdict.
func TestMainCheckoutDrift(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	git := "git -C " + root + " "
	cases := []struct {
		name    string
		path    string
		over    map[string]core.Result
		want    string
		wantErr string
	}{
		{name: "clean", want: "DRIFT-CLEAN: " + root + " — main\n"},
		{name: "off branch and dirty", over: map[string]core.Result{git + "branch --show-current": ok("feat"), git + "status --porcelain --untracked-files=normal": ok(" M a\n?? b")},
			want: "DRIFT-BRANCH: " + root + " — on feat, not main\nDRIFT-DIRTY: " + root + " — 2 entries\n"},
		{name: "detached", over: map[string]core.Result{git + "branch --show-current": ok("")}, want: "on (detached HEAD), not main"},
		{name: "not a directory", path: root + "/gone", wantErr: "is not a directory"},
		{name: "not a repository", over: map[string]core.Result{git + "rev-parse --git-dir": {Code: 128}}, wantErr: "is not a git repository"},
		{name: "no origin/HEAD", over: map[string]core.Result{git + "symbolic-ref --quiet refs/remotes/origin/HEAD": {Code: 1}}, wantErr: "no resolvable refs/remotes/origin/HEAD"},
		{name: "dangling origin/HEAD", over: map[string]core.Result{git + "rev-parse --verify --quiet refs/remotes/origin/main^{commit}": {Code: 1}}, wantErr: "dangles"},
		{name: "status fails", over: map[string]core.Result{git + "status --porcelain --untracked-files=normal": {Code: 128}}, wantErr: "cannot read the status"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fx := &guardtest.FakeExec{Answers: map[string]core.Result{
				git + "rev-parse --git-dir":                                          ok(".git"),
				git + "symbolic-ref --quiet refs/remotes/origin/HEAD":                ok("refs/remotes/origin/main"),
				git + "rev-parse --verify --quiet refs/remotes/origin/main^{commit}": ok("abc"),
				git + "branch --show-current":                                        ok("main"),
				git + "status --porcelain --untracked-files=normal":                  ok(""),
			}}
			for k, v := range tc.over {
				fx.Answers[k] = v
			}
			if tc.path == "" {
				tc.path = root
			}
			d, err := MainCheckoutDrift(core.Env{Getenv: func(string) string { return "" }, Exec: fx.Run}, tc.path)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err %v, want %q", err, tc.wantErr)
				}
				return
			}
			var b bytes.Buffer
			d.Print(&b)
			if err != nil || !strings.Contains(b.String(), tc.want) {
				t.Fatalf("err %v, printed %q, want %q", err, b.String(), tc.want)
			}
		})
	}
}

// TestWorkspaceRemoveRefuses: every check runs before anything is removed —
// a dirty or unlanded worktree is REFUSED at exit 1, an unreadable repository
// is exit 2, and no removing git command runs.
func TestWorkspaceRemoveRefuses(t *testing.T) {
	repo, wt := t.TempDir(), t.TempDir()
	git := "git -C " + repo + " "
	list := "worktree " + repo + "\nHEAD abc\nbranch refs/heads/main\n\nworktree " + wt + "\nHEAD def\nbranch refs/heads/demo"
	cases := []struct {
		name       string
		args       []string
		over       map[string]core.Result
		wantRc     int
		wantOut    string
		wantReason string
	}{
		{name: "dirty", over: map[string]core.Result{"git -C " + wt + " status --porcelain --untracked-files=all": ok("?? x")},
			wantRc: 1, wantOut: "REFUSED: " + wt + " — uncommitted or untracked changes: ?? x", wantReason: "dirty-worktree"},
		{name: "status unreadable", over: map[string]core.Result{"git -C " + wt + " status --porcelain --untracked-files=all": {Code: 128}},
			wantRc: 1, wantOut: "git status failed", wantReason: "status-unreadable"},
		{name: "not landed", over: map[string]core.Result{"git -C " + wt + " merge-base --is-ancestor HEAD origin/main": {Code: 1}},
			wantRc: 1, wantOut: "REFUSED: demo — not an ancestor of origin/main", wantReason: "not-landed"},
		{name: "no base", over: map[string]core.Result{git + "config --get branch.demo.flowBase": {Code: 1}, git + "symbolic-ref --quiet --short refs/remotes/origin/HEAD": {Code: 1}},
			wantRc: 1, wantOut: "not an ancestor of origin/", wantReason: "not-landed"},
		{name: "not a repository", over: map[string]core.Result{git + "rev-parse --git-dir": {Code: 128}}, wantRc: 2, wantReason: "not-a-git-repository"},
		{name: "worktrees unlisted", over: map[string]core.Result{git + "worktree list --porcelain": {Code: 128}}, wantRc: 2, wantReason: "cannot-list-the-worktrees"},
		{name: "bad change name", args: []string{repo, "../x"}, wantRc: 2, wantReason: "bad-change-name"},
		{name: "usage", args: []string{repo}, wantRc: 2, wantReason: "usage"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fx := &guardtest.FakeExec{Answers: map[string]core.Result{
				git + "rev-parse --git-dir":                                   ok(".git"),
				git + "worktree list --porcelain":                             ok(list),
				git + "show-ref --verify --quiet refs/heads/demo":             {},
				git + "config --get branch.demo.flowBase":                     ok("main"),
				"git -C " + wt + " status --porcelain --untracked-files=all":  ok(""),
				"git -C " + wt + " merge-base --is-ancestor HEAD origin/main": {},
			}}
			for k, v := range tc.over {
				fx.Answers[k] = v
			}
			if tc.args == nil {
				tc.args = []string{repo, "demo"}
			}
			reasons := &core.Reasons{}
			env := core.Env{Getenv: func(string) string { return "" }, Exec: fx.Run, Reasons: reasons}
			var out, errb bytes.Buffer
			rc := workspaceRemove(tc.args, env, &out, &errb)
			if rc != tc.wantRc || !strings.Contains(out.String(), tc.wantOut) {
				t.Fatalf("rc %d, out %q, err %q; want rc %d carrying %q", rc, out.String(), errb.String(), tc.wantRc, tc.wantOut)
			}
			if !slices.Equal(reasons.IDs(), []string{tc.wantReason}) {
				t.Errorf("reasons %q, want %q", reasons.IDs(), tc.wantReason)
			}
			for _, k := range fx.Calls {
				if a := strings.Join(k.Args, " "); strings.Contains(a, "worktree remove") || strings.Contains(a, "branch -D") || strings.Contains(a, "--delete") {
					t.Errorf("a refusal ran %q", a)
				}
			}
		})
	}
}
