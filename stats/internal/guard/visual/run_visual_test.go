package visual

import (
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/tweety53/agents/stats/internal/guard/core"
	"github.com/tweety53/agents/stats/internal/guard/guardtest"
)

const visualCfg = "visual_verification:\n  ui_paths: [\"web/**\"]\n  verify: |\n    pw <specs>\n" + visualSpecs

const visualSpecs = "  specs: |\n    map <frontend-root> <merge-base>\n"

// visual sets wt up for run-visual: cfg as its project, and its diff from
// merge base kb with origin/main touching diff.
func (w *rvlWorld) visual(t *testing.T, cfg, diff string) {
	t.Helper()
	guardtest.WriteFile(t, filepath.Join(w.wt, ".flow", "project.yaml"), cfg)
	g := "git -C " + w.wt + " "
	w.fx.Answers[g+"branch --show-current"] = ok("main\n")
	w.fx.Answers[g+"rev-parse --path-format=absolute --git-path flow-visual-green"] = ok(filepath.Join(w.gd, "flow-visual-green") + "\n")
	w.diff(w.wt, "kb", diff)
}

// diff makes wt's diff from merge base mb with origin/main touch path.
func (w *rvlWorld) diff(wt, mb, path string) {
	w.fx.Answers["git -C "+wt+" merge-base HEAD origin/main"] = ok(mb + "\n")
	w.fx.Answers["git -c core.quotePath=false -C "+wt+" diff -z --no-renames --name-only "+mb+"..HEAD"] = ok(path + "\x00")
}

func (w *rvlWorld) runVisual(args ...string) (int, string, string) {
	flags := []string{"-change", "ch", "-base", "main"}
	if args[0] == "-full" {
		flags, args = append(flags, "-full"), args[1:]
	}
	return runGuard("run-visual", append(flags, args...), w.env)
}

func TestRunVisualRefusals(t *testing.T) {
	w := rvlSetup(t, nil)
	w.visual(t, visualCfg, "web/a.tsx")
	w.commands(t, func(string) (string, int) { t.Error("a command ran"); return "", 0 })
	for _, args := range [][]string{
		{}, {w.wt}, {"-change", "ch", w.wt}, {"-base", "main", w.wt}, {"-change", "ch", "-base", "main"},
		{"-change", "../ch", "-base", "main", w.wt}, {"-bogus", "-change", "ch", "-base", "main", w.wt}, {"-change", "ch", "-base", "main", w.wt, "/nonexistent"},
	} {
		if rc, out, errOut := runGuard("run-visual", args, w.env); rc != 2 || !strings.Contains(errOut, "usage:") || !strings.Contains(out, "`run-visual` — exit 2") {
			t.Errorf("%q: rc=%d stdout=%q stderr=%q, want 2 usage", args, rc, out, errOut)
		}
	}
	for _, tc := range notLoaded {
		w.load(t, tc.branch, tc.id)
		if rc, _, errOut := w.runVisual(w.wt); rc != 2 || !strings.Contains(errOut, tc.want) {
			t.Errorf("%s: rc=%d stderr=%q, want 2 with %q", tc.name, rc, errOut, tc.want)
		}
	}
	for _, tc := range brokenSettings {
		breakSettings(t, w.wt, tc.file, tc.body)
		if rc, _, errOut := w.runVisual(w.wt); rc != 2 || !strings.Contains(errOut, tc.want) {
			t.Errorf("%s settings: rc=%d stderr=%q, want 2 with %q", tc.name, rc, errOut, tc.want)
		}
	}
}

