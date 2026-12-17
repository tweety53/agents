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
	"github.com/tweety53/agents/stats/internal/guard/guardtest"
)

// rvlWorld is a worktree wt on branch main, at HEAD h1 on a clean tree, its
// git files under gd, whose `project-get` answers per list.
type rvlWorld struct {
	wt, gd, bin string
	fx          *guardtest.FakeExec
	env         core.Env
	ran         []string // each list command's script, in start order
	cmdEnv      [][]string
}

func rvlSetup(t *testing.T, lists map[string]string, vars ...string) *rvlWorld {
	t.Helper()
	w := &rvlWorld{wt: t.TempDir(), gd: t.TempDir(), bin: fakeBin(t, "flow"), fx: &guardtest.FakeExec{Answers: map[string]core.Result{}}}
	g := "git -C " + w.wt + " "
	a := w.fx.Answers
	a[g+"symbolic-ref --quiet --short HEAD"] = ok("main\n")
	a[g+"rev-parse -q --verify HEAD"] = ok("h1\n")
	a[g+"rev-parse HEAD"] = ok("h1\n")
	a[g+"status --porcelain --untracked-files=all"] = ok("")
	a[g+"branch --show-current"] = ok("main\n")
	for _, f := range []string{"flow-lint-green", "flow-test-green", "flow-verify-failed", "flow-visual-green"} {
		a[g+"rev-parse --path-format=absolute --git-path "+f] = ok(filepath.Join(w.gd, f) + "\n")
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for l, body := range lists {
		a[exe+" project-get "+w.wt+" "+l] = ok(body)
	}
	w.env = fakeEnv("/", w.fx, append([]string{"PATH=" + w.bin, "TMPDIR=" + t.TempDir()}, vars...)...)
	return w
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

func fence(lines ...string) string { return "```bash\n" + strings.Join(lines, "\n") + "\n```\n" }

func TestRvlParse(t *testing.T) {
	t.Parallel()
	cmds, conc := rvlParse("prose\n```bash\n# note\na\n\n# concurrent\nb\nc\n```\nd\n```bash \ne\n```")
	if !reflect.DeepEqual(cmds, []string{"a", "b", "c", "e"}) || !reflect.DeepEqual(conc, []bool{false, true, false, false}) {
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
	w := rvlSetup(t, map[string]string{"test": fence("ok"), "lint": fence("go vet <pkg>")})
	w.commands(t, func(string) (string, int) { t.Error("a command ran"); return "", 0 })
	cases := []struct {
		name string
		args []string
		want string
	}{
		{"-full lint", []string{"-full", w.wt, "lint"}, "never lint"},
		{"-full lint in a comma list", []string{"-full", w.wt, "test,lint"}, "never lint"},
		{"too many args", []string{w.wt, "test", "ch", w.wt, "x"}, "usage:"},
		{"unknown list", []string{w.wt, "bogus"}, "usage:"},
		{"no args", []string{}, "usage:"},
		{"worktree only", []string{w.wt}, "usage:"},
		{"no worktree", []string{"/nonexistent", "test"}, "usage:"},
		{"no canonical worktree", []string{w.wt, "test", "ch", "/nonexistent"}, "is no directory"},
		{"template line", []string{w.wt, "lint"}, "is a template, not a command"},
	}
	for _, tc := range cases {
		if rc, out, errOut := w.run(tc.args...); rc != 2 || !strings.Contains(errOut, tc.want) || !strings.Contains(out, "`run-verify-list` — exit 2") {
			t.Errorf("%s: rc=%d stdout=%q stderr=%q, want 2 with %q", tc.name, rc, out, errOut, tc.want)
		}
	}
	exe, _ := os.Executable()
	w.fx.Answers[exe+" project-get "+w.wt+" test"] = fail(2, "boom\n")
	if rc, _, errOut := w.run(w.wt, "test"); rc != 2 || !strings.Contains(errOut, "boom") {
		t.Errorf("project-get exit 2: rc=%d stderr=%q, want 2", rc, errOut)
	}
	w.fx.Answers[exe+" project-get "+w.wt+" test"] = fail(1, "")
	if rc, _, _ := w.run(w.wt, "test"); rc != 3 {
		t.Errorf("undeclared list: rc=%d, want 3", rc)
	}
	// A change branch runs prepare-workspace first; its failure runs nothing.
	w.fx.Answers["git -C "+w.wt+" symbolic-ref --quiet --short HEAD"] = ok("x-t1\n")
	if rc, _, errOut := w.run(w.wt, "test"); rc != 2 || !strings.Contains(errOut, "prepare-workspace failed") {
		t.Errorf("prepare-workspace failing: rc=%d stderr=%q, want 2", rc, errOut)
	}
}

// A change branch's prepare-workspace exports reach every list command.
func TestRunVerifyListExportsPrepareWorkspace(t *testing.T) {
	w := rvlSetup(t, map[string]string{"lint": fence("a")})
	w.commands(t, func(string) (string, int) { return "", 0 })
	exe, _ := os.Executable()
	w.fx.Answers["git -C "+w.wt+" symbolic-ref --quiet --short HEAD"] = ok("x-t1\n")
	w.fx.Answers[exe+" prepare-workspace "+w.wt] = ok("FLOWD_PORT=6000\n")
	if rc, _, _ := w.run(w.wt, "lint"); rc != 0 || !slices.Contains(w.cmdEnv[0], "FLOWD_PORT=6000") || !slices.Contains(w.cmdEnv[0], "FLOW_VERIFY_FULL=") {
		t.Fatalf("rc=%d env=%q, want the export and an empty FLOW_VERIFY_FULL", rc, w.cmdEnv)
	}
}

// A test list reports every command in order and classifies each failure.
func TestRunVerifyListTestVerdict(t *testing.T) {
	w := rvlSetup(t, map[string]string{"test": fence("pass", "gotest", "plain", "race", "long")})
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
	w := rvlSetup(t, map[string]string{"test": fence("pass")})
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
	w := rvlSetup(t, map[string]string{"lint": fence("vet")})
	w.commands(t, func(string) (string, int) { return "", 0 })
	if rc, out, _ := w.run(w.wt, "lint"); rc != 0 || strings.Contains(out, "VERDICT") {
		t.Fatalf("rc=%d out=%q, want 0 and no verdict", rc, out)
	}
}

// A comma run reports its lists in order under one VERDICT, an undeclared one
// reported, a failing lint naming its command.
func TestRunVerifyListCommaRun(t *testing.T) {
	w := rvlSetup(t, map[string]string{"lint": fence("# concurrent", "vet", "# concurrent", "fmt", "last"), "test": fence("pass")})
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
	exe, _ := os.Executable()
	w.fx.Answers[exe+" project-get "+w.wt+" lint"] = fail(1, "")
	if rc, out, _ := w.run(w.wt, "lint,test"); rc != 0 || !strings.Contains(out, "- lint — not declared\n") || !strings.HasSuffix(out, "VERDICT: PASS\n") {
		t.Fatalf("undeclared lint: rc=%d out=%q", rc, out)
	}
}

const rvlVisualCfg = "## visual verification\n\n| Setting | Value |\n|---------|-------|\n| `ui paths` | `web/**` |\n" +
	"| `verify` | `pw <specs>` |\n| `specs` | `map <frontend-root> <merge-base>` |\n"

// visual sets wt up for THE VISUAL TAIL: cfg as its project, change ch's
// record giving it base kb, and its diff from kb touching diff.
func (w *rvlWorld) visual(t *testing.T, cfg, diff string) {
	t.Helper()
	guardtest.WriteFile(t, filepath.Join(w.wt, ".flow", "project.md"), cfg)
	w.fx.Answers[w.bin+"/flow state get -C "+w.wt+" ch"] = ok(`{"worktrees":{"` + w.wt + `":"kb"}}`)
	w.fx.Answers["git -c core.quotePath=false -C "+w.wt+" diff -z --no-renames --name-only kb..HEAD"] = ok(diff + "\x00")
}

// The row runs on the specs its `specs` row mapped.
func TestRunVerifyListVisualRowRunsTheMappedSpecs(t *testing.T) {
	w := rvlSetup(t, nil)
	w.visual(t, rvlVisualCfg, "web/a.tsx")
	w.commands(t, func(s string) (string, int) {
		if strings.HasPrefix(s, "{ map ") {
			return "a.spec b.spec\n", 0
		}
		return "", 0
	})
	rc, out, _ := w.run(w.wt, "visual", "ch", w.wt)
	if rc != 0 || !strings.Contains(out, "- `pw a.spec b.spec` — exit 0") {
		t.Fatalf("rc=%d out=%q", rc, out)
	}
	if !strings.HasPrefix(w.ran[0], "{ map "+w.wt+" kb\n} 2>") {
		t.Errorf("specs row ran as %q", w.ran[0])
	}
}

// A failing `specs` row fails the section and runs no `verify` row; one that
// maps nothing runs none and passes.
func TestRunVerifyListVisualSpecsRow(t *testing.T) {
	for _, tc := range []struct {
		name, out, want string
		rc, specsRC     int
	}{
		{"failing", "", "- `map ", 1, 1},
		{"maps nothing", "", "exit 0, mapped no spec", 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := rvlSetup(t, nil)
			w.visual(t, rvlVisualCfg, "web/a.tsx")
			w.commands(t, func(s string) (string, int) { return tc.out, tc.specsRC })
			rc, out, _ := w.run(w.wt, "visual", "ch", w.wt)
			if rc != tc.rc || !strings.Contains(out, tc.want) || len(w.ran) != 1 {
				t.Fatalf("rc=%d out=%q ran=%q, want %d with %q and only the specs row", rc, out, w.ran, tc.rc, tc.want)
			}
		})
	}
}

func TestRunVerifyListVisualRowNotRun(t *testing.T) {
	cases := []struct {
		name, cfg, diff, want string
		rc                    int
	}{
		{"no ui change", rvlVisualCfg, "README.md", "- visual verify — not run: no `verify` row", 0},
		{"no <specs> placeholder", strings.Replace(rvlVisualCfg, "pw <specs>", "pw", 1), "web/a.tsx", "has no <specs> placeholder", 1},
		{"no specs row", strings.Replace(rvlVisualCfg, "| `specs` | `map <frontend-root> <merge-base>` |\n", "", 1), "web/a.tsx", "- visual verify — not run: no `specs` row;", 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := rvlSetup(t, nil)
			w.visual(t, tc.cfg, tc.diff)
			w.commands(t, func(string) (string, int) { t.Error("a command ran"); return "", 0 })
			if rc, out, _ := w.run(w.wt, "visual", "ch", w.wt); rc != tc.rc || !strings.Contains(out, tc.want) {
				t.Fatalf("rc=%d out=%q, want %d with %q", rc, out, tc.rc, tc.want)
			}
		})
	}
}

// A `regression checkout` cell runs the `specs` and `verify` rows from that
// checkout's worktree on the worktree's branch, not from the worktree.
func TestRunVerifyListVisualRowsRunFromTheRegressionCheckout(t *testing.T) {
	w := rvlSetup(t, nil)
	rc, rcwt := t.TempDir(), t.TempDir()
	w.visual(t, rvlVisualCfg+"| `regression checkout` | `"+rc+"` |\n", "web/a.tsx")
	w.fx.Answers["git -C "+rc+" worktree list --porcelain"] = ok("worktree " + rc + "\nbranch refs/heads/other\n\nworktree " + rcwt + "\nbranch refs/heads/main\n")
	var dirs, pwds []string
	old := rgtExec
	rgtExec = func(cmd *rgtCmd) int {
		dirs = append(dirs, cmd.Dir)
		for _, kv := range cmd.Env {
			if strings.HasPrefix(kv, "PWD=") {
				pwds = append(pwds, kv)
			}
		}
		if strings.HasPrefix(cmd.Args[2], "{ map ") {
			io.WriteString(cmd.Stdout, "a.spec\n")
		}
		return 0
	}
	t.Cleanup(func() { rgtExec = old })
	if code, out, _ := w.run(w.wt, "visual", "ch", w.wt); code != 0 || !strings.Contains(out, "- `pw a.spec` — exit 0") {
		t.Fatalf("rc=%d out=%q", code, out)
	}
	if !slices.Equal(dirs, []string{rcwt, rcwt}) {
		t.Errorf("rows ran from %q, want both from the regression worktree %s", dirs, rcwt)
	}
	if want := "PWD=" + rcwt; len(pwds) != 2 || pwds[len(pwds)-1] != want {
		t.Errorf("PWD %q, want %s", pwds, want)
	}
}

// A `regression checkout` holding no worktree on the branch fails the section
// and runs no row.
func TestRunVerifyListVisualRegressionCheckoutWithoutWorktree(t *testing.T) {
	w := rvlSetup(t, nil)
	rc := t.TempDir()
	w.visual(t, rvlVisualCfg+"| `regression checkout` | `"+rc+"` |\n", "web/a.tsx")
	w.fx.Answers["git -C "+rc+" worktree list --porcelain"] = ok("worktree " + rc + "\nbranch refs/heads/other\n")
	w.commands(t, func(string) (string, int) { t.Error("a command ran"); return "", 0 })
	code, out, _ := w.run(w.wt, "visual", "ch", w.wt)
	if code != 1 || !strings.Contains(out, "holds no worktree on this branch") || !strings.Contains(out, "failing: `pw <specs>` — visual") {
		t.Fatalf("rc=%d out=%q", code, out)
	}
}

// -full runs the whole row from the worktree, no `specs` row.
func TestRunVerifyListVisualFullRunsTheWholeRow(t *testing.T) {
	w := rvlSetup(t, nil)
	w.visual(t, rvlVisualCfg, "web/a.tsx")
	var dirs []string
	old := rgtExec
	rgtExec = func(cmd *rgtCmd) int { dirs = append(dirs, cmd.Dir); return 0 }
	t.Cleanup(func() { rgtExec = old })
	if rc, out, _ := w.run("-full", w.wt, "visual"); rc != 0 || !strings.Contains(out, "- `pw ` — exit 0") || !slices.Equal(dirs, []string{w.wt}) {
		t.Fatalf("rc=%d out=%q dirs=%q, want the whole row from the worktree", rc, out, dirs)
	}
}

// Every section runs to completion; each prints contiguously in list order,
// and the run exits with the earliest-listed failing section's code.
func TestRunVerifyListSectionsExitWithTheEarliestFailure(t *testing.T) {
	w := rvlSetup(t, map[string]string{"test": fence("t1", "t2"), "lint": fence("go vet <pkg>")})
	w.visual(t, rvlVisualCfg, "README.md")
	w.commands(t, func(s string) (string, int) {
		if s == "t2" {
			return "b1\nb2\n", 1
		}
		return "a1\na2\n", 0
	})
	rc, out, _ := w.run(w.wt, "test,lint,visual", "ch", w.wt)
	failed := filepath.Join(w.gd, "flow-verify-failed")
	want := "- `t1` — exit 0\n  a1\n  a2\n- `t2` — exit 1\n  b1\n  b2\n  full output: " + failed + "/test-1.log\n" +
		"- visual verify — not run: no `verify` row, `visual.verify` skipped, or no `ui paths` change\n" +
		"VERDICT: FAIL\n  failing: `t2` — undecided\n  failing: lint list — exit 2\n"
	if rc != 1 || out != want || len(w.ran) != 2 {
		t.Fatalf("rc=%d ran=%q out=\n%s\nwant 1 and\n%s", rc, w.ran, out, want)
	}
	if rc, _, _ := w.run(w.wt, "lint,test", "ch", w.wt); rc != 2 {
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

// A passing row on mapped specs is not run again for the change while every
// worktree's HEAD holds; a moved HEAD runs it again.
func TestRunVerifyListVisualRunsOncePerChange(t *testing.T) {
	w := rvlSetup(t, nil)
	w.visual(t, rvlVisualCfg, "web/a.tsx")
	w.commands(t, func(s string) (string, int) {
		if strings.HasPrefix(s, "{ map ") {
			return "a.spec\n", 0
		}
		return "", 0
	})
	rows := func() (n int) {
		for _, s := range w.ran {
			if strings.HasPrefix(s, "pw ") {
				n++
			}
		}
		return n
	}
	if rc, out, _ := w.run(w.wt, "visual", "ch", w.wt); rc != 0 || rows() != 1 {
		t.Fatalf("first: rc=%d rows=%d out=%q", rc, rows(), out)
	}
	if rc, out, _ := w.run(w.wt, "visual", "ch", w.wt); rc != 0 || rows() != 1 || !strings.Contains(out, "- visual verify — skipped, green for this change at these HEADs") {
		t.Fatalf("second: rc=%d rows=%d out=%q, want skipped", rc, rows(), out)
	}
	w.fx.Answers["git -C "+w.wt+" rev-parse -q --verify HEAD"] = ok("h2\n")
	if rc, out, _ := w.run(w.wt, "visual", "ch", w.wt); rc != 0 || rows() != 2 {
		t.Fatalf("moved HEAD: rc=%d rows=%d out=%q, want the row again", rc, rows(), out)
	}
}

// A failing row, or one on a dirty tree, records nothing: the next tail runs it.
func TestRunVerifyListVisualRecordsOnlyACleanPass(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status string
		rc     int
	}{{"failing row", "", 1}, {"dirty tree", " M web/a.tsx\n", 0}} {
		t.Run(tc.name, func(t *testing.T) {
			w := rvlSetup(t, nil)
			w.visual(t, rvlVisualCfg, "web/a.tsx")
			w.fx.Answers["git -C "+w.wt+" status --porcelain --untracked-files=all"] = ok(tc.status)
			w.commands(t, func(s string) (string, int) {
				if strings.HasPrefix(s, "{ map ") {
					return "a.spec\n", 0
				}
				return "", tc.rc
			})
			w.run(w.wt, "visual", "ch", w.wt)
			w.run(w.wt, "visual", "ch", w.wt)
			n := 0
			for _, s := range w.ran {
				if strings.HasPrefix(s, "pw ") {
					n++
				}
			}
			if n != 2 {
				t.Fatalf("row ran %d times, want 2 (ran %q)", n, w.ran)
			}
		})
	}
}

// A tree that moves while the row runs records nothing.
func TestRunVerifyListVisualRecordsNothingWhenATreeMoves(t *testing.T) {
	w := rvlSetup(t, nil)
	w.visual(t, rvlVisualCfg, "web/a.tsx")
	head := "git -C " + w.wt + " rev-parse -q --verify HEAD"
	n := 0
	w.commands(t, func(s string) (string, int) {
		if strings.HasPrefix(s, "{ map ") {
			return "a.spec\n", 0
		}
		n++
		w.fx.Answers[head] = ok(fmt.Sprintf("h%d\n", 10+n))
		return "", 0
	})
	w.run(w.wt, "visual", "ch", w.wt)
	w.fx.Answers[head] = ok("h1\n")
	w.run(w.wt, "visual", "ch", w.wt)
	if n != 2 {
		t.Fatalf("row ran %d times, want 2", n)
	}
}
