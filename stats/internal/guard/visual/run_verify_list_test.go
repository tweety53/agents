package visual

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/tweety53/agents/stats/internal/guard/core"
	"github.com/tweety53/agents/stats/internal/guard/gitops"
	"github.com/tweety53/agents/stats/internal/guard/guardtest"
)

// rvlWorld is a worktree wt on branch main, at HEAD h1 on a clean tree, its
// git files under gd, whose settings declare lists.
type rvlWorld struct {
	wt, gd string
	lists  string // the settings' list sections
	fx     *guardtest.FakeExec
	env    core.Env
	ran    []string // each list command's script, in start order
	cmdEnv [][]string
}

func rvlSetup(t *testing.T, lists map[string][]string, vars ...string) *rvlWorld {
	t.Helper()
	w := &rvlWorld{wt: t.TempDir(), gd: t.TempDir(), fx: &guardtest.FakeExec{Answers: map[string]core.Result{}}}
	g := "git -C " + w.wt + " "
	a := w.fx.Answers
	a[g+"symbolic-ref --quiet --short HEAD"] = ok("main\n")
	a[g+"rev-parse -q --verify HEAD"] = ok("h1\n")
	a[g+"status --porcelain --untracked-files=all"] = ok("")
	for _, f := range []string{"flow-lint-green", "flow-test-green", "flow-verify-failed"} {
		a[g+"rev-parse --path-format=absolute --git-path "+f] = ok(filepath.Join(w.gd, f) + "\n")
	}
	w.declare(t, lists)
	w.env = fakeEnv("/", w.fx, append([]string{"TMPDIR=" + t.TempDir()}, vars...)...)
	return w
}

// declare writes w's settings: lists, each its commands.
func (w *rvlWorld) declare(t *testing.T, lists map[string][]string) {
	t.Helper()
	w.lists = ""
	for l, cmds := range lists {
		w.lists += l + ":\n  commands: |\n    " + strings.Join(cmds, "\n    ") + "\n"
	}
	guardtest.WriteFile(t, filepath.Join(w.wt, ".flow", "project.yaml"), w.lists)
}

// commands answers every list command by run: its output and exit code.
// rgtExec is process-wide, so a test using it never runs in parallel.
func (w *rvlWorld) commands(t *testing.T, run func(script string) (string, int)) {
	var mu sync.Mutex
	old := rgtExec
	rgtExec = func(cmd *rgtCmd) int {
		script := cmd.Args[2]
		mu.Lock()
		w.ran, w.cmdEnv = append(w.ran, script), append(w.cmdEnv, cmd.Env)
		mu.Unlock()
		out, rc := run(script)
		io.WriteString(cmd.Stdout, out)
		return rc
	}
	t.Cleanup(func() { rgtExec = old })
}

func (w *rvlWorld) run(args ...string) (int, string, string) {
	return runGuard("run-verify-list", args, w.env)
}

const isolated = "workspace_isolation:\n  remove: |\n    true\n"

// notLoaded is each case in which a worktree's own workspace is not loaded:
// its branch and WORKSPACE_ID.
var notLoaded = []struct{ name, branch, id, want string }{
	{"unset", "x-t1", "", `WORKSPACE_ID is ""`},
	{"another worktree's", "x-t1", gitops.WorkspaceID("x-t2"), "WORKSPACE_ID is"},
	{"on main", "main", gitops.WorkspaceID("main"), "is on no change branch"},
	{"detached", "", gitops.WorkspaceID(""), "is on no change branch"},
}

// load puts w in a project with isolation, on branch, with WORKSPACE_ID id.
func (w *rvlWorld) load(t *testing.T, branch, id string) {
	t.Helper()
	guardtest.WriteFile(t, filepath.Join(w.wt, ".flow", "project.yaml"), w.lists+isolated)
	w.fx.Answers["git -C "+w.wt+" symbolic-ref --quiet --short HEAD"] = ok(branch + "\n")
	w.env = fakeEnv("/", w.fx, "TMPDIR="+t.TempDir(), "WORKSPACE_ID="+id)
}

func TestRvlParse(t *testing.T) {
	t.Parallel()
	cmds, conc := rvlParse("# note\na <\n\n# concurrent\n  b\nc\n")
	if !reflect.DeepEqual(cmds, []string{"a <", "  b", "c"}) || !reflect.DeepEqual(conc, []bool{false, true, false}) {
		t.Fatalf("cmds %q concurrent %v", cmds, conc)
	}
}

