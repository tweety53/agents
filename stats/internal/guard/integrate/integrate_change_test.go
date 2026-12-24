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

// TestICWorkspaceRemoval: cleanup and a request's TaskClean read the commands from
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
	id, task, request := gitops.WorkspaceID("demo"), gitops.WorkspaceID("demo-t1"), gitops.WorkspaceID("demo-r1")
	for _, tc := range []struct {
		name, file, body, head string
		remove                 core.Result
		// cleanup's and TaskClean's WORKSPACE lines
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
		for _, caller := range []string{"cleanup", "clean"} {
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
					fx.Answers[git+"rev-parse --show-toplevel"] = ok(m)
					fx.Answers[git+"worktree list --porcelain"] = ok("worktree " + m + "\nbranch refs/heads/main")
					fx.Answers[git+"ls-remote --exit-code --heads origin refs/heads/demo-r1"] = core.Result{Code: 2}
					fx.Answers[drop(request)] = tc.remove
					wantRc := 0
					if tc.failed {
						wantRc = 1
					}
					if rc := TaskClean(c.env, m, "demo", "r1", out, errb); rc != wantRc {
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
					wantDropped = []string{request}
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

// TestICPrepareEndsOpenDispatches: prepare ends every open row before the
// unfinished-work gate can stop it, by the report its agent delivered under the
// row's key and aborted without one, leaves a closed one alone, and prints a row
// it cannot end without stopping the rest.
func TestICPrepareEndsOpenDispatches(t *testing.T) {
	m, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	wt := t.TempDir()
	guardtest.WriteFile(t, wt+"/.flow/changes/demo/tasks.md", "# Tasks\n- [ ] 1\n")
	bin := icBin(t)
	git := bin + "/git -C " + m + " "
	root, sha := t.TempDir(), strings.Repeat("a", 40)
	t.Setenv("FLOW_TRANSCRIPTS_DIR", root)
	const (
		told     = `{"type":"user","message":{"content":"<system-reminder>\nYour final report is delivered through SubagentHandback"}}`
		toolCall = `{"type":"assistant","message":{"stop_reason":"tool_use","content":[{"type":"text","text":"status: DONE"},{"type":"tool_use","name":"Bash"}]}}`
		apiError = `{"type":"assistant","message":{"stop_reason":"stop_sequence","content":[{"type":"text","text":"API Error"}]}}`
	)
	handback := func(status string) string {
		return `{"type":"assistant","message":{"stop_reason":"tool_use","content":[{"type":"tool_use","name":"SubagentHandback","input":{"message":"status: ` + status + `\ncommit: ` + sha + `"}}]}}`
	}
	text := `{"type":"assistant","message":{"stop_reason":"end_turn","content":[{"type":"text","text":"Critical: 0"}]}}`
	for id, tr := range map[string][]string{
		"handback": {"task-4", told, handback("DONE"), text},
		"text":     {"task-5", text, toolCall},
		"blocked":  {"task-6", told, handback("BLOCKED"), text},
		"died":     {"task-7", toolCall, apiError},
		"owing":    {"task-8", told, text},
		"reused":   {"task-10", told, handback("DONE"), `{"type":"user","message":{"content":"Key: task-9"}}`, text},
	} {
		guardtest.WriteFile(t, root+"/p/s/subagents/agent-"+id+".jsonl",
			`{"type":"user","message":{"content":"Key: `+tr[0]+`"}}`+"\n"+strings.Join(tr[1:], "\n")+"\n")
	}
	end := "flow record dispatch end -C " + wt + " -change demo -outcome aborted -key "
	completed := "flow record dispatch end -C " + wt + " -change demo -outcome completed -key "
	fx := &guardtest.FakeExec{Answers: map[string]core.Result{
		git + "rev-parse --git-dir":                                                  ok(".git"),
		git + "symbolic-ref --quiet refs/remotes/origin/HEAD":                        ok("refs/remotes/origin/main"),
		git + "rev-parse --verify --quiet refs/remotes/origin/main^{commit}":         ok("abc"),
		git + "branch --show-current":                                                ok("main"),
		git + "status --porcelain --untracked-files=normal":                          ok(""),
		bin + "/git -C " + wt + " rev-parse --git-dir":                               ok(".git"),
		bin + "/git -C " + wt + " rev-parse --verify --end-of-options HEAD^{commit}": ok("abc"),
		bin + "/git -C " + wt + " rev-parse --verify --end-of-options abc^{commit}":  ok("abc"),
		"flow state get -C " + m + " demo":                                           ok(`{"state":"IN_PROGRESS","worktrees":{"` + wt + `":"abc"}}`),
		"flow record dispatches -change demo -C " + wt: ok(`[{"key":"task-1","sessionToken":"a"},` +
			`{"key":"task-2","sessionToken":"b","endedAt":"2026-01-01T00:00:00Z"},` +
			`{"key":"task-3","sessionToken":"c","request":2},` +
			`{"key":"task-4","sessionToken":"c","sessionId":"s","agentId":"handback"},` +
			`{"key":"task-5","sessionToken":"c","sessionId":"resumed","agentId":"text"},` +
			`{"key":"task-6","sessionToken":"c","sessionId":"s","agentId":"blocked"},` +
			`{"key":"task-7","sessionToken":"c","sessionId":"s","agentId":"died"},` +
			`{"key":"task-8","sessionToken":"c","sessionId":"s","agentId":"owing"},` +
			`{"key":"task-9","sessionToken":"c","sessionId":"s","agentId":"reused"},` +
			`{"key":"task-10","sessionToken":"c","sessionId":"s","agentId":"reused"}]`),
		end + "task-1 -session-token a":                                         {Code: 1},
		end + "task-3 -session-token c -request 2":                              {},
		completed + "task-4 -session-token c -agent-id handback -commit " + sha: {},
		completed + "task-5 -session-token c -agent-id text":                    {},
		end + "task-6 -session-token c -agent-id blocked -commit " + sha:        {},
		end + "task-7 -session-token c":                                         {},
		end + "task-8 -session-token c":                                         {},
		completed + "task-10 -session-token c -agent-id reused -commit " + sha:  {},
		end + "task-9 -session-token c":                                         {},
		"flow record findings -change demo -C " + wt:                            ok("[]"),
		"flow-guard resolve-base-branch " + wt:                                  ok("main"),
	}}
	c, out, errb := icUnit(t, bin, fx)
	c.main, c.bases, c.env.Reasons = m, map[int]string{}, &core.Reasons{}
	err = c.prepare()
	want := "DISPATCH-OPEN: task-1 — could not be ended\nDISPATCH-ABORTED: task-3\n" +
		"DISPATCH-COMPLETED: task-4\nDISPATCH-COMPLETED: task-5\nDISPATCH-ABORTED: task-6\nDISPATCH-ABORTED: task-7\n" +
		"DISPATCH-ABORTED: task-8\nDISPATCH-ABORTED: task-9\nDISPATCH-COMPLETED: task-10\nOUTSTANDING: "
	if err == nil || !strings.Contains(out.String(), want) || strings.Contains(out.String(), "task-2") {
		t.Fatalf("err %v; want a stop after %q\nstdout:\n%s\nstderr:\n%s\ncalls %v", err, want, out, errb, fx.Calls)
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
		bin + "/gh pr create --fill --base main --head flow/demo":                           {Stdout: []byte("https://forge.invalid/1\n"), Stderr: []byte("warn\n"), Code: 0},
		bin + "/gh pr view flow/demo --json state,url -q select(.state == \"OPEN\") | .url": ok(" https://forge.invalid/1 "),
	}}
	c, _, _ := icUnit(t, bin, fx)
	if last, ok := c.ghPRCreate("/w", "flow/demo"); !ok || last != "warn" {
		t.Errorf("ghPRCreate = %q, %v; want the folded last line warn, true", last, ok)
	}
	if call := fx.Calls[len(fx.Calls)-1]; call.Name != bin+"/gh" || call.Dir != "/w" {
		t.Errorf("gh pr create ran %q in %q, want gh in the worktree /w", call.Name, call.Dir)
	}
	if url, ok := c.ghPRView("/w", "flow/demo"); !ok || url != "https://forge.invalid/1" {
		t.Errorf("ghPRView = %q, %v", url, ok)
	}
	if err := os.Remove(bin + "/gh"); err != nil {
		t.Fatal(err)
	}
	if last, ok := c.ghPRCreate("/w", "flow/demo"); ok || last != "gh: command not found" {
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

// TestTaskCleanRequestRefuses: every check runs before anything is removed.
// A dirty or unlanded, unpushed worktree is exit 1; a call that names no unit
// of a readable repository is exit 2.
func TestTaskCleanRequestRefuses(t *testing.T) {
	repo := t.TempDir()
	wt := core.SiblingRoot(repo) + "/demo-r1"
	guardtest.Mkdir(t, wt)
	git := "git -C " + repo + " "
	status := "git -C " + wt + " status --porcelain --untracked-files=all"
	list := "worktree " + repo + "\nHEAD abc\nbranch refs/heads/main\n\nworktree " + wt + "\nHEAD def\nbranch refs/heads/"
	cases := []struct {
		name         string
		change, unit string
		over         map[string]core.Result
		wantRc       int
		want         string
	}{
		{name: "dirty", over: map[string]core.Result{status: ok("?? x")}, wantRc: 1, want: "REFUSED: " + wt + " — uncommitted or untracked changes: ?? x"},
		{name: "status unreadable", over: map[string]core.Result{status: {Code: 128}}, wantRc: 1, want: "git status failed"},
		{name: "not landed", wantRc: 1, want: "REFUSED: demo-r1 — not an ancestor of origin/main"},
		{name: "pushed branch behind", over: map[string]core.Result{git + "ls-remote --exit-code --heads origin refs/heads/demo-r1": ok("old\trefs/heads/demo-r1")},
			wantRc: 1, want: "REFUSED: demo-r1"},
		{name: "origin unreadable", over: map[string]core.Result{git + "ls-remote --exit-code --heads origin refs/heads/demo-r1": {Code: 128}},
			wantRc: 1, want: "REFUSED: demo-r1"},
		{name: "no base", over: map[string]core.Result{git + "config --get branch.demo.flowBase": {Code: 1}}, wantRc: 1, want: "REFUSED: demo-r1"},
		{name: "another branch at its path", over: map[string]core.Result{git + "worktree list --porcelain": ok(list + "flow/demo-r1")}, wantRc: 1, want: "left alone"},
		{name: "not a repository", over: map[string]core.Result{git + "rev-parse --show-toplevel": {Code: 128}}, wantRc: 2, want: "not in a git worktree"},
		{name: "worktrees unlisted", over: map[string]core.Result{git + "worktree list --porcelain": {Code: 128}}, wantRc: 2, want: "cannot list the worktrees"},
		{name: "bad change name", change: "../x", wantRc: 2, want: "not a plain change name"},
		{name: "bad unit", unit: "r1x", wantRc: 2, want: "is not t<id>"},
		{name: "a task needs the change worktree", unit: "t1", wantRc: 2, want: "is not a worktree of change demo"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fx := &guardtest.FakeExec{Answers: map[string]core.Result{
				git + "rev-parse --show-toplevel":                                            ok(repo),
				git + "worktree list --porcelain":                                            ok(list + "demo-r1"),
				git + "show-ref --verify --quiet refs/heads/demo-r1":                         {},
				git + "config --get branch.demo.flowBase":                                    ok("main"),
				git + "ls-remote --exit-code --heads origin refs/heads/demo-r1":              {Code: 2},
				git + "merge-base --is-ancestor refs/heads/demo-r1 refs/remotes/origin/main": {Code: 1},
				git + "rev-parse --verify --quiet refs/heads/demo-r1":                        ok("def"),
				status: ok(""),
			}}
			for k, v := range tc.over {
				fx.Answers[k] = v
			}
			if tc.change == "" {
				tc.change = "demo"
			}
			if tc.unit == "" {
				tc.unit = "r1"
			}
			env := core.Env{Getenv: func(string) string { return "" }, Exec: fx.Run}
			var out bytes.Buffer
			if rc := TaskClean(env, repo, tc.change, tc.unit, &out, &out); rc != tc.wantRc || !strings.Contains(out.String(), tc.want) {
				t.Fatalf("rc %d, out %q; want rc %d carrying %q", rc, out.String(), tc.wantRc, tc.want)
			}
			for _, k := range fx.Calls {
				if a := strings.Join(k.Args, " "); strings.Contains(a, "worktree remove") || strings.Contains(a, "branch -D") || strings.Contains(a, "--delete") {
					t.Errorf("a refusal ran %q", a)
				}
			}
		})
	}
}
