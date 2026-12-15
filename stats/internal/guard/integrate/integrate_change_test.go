package integrate

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/tweety53/agents/stats/internal/guard/core"
	"github.com/tweety53/agents/stats/internal/guard/guardtest"
)

func ok(s string) core.Result { return core.Result{Stdout: []byte(s + "\n")} }

// icBin is a PATH directory holding the commands integrate-change resolves
// (git, flow, gh, bash) as empty executables: found, never run.
func icBin(t *testing.T) string {
	t.Helper()
	bin := t.TempDir()
	for _, n := range []string{"git", "flow", "gh", "bash"} {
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
	}, Environ: func() []string { return []string{"K=V"} }, Exec: fx.Run}
	return &ic{env: env, stdout: &out, stderr: &errb, prog: "integrate-change", main: "/m", name: "demo",
		harness: "test", token: "tok", base: "main", childEnv: []string{"K=V"}}, &out, &errb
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
	if _, rc := c.out("/", "flow", "state", "dir"); rc != 127 || len(fx.Calls) != 2 {
		t.Errorf("missing command: rc %d after %d calls, want 127 and no call", rc, len(fx.Calls))
	}
}

// TestICFlowCalls pins the flow verbs' answers: the stage marks warn on a
// failure, flow state set gets the record on stdin, and flow stage completed
// maps 0/1/other to done/not done/unknown.
func TestICFlowCalls(t *testing.T) {
	bin := icBin(t)
	completed := bin + "/flow stage completed -C /m -stage flow.self-review demo"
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
	fx.Answers[bin+"/flow state get -C /m demo"] = ok(`{"state":"IN_PROGRESS","prUrl":null}`)
	fx.Answers[bin+"/flow state set -C /m demo"] = core.Result{}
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
	guardtest.WriteFile(t, wt+"/spectre/changes/demo/tasks.md", "# Tasks\n")
	if !c.findCanonical() || c.canon != wt || c.spec != "spectre" {
		t.Fatalf("canon %q spec %q, want %q spectre", c.canon, c.spec, wt)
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