func TestRvlRace(t *testing.T) {
	t.Parallel()
	if !rvlRace([]byte("WARNING: DATA RACE")) || !rvlRace([]byte("race detected during execution of test")) || rvlRace([]byte("--- FAIL: TestA (0s)\n")) {
		t.Error("rvlRace misread")
	}
}

func TestRunVerifyListRefusals(t *testing.T) {
	w := rvlSetup(t, map[string][]string{"test": {"ok"}, "lint": {"go vet <pkg>"}})
	w.commands(t, func(string) (string, int) { t.Error("a command ran"); return "", 0 })
	cases := []struct {
		name string
		args []string
		want string
	}{
		{"-full lint", []string{"-full", w.wt, "lint"}, "never lint"},
		{"-full lint in a comma list", []string{"-full", w.wt, "test,lint"}, "never lint"},
		{"too many args", []string{w.wt, "test", "ch", w.wt}, "usage:"},
		{"the visual list", []string{w.wt, "visual"}, "usage:"},
		{"no args", []string{}, "usage:"},
		{"worktree only", []string{w.wt}, "usage:"},
		{"no worktree", []string{"/nonexistent", "test"}, "usage:"},
		{"template line", []string{w.wt, "lint"}, "is a template, not a command"},
	}
	for _, tc := range cases {
		if rc, out, errOut := w.run(tc.args...); rc != 2 || !strings.Contains(errOut, tc.want) || !strings.Contains(out, "`run-verify-list` — exit 2") {
			t.Errorf("%s: rc=%d stdout=%q stderr=%q, want 2 with %q", tc.name, rc, out, errOut, tc.want)
		}
	}
	w.declare(t, map[string][]string{"lint": {"a"}})
	if rc, _, _ := w.run(w.wt, "test"); rc != 3 {
		t.Errorf("undeclared list: rc=%d, want 3", rc)
	}
	for _, b := range brokenSettings {
		breakSettings(t, w.wt, b.file, b.body)
		if rc, _, errOut := w.run(w.wt, "test"); rc != 2 || !strings.Contains(errOut, b.want) {
			t.Errorf("%s settings: rc=%d stderr=%q, want 2 with %q", b.name, rc, errOut, b.want)
		}
	}
}

// The lists are HEAD's: an uncommitted edit warns and changes nothing, and
// broken settings at HEAD refuse the run whatever the working tree holds.
func TestRunVerifyListReadsHead(t *testing.T) {
	w := rvlSetup(t, map[string][]string{"lint": {"edited"}})
	w.commands(t, func(string) (string, int) { return "", 0 })
	w.fx.Answers["git -C "+w.wt+" ls-tree HEAD .flow/project.yaml .flow/project.md"] = ok("100644 blob abc\t.flow/project.yaml\n")
	blob := "git -C " + w.wt + " cat-file blob abc"
	w.fx.Answers[blob] = ok("lint:\n  commands: |\n    landed\n")
	if rc, _, errOut := w.run(w.wt, "lint"); rc != 0 || !slices.Equal(w.ran, []string{"landed"}) || !strings.Contains(errOut, "differs from HEAD on lint") {
		t.Errorf("rc=%d ran=%q stderr=%q, want HEAD's list and a warning", rc, w.ran, errOut)
	}
	w.ran = nil
	w.fx.Answers[blob] = ok(brokenSettings[0].body)
	if rc, _, errOut := w.run(w.wt, "lint,test"); rc != 2 || len(w.ran) != 0 || strings.Count(errOut, brokenSettings[0].want) != 1 {
		t.Errorf("broken HEAD: rc=%d ran=%q stderr=%q, want 2, one message and no command", rc, w.ran, errOut)
	}
}