// Another worktree's UI change runs the row, scoped to it, only when that
// worktree is passed.
func TestRunVisualSecondWorktree(t *testing.T) {
	w := rvlSetup(t, nil)
	w.visual(t, strings.Replace(visualCfg, "web/**", "front/**", 1), "README.md")
	front := filepath.Join(t.TempDir(), "front-worktrees", filepath.Base(w.wt))
	guardtest.WriteFile(t, filepath.Join(front, "a.tsx"), "")
	w.diff(front, "fb", "a.tsx")
	w.fx.Answers["git -C "+front+" rev-parse --path-format=absolute --git-common-dir"] = ok("/repos/front/.git\n")
	w.commands(t, func(string) (string, int) { return "a.spec\n", 0 })
	if rc, out, _ := w.runVisual(w.wt); rc != 0 || len(w.ran) != 0 || !strings.Contains(out, "- visual verify — not run") {
		t.Fatalf("not passed: rc=%d ran=%q out=%q, want no row", rc, w.ran, out)
	}
	if rc, out, _ := w.runVisual(w.wt, front); rc != 0 || len(w.ran) != 2 || !strings.HasPrefix(w.ran[0], "{ map "+front+" fb\n") || w.ran[1] != "pw a.spec" {
		t.Fatalf("passed: rc=%d ran=%q out=%q, want the row on its specs", rc, w.ran, out)
	}
}

// The row runs on the specs its `specs` row mapped, for a `ui paths` diff and
// for one git cannot answer.
func TestRunVisualRowRunsTheMappedSpecs(t *testing.T) {
	for _, tc := range []struct {
		name string
		diff core.Result
	}{{"ui diff", ok("web/a.tsx\x00")}, {"diff fails", fail(128, "")}} {
		t.Run(tc.name, func(t *testing.T) {
			w := rvlSetup(t, nil)
			w.visual(t, visualCfg, "web/a.tsx")
			w.fx.Answers["git -c core.quotePath=false -C "+w.wt+" diff -z --no-renames --name-only kb..HEAD"] = tc.diff
			w.commands(t, func(s string) (string, int) {
				if strings.HasPrefix(s, "{ map ") {
					return "a.spec b.spec\n", 0
				}
				return "", 0
			})
			rc, out, _ := w.runVisual(w.wt)
			if rc != 0 || !strings.Contains(out, "- `pw a.spec b.spec` — exit 0") {
				t.Fatalf("rc=%d out=%q", rc, out)
			}
			if !strings.HasPrefix(w.ran[0], "{ map "+w.wt+" kb\n} 2>") {
				t.Errorf("specs row ran as %q", w.ran[0])
			}
		})
	}
}

// A failing `specs` row fails the section and runs no `verify` row; one that
// maps nothing runs none and passes.
func TestRunVisualSpecsRow(t *testing.T) {
	for _, tc := range []struct {
		name, out, want string
		rc, specsRC     int
	}{
		{"failing", "", "- `map ", 1, 1},
		{"maps nothing", "", "exit 0, mapped no spec", 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := rvlSetup(t, nil)
			w.visual(t, visualCfg, "web/a.tsx")
			w.commands(t, func(s string) (string, int) { return tc.out, tc.specsRC })
			rc, out, _ := w.runVisual(w.wt)
			if rc != tc.rc || !strings.Contains(out, tc.want) || len(w.ran) != 1 {
				t.Fatalf("rc=%d out=%q ran=%q, want %d with %q and only the specs row", rc, out, w.ran, tc.rc, tc.want)
			}
		})
	}
}

func TestRunVisualRowNotRun(t *testing.T) {
	cases := []struct {
		name, cfg, diff, want string // diff "" is a worktree with no merge base
		rc                    int
		decision              string
	}{
		{"decision skips it", visualCfg, "web/a.tsx", "- visual verify — not run: no `verify` row", 0, `{"visual":{"verify":"skipped"}}`},
		{"no ui change", visualCfg, "README.md", "- visual verify — not run: no `verify` row", 0, ""},
		{"no <specs> placeholder", strings.Replace(visualCfg, "pw <specs>", "pw", 1), "web/a.tsx", "has no <specs> placeholder", 1, ""},
		{"no specs row", strings.TrimSuffix(visualCfg, visualSpecs), "web/a.tsx", "- visual verify — not run: no `specs` row;", 0, ""},
		{"no merge base", visualCfg, "", "- visual verify — not run: no merge base", 1, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := rvlSetup(t, nil)
			w.visual(t, tc.cfg, tc.diff)
			if tc.diff == "" {
				w.fx.Answers["git -C "+w.wt+" merge-base HEAD origin/main"] = fail(1, "")
			}
			if tc.decision != "" {
				guardtest.WriteFile(t, filepath.Join(core.ChangeRoot(w.wt, "ch"), "decision.json"), tc.decision)
			}
			w.commands(t, func(string) (string, int) { t.Error("a command ran"); return "", 0 })
			if rc, out, _ := w.runVisual(w.wt); rc != tc.rc || !strings.Contains(out, tc.want) {
				t.Fatalf("rc=%d out=%q, want %d with %q", rc, out, tc.rc, tc.want)
			}
		})
	}
}