// In a project with workspace isolation no command runs unless the worktree's
// own workspace is loaded.
func TestRunVerifyListWorkspace(t *testing.T) {
	w := rvlSetup(t, map[string][]string{"lint": {"a"}, "test": {"b"}})
	w.commands(t, func(string) (string, int) { return "", 0 })
	for _, tc := range notLoaded {
		w.load(t, tc.branch, tc.id)
		if rc, out, errOut := w.run(w.wt, "lint,test"); rc != 2 || len(w.ran) != 0 || !strings.Contains(errOut, tc.want) || !strings.Contains(out, "`run-verify-list` — exit 2") {
			t.Errorf("%s: rc=%d ran=%q stdout=%q stderr=%q, want 2 with %q and no command", tc.name, rc, w.ran, out, errOut, tc.want)
		}
	}
	project := filepath.Join(w.wt, ".flow", "project.yaml")
	os.Remove(project)
	guardtest.Mkdir(t, project)
	if rc, _, errOut := w.run(w.wt, "lint,test"); rc != 2 || len(w.ran) != 0 || !strings.Contains(errOut, "is not a regular file") {
		t.Errorf("unreadable project.yaml: rc=%d ran=%q stderr=%q, want 2 and no command", rc, w.ran, errOut)
	}
	os.Remove(project)
	id := gitops.WorkspaceID("x-t1")
	w.load(t, "x-t1", id)
	if rc, _, errOut := w.run(w.wt, "lint"); rc != 0 || len(w.ran) != 1 || !slices.Contains(w.cmdEnv[0], "WORKSPACE_ID="+id) || !slices.Contains(w.cmdEnv[0], "FLOW_VERIFY_FULL=") {
		t.Errorf("loaded: rc=%d ran=%q env=%q stderr=%q, want the command in the caller's environment", rc, w.ran, w.cmdEnv, errOut)
	}
}

// A test list reports every command in order and classifies each failure.
func TestRunVerifyListTestVerdict(t *testing.T) {
	w := rvlSetup(t, map[string][]string{"test": {"pass", "gotest", "plain", "race", "long"}})
	w.commands(t, func(s string) (string, int) {
		switch s {
		case "gotest":
			return "--- FAIL: TestX (0s)\n", 1
		case "plain":
			return "nope\n", 1
		case "race":
			return "WARNING: DATA RACE\n", 1
		case "long":
			var b strings.Builder
			for i := 1; i <= 25; i++ {
				fmt.Fprintf(&b, "l%d\n", i)
			}
			return b.String(), 0
		}
		return "fine\n", 0
	})
	rc, out, _ := w.run(w.wt, "test")
	failed := filepath.Join(w.gd, "flow-verify-failed")
	for _, want := range []string{
		"- `pass` — exit 0\n  fine\n",
		"- `gotest` — exit 1\n  --- FAIL: TestX (0s)\n  full output: " + failed + "/test-1.log\n",
		"- `race` — exit 1\n  WARNING: DATA RACE\n  data race — never environmental\n",
		"- `long` — exit 0\n  (truncated — last 20 of 25 lines)\n  l6\n",
		"VERDICT: FAIL\n  failing: `gotest` — undecided\n  failing: `plain` — undecided\n  failing: `race` — defect\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if rc != 1 || guardtest.ReadString(filepath.Join(failed, "test-2.log")) != "nope\n" {
		t.Errorf("rc=%d, want 1 and the failing output kept", rc)
	}
	if guardtest.Exists(filepath.Join(w.gd, "flow-test-green")) {
		t.Error("a failing run stamped green")
	}
}

// A passing run on a clean tree stamps HEAD; the next run skips the list.
func TestRunVerifyListGreenStampAndSkip(t *testing.T) {
	w := rvlSetup(t, map[string][]string{"test": {"pass"}})
	w.commands(t, func(string) (string, int) { return "", 0 })
	if rc, out, _ := w.run(w.wt, "test"); rc != 0 || !strings.HasSuffix(out, "VERDICT: PASS\n") {
		t.Fatalf("rc=%d out=%q", rc, out)
	}
	if got := guardtest.ReadString(filepath.Join(w.gd, "flow-test-green")); got != "h1\n" {
		t.Fatalf("stamp %q, want h1", got)
	}
	w.ran = nil
	if rc, out, _ := w.run(w.wt, "test"); rc != 0 || !strings.Contains(out, "- `test` — skipped, green at this HEAD") || len(w.ran) != 0 {
		t.Fatalf("rerun: rc=%d out=%q ran=%q", rc, out, w.ran)
	}
	// A dirty tree neither skips nor stamps.
	os.Remove(filepath.Join(w.gd, "flow-test-green"))
	w.fx.Answers["git -C "+w.wt+" status --porcelain --untracked-files=all"] = ok("?? x\n")
	if rc, _, _ := w.run(w.wt, "test"); rc != 0 || len(w.ran) != 1 || guardtest.Exists(filepath.Join(w.gd, "flow-test-green")) {
		t.Fatalf("dirty: rc=%d ran=%q, want a run and no stamp", rc, w.ran)
	}
}

// A passing lint-only run prints no verdict: only a test list earns PASS.
func TestRunVerifyListLintOnlyPassPrintsNoVerdict(t *testing.T) {
	w := rvlSetup(t, map[string][]string{"lint": {"vet"}})
	w.commands(t, func(string) (string, int) { return "", 0 })
	if rc, out, _ := w.run(w.wt, "lint"); rc != 0 || strings.Contains(out, "VERDICT") {
		t.Fatalf("rc=%d out=%q, want 0 and no verdict", rc, out)
	}
}

// A comma run reports its lists in order under one VERDICT, an undeclared one
// reported, a failing lint naming its command.
func TestRunVerifyListCommaRun(t *testing.T) {
	w := rvlSetup(t, map[string][]string{"lint": {"# concurrent", "vet", "# concurrent", "fmt", "last"}, "test": {"pass"}})
	w.commands(t, func(s string) (string, int) {
		if s == "fmt" {
			return "", 1
		}
		return "", 0
	})
	rc, out, _ := w.run(w.wt, "lint,test")
	if rc != 1 || !strings.Contains(out, "- `vet` — exit 0\n- `fmt` — exit 1\n") || !strings.Contains(out, "lint-1.log\n- `last` — exit 0\n- `pass` — exit 0\n") ||
		!strings.HasSuffix(out, "VERDICT: FAIL\n  failing: `fmt` — lint\n") {
		t.Fatalf("rc=%d out=\n%s", rc, out)
	}
	w.declare(t, map[string][]string{"test": {"pass"}})
	if rc, out, _ := w.run(w.wt, "lint,test"); rc != 0 || !strings.Contains(out, "- lint — not declared\n") || !strings.HasSuffix(out, "VERDICT: PASS\n") {
		t.Fatalf("undeclared lint: rc=%d out=%q", rc, out)
	}
}

// Every section runs to completion; each prints contiguously in list order,
// and the run exits with the earliest-listed failing section's code.
func TestRunVerifyListSectionsExitWithTheEarliestFailure(t *testing.T) {
	w := rvlSetup(t, map[string][]string{"test": {"t1", "t2"}, "lint": {"go vet <pkg>"}})
	w.commands(t, func(s string) (string, int) {
		if s == "t2" {
			return "b1\nb2\n", 1
		}
		return "a1\na2\n", 0
	})
	rc, out, _ := w.run(w.wt, "test,lint", "ch")
	failed := filepath.Join(w.gd, "flow-verify-failed")
	want := "- `t1` — exit 0\n  a1\n  a2\n- `t2` — exit 1\n  b1\n  b2\n  full output: " + failed + "/test-1.log\n" +
		"VERDICT: FAIL\n  failing: `t2` — undecided\n  failing: lint list — exit 2\n"
	if rc != 1 || out != want || len(w.ran) != 2 {
		t.Fatalf("rc=%d ran=%q out=\n%s\nwant 1 and\n%s", rc, w.ran, out, want)
	}
	if rc, _, _ := w.run(w.wt, "lint,test", "ch"); rc != 2 {
		t.Fatalf("lint first: rc=%d, want 2", rc)
	}
}

// rgtRun keeps results in list order whatever order the commands end in.
func TestRgtRunIndexesResults(t *testing.T) {
	old := rgtExec
	rgtExec = func(cmd *rgtCmd) int {
		io.WriteString(cmd.Stdout, cmd.Args[2])
		return len(cmd.Args[2])
	}
	t.Cleanup(func() { rgtExec = old })
	tmp := t.TempDir()
	res := rgtRun(t.Context(), [][]string{{"bash", "-c", "a"}, {"bash", "-c", "bbb"}}, 2, tmp, "/", nil)
	for i, want := range []string{"a", "bbb"} {
		if res[i].rc != len(want) || guardtest.ReadString(res[i].out) != want {
			t.Errorf("result %d = %+v (%q), want rc %d output %q", i, res[i], guardtest.ReadString(res[i].out), len(want), want)
		}
	}
}