// A `regression_checkout` runs the `specs` and `verify` rows from that
// checkout's worktree on the worktree's branch, not from the worktree.
func TestRunVisualRowsRunFromTheRegressionCheckout(t *testing.T) {
	w := rvlSetup(t, nil)
	rc, rcwt := t.TempDir(), t.TempDir()
	w.visual(t, visualCfg+"  regression_checkout: "+rc+"\n", "web/a.tsx")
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
	if code, out, _ := w.runVisual(w.wt); code != 0 || !strings.Contains(out, "- `pw a.spec` — exit 0") {
		t.Fatalf("rc=%d out=%q", code, out)
	}
	if !slices.Equal(dirs, []string{rcwt, rcwt}) {
		t.Errorf("rows ran from %q, want both from the regression worktree %s", dirs, rcwt)
	}
	if want := "PWD=" + rcwt; len(pwds) != 2 || pwds[len(pwds)-1] != want {
		t.Errorf("PWD %q, want %s", pwds, want)
	}
}

// A `regression_checkout` holding no worktree on the branch fails the section
// and runs no row.
func TestRunVisualRegressionCheckoutWithoutWorktree(t *testing.T) {
	w := rvlSetup(t, nil)
	rc := t.TempDir()
	w.visual(t, visualCfg+"  regression_checkout: "+rc+"\n", "web/a.tsx")
	w.fx.Answers["git -C "+rc+" worktree list --porcelain"] = ok("worktree " + rc + "\nbranch refs/heads/other\n")
	w.commands(t, func(string) (string, int) { t.Error("a command ran"); return "", 0 })
	code, out, _ := w.runVisual(w.wt)
	if code != 1 || !strings.Contains(out, "`regression_checkout` "+rc+" holds no worktree on this branch") || !strings.Contains(out, "failing: `pw <specs>` — visual") {
		t.Fatalf("rc=%d out=%q", code, out)
	}
}

// A `regression_checkout` whose worktrees cannot be listed is refused by name.
func TestRunVisualRegressionCheckoutUnlistable(t *testing.T) {
	w := rvlSetup(t, nil)
	rc := t.TempDir()
	w.visual(t, visualCfg+"  regression_checkout: "+rc+"\n", "web/a.tsx")
	w.fx.Answers["git -C "+rc+" worktree list --porcelain"] = core.Result{Code: 128}
	w.commands(t, func(string) (string, int) { t.Error("a command ran"); return "", 0 })
	if code, out, _ := w.runVisual(w.wt); code != 1 || !strings.Contains(out, "`regression_checkout` "+rc+": cannot list its worktrees") {
		t.Fatalf("rc=%d out=%q", code, out)
	}
}

// -full runs the whole row from the worktree, no `specs` row, with
// FLOW_VERIFY_FULL=1; its failure fails the run.
func TestRunVisualFullRunsTheWholeRow(t *testing.T) {
	w := rvlSetup(t, nil)
	w.visual(t, visualCfg, "web/a.tsx")
	var dirs []string
	code := 0
	old := rgtExec
	rgtExec = func(cmd *rgtCmd) int {
		dirs = append(dirs, cmd.Dir)
		if !slices.Contains(cmd.Env, "FLOW_VERIFY_FULL=1") {
			t.Errorf("env %q lacks FLOW_VERIFY_FULL=1", cmd.Env)
		}
		return code
	}
	t.Cleanup(func() { rgtExec = old })
	if rc, out, _ := w.runVisual("-full", w.wt); rc != 0 || !strings.Contains(out, "- `pw ` — exit 0") || !slices.Equal(dirs, []string{w.wt}) {
		t.Fatalf("rc=%d out=%q dirs=%q, want the whole row from the worktree", rc, out, dirs)
	}
	code = 1
	if rc, out, _ := w.runVisual("-full", w.wt); rc != 1 || !strings.Contains(out, "VERDICT: FAIL\n  failing: `pw ` — visual\n") {
		t.Fatalf("failing: rc=%d out=%q, want 1 and a FAIL verdict", rc, out)
	}
}

// A passing row on mapped specs is not run again for the change while every
// worktree's HEAD holds; a moved HEAD runs it again.
func TestRunVisualRunsOncePerChange(t *testing.T) {
	w := rvlSetup(t, nil)
	w.visual(t, visualCfg, "web/a.tsx")
	w.commands(t, func(s string) (string, int) {
		if strings.HasPrefix(s, "{ map ") {
			return "a.spec\n", 0
		}
		return "", 0
	})
	other := t.TempDir()
	w.diff(other, "ob", "README.md")
	w.fx.Answers["git -C "+other+" rev-parse --path-format=absolute --git-common-dir"] = ok("/repos/other/.git\n")
	w.fx.Answers["git -C "+other+" rev-parse -q --verify HEAD"] = ok("o1\n")
	w.fx.Answers["git -C "+other+" status --porcelain --untracked-files=all"] = ok("")
	rows := func() (n int) {
		for _, s := range w.ran {
			if strings.HasPrefix(s, "pw ") {
				n++
			}
		}
		return n
	}
	if rc, out, _ := w.runVisual(w.wt, other); rc != 0 || rows() != 1 {
		t.Fatalf("first: rc=%d rows=%d out=%q", rc, rows(), out)
	}
	if rc, out, _ := w.runVisual(w.wt, other); rc != 0 || rows() != 1 || !strings.Contains(out, "- visual verify — skipped, green for this change at these HEADs") {
		t.Fatalf("second: rc=%d rows=%d out=%q, want skipped", rc, rows(), out)
	}
	for i, moved := range []string{w.wt, other} {
		w.fx.Answers["git -C "+moved+" rev-parse -q --verify HEAD"] = ok("h2\n")
		if rc, out, _ := w.runVisual(w.wt, other); rc != 0 || rows() != 2+i {
			t.Fatalf("moved HEAD of worktree %d: rc=%d rows=%d out=%q, want the row again", i, rc, rows(), out)
		}
	}
}

// A failing row, or one on a dirty tree, records nothing: the next tail runs
// it. The failing one fails each run.
func TestRunVisualRecordsOnlyACleanPass(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status string
		rc     int
	}{{"failing row", "", 1}, {"dirty tree", " M web/a.tsx\n", 0}} {
		t.Run(tc.name, func(t *testing.T) {
			w := rvlSetup(t, nil)
			w.visual(t, visualCfg, "web/a.tsx")
			w.fx.Answers["git -C "+w.wt+" status --porcelain --untracked-files=all"] = ok(tc.status)
			w.commands(t, func(s string) (string, int) {
				if strings.HasPrefix(s, "{ map ") {
					return "a.spec\n", 0
				}
				return "", tc.rc
			})
			for range 2 {
				if rc, out, _ := w.runVisual(w.wt); rc != tc.rc || strings.Contains(out, "VERDICT: FAIL\n  failing: `pw a.spec` — visual\n") != (tc.rc != 0) {
					t.Fatalf("rc=%d out=%q, want %d and a FAIL verdict only when failing", rc, out, tc.rc)
				}
			}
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
func TestRunVisualRecordsNothingWhenATreeMoves(t *testing.T) {
	w := rvlSetup(t, nil)
	w.visual(t, visualCfg, "web/a.tsx")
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
	w.runVisual(w.wt)
	w.fx.Answers[head] = ok("h1\n")
	w.runVisual(w.wt)
	if n != 2 {
		t.Fatalf("row ran %d times, want 2", n)
	}
}
