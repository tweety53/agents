package visual

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/tweety53/agents/stats/internal/guard/core"
	"github.com/tweety53/agents/stats/internal/guard/guardtest"
)

// vvFake answers HEAD for each worktree, on the branch of change ch.
func vvFake(heads map[string]string) *guardtest.FakeExec {
	fx := &guardtest.FakeExec{Answers: map[string]core.Result{}}
	for wt, h := range heads {
		fx.Answers["git -C "+wt+" symbolic-ref --quiet --short HEAD"] = ok("flow/ch\n")
		fx.Answers["git -C "+wt+" rev-parse HEAD"] = ok(h + "\n")
	}
	return fx
}

// vvReport writes change ch's verifier report visual-verify-<key> into canon, with
// lines after its status.
func vvReport(t *testing.T, canon, key, status string, lines ...string) {
	t.Helper()
	body := "# Report\n\n## Verdict\n- status: " + status + "\n"
	for _, l := range lines {
		body += "- " + l + "\n"
	}
	guardtest.WriteFile(t, filepath.Join(core.ChangeRoot(canon, "ch"), "verify-report-visual-verify-"+key+".md"), body+"\n## Items\n- status: PASS\n")
}

func TestVisualVerdictUsage(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{{}, {"-change"}, {"-change", "-x", "wt"}, {"-change", "../ch", "wt"}, {"-x"}, {"wt", "bogus"}, {"wt", "pass"}, {"wt", "fail", "home"}, {"wt", "check", "x"}} {
		if rc, _, errOut := runGuard("visual-verdict", args, fakeEnv("/", vvFake(nil))); rc != 2 || !strings.Contains(errOut, "usage:") {
			t.Errorf("%q: rc=%d stderr=%q, want 2 usage", args, rc, errOut)
		}
	}
}

// The latest round alone decides: whole, every report a PASS, and at HEAD.
func TestVisualVerdictReadsTheVerifierReports(t *testing.T) {
	t.Parallel()
	head := strings.Repeat("a", 40)
	at := "head: " + head
	for _, tc := range []struct {
		name    string
		reports [][]string // key, status, further verdict lines
		want    string     // "" is a PASS
	}{
		{"no report", nil, "MISSING"},
		{"pass at HEAD", [][]string{{"1", "PASS", at}}, ""},
		{"pass naming no head", [][]string{{"1", "PASS"}}, "STALE"},
		{"pass at another head", [][]string{{"1", "PASS", "head: " + strings.Repeat("b", 40)}}, "STALE"},
		{"fail", [][]string{{"9", "PASS", at}, {"10", "FAIL", at}}, "FAIL — verify-report-visual-verify-10.md"},
		{"earlier fail, then a pass", [][]string{{"1", "FAIL", at}, {"2", "PASS", at}}, ""},
		{"earlier round missing a batch, then a pass", [][]string{{"1-1of2", "FAIL", at}, {"2", "PASS", at}}, ""},
		{"no status", [][]string{{"1", "", at}}, "NO STATUS"},
		{"failing batch", [][]string{{"1-1of2", "FAIL", at}, {"1-2of2", "PASS", at}}, "FAIL — verify-report-visual-verify-1-1of2.md"},
		{"batch at another head", [][]string{{"1-1of2", "PASS", at}, {"1-2of2", "PASS", "head: " + strings.Repeat("b", 40)}}, "STALE — verify-report-visual-verify-1-2of2.md"},
		{"split round", [][]string{{"1-gymie-s1of2", "PASS", at}, {"1-gymie-s2of2", "PASS", at}}, ""},
		{"split round missing a batch", [][]string{{"1-1of2", "PASS", at}}, "INCOMPLETE ROUND"},
		{"split round with a batch past the count", [][]string{{"1-1of2", "PASS", at}, {"1-3of2", "PASS", at}}, "INCOMPLETE ROUND"},
		{"split round naming a batch twice", [][]string{{"1-a-1of2", "PASS", at}, {"1-b-1of2", "PASS", at}}, "INCOMPLETE ROUND"},
		{"split round without a count", [][]string{{"1-1", "PASS", at}}, "INCOMPLETE ROUND"},
		{"suffixed fail after a pass", [][]string{{"2", "PASS", at}, {"3-gymie-s1of2", "FAIL", at}}, "FAIL"},
		{"report naming no round", [][]string{{"1", "PASS", at}, {"final", "FAIL", at}}, "UNREADABLE"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			wt := t.TempDir()
			for _, r := range tc.reports {
				vvReport(t, wt, r[0], r[1], r[2:]...)
			}
			want, rcWant := tc.want, 1
			if want == "" {
				want, rcWant = "PASS "+head+" "+wt, 0
			}
			rc, out, errOut := runGuard("visual-verdict", []string{wt}, fakeEnv("/", vvFake(map[string]string{wt: head})))
			if rc != rcWant || !strings.Contains(out+errOut, want) {
				t.Fatalf("rc=%d out=%q, want %d with %q", rc, out+errOut, rcWant, want)
			}
		})
	}
}

// With -change omitted the reports are those of the change the worktree's
// branch names; a branch naming none is a usage error.
func TestVisualVerdictWithoutChange(t *testing.T) {
	t.Parallel()
	head := strings.Repeat("a", 40)
	for _, tc := range []struct {
		name   string
		branch core.Result
		rc     int
		want   string
	}{
		{"change branch", ok("flow/ch\n"), 0, "PASS " + head},
		{"another change's branch", ok("flow/other\n"), 1, "MISSING"},
		{"main", ok("main\n"), 2, "usage:"},
		{"task worktree", ok("ch-t1\n"), 2, "usage:"},
		{"detached HEAD", fail(1, ""), 2, "usage:"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			wt := t.TempDir()
			vvReport(t, wt, "1", "PASS", "head: "+head)
			fx := vvFake(map[string]string{wt: head})
			fx.Answers["git -C "+wt+" symbolic-ref --quiet --short HEAD"] = tc.branch
			rc, out, errOut := runGuard("visual-verdict", []string{wt}, fakeEnv("/", fx))
			if rc != tc.rc || !strings.Contains(out+errOut, tc.want) {
				t.Fatalf("rc=%d out=%q, want %d with %q", rc, out+errOut, tc.rc, tc.want)
			}
		})
	}
}

func TestVisualVerdictGitFailure(t *testing.T) {
	t.Parallel()
	wt := t.TempDir()
	if rc, _, errOut := runGuard("visual-verdict", []string{"-change", "ch", wt}, fakeEnv("/", vvFake(nil))); rc != 2 || !strings.Contains(errOut, "cannot resolve HEAD") {
		t.Fatalf("rc=%d stderr=%q, want 2", rc, errOut)
	}
}

func TestVisualVerdictRefusesBrokenSettings(t *testing.T) {
	t.Parallel()
	for _, tc := range brokenSettings {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			canon, _, _, env := vvConfigured(t)
			vvReport(t, canon, "1", "PASS", "head: "+strings.Repeat("a", 40))
			breakSettings(t, canon, tc.file, tc.body)
			if rc, out, errOut := runGuard("visual-verdict", []string{"-change", "ch", canon}, env); rc != 2 || out != "" || !strings.Contains(errOut, tc.want) {
				t.Fatalf("rc=%d stdout=%q stderr=%q, want 2 with %q", rc, out, errOut, tc.want)
			}
		})
	}
}

// vvConfigured is a canonical worktree declaring `ui paths` and a change
// whose `flow state` record names it and a sibling, both with a base.
func vvConfigured(t *testing.T) (canon, sibling string, fx *guardtest.FakeExec, env core.Env) {
	t.Helper()
	canon, sibling = t.TempDir(), t.TempDir()
	guardtest.WriteFile(t, filepath.Join(canon, ".flow", "project.yaml"), vtMinimal)
	bin := fakeBin(t, "flow")
	fx = vvFake(map[string]string{canon: "c1", sibling: "s1"})
	fx.Answers[bin+"/flow state get -C "+canon+" ch"] = ok(`{"worktrees":{"` + canon + `":"cb","` + sibling + `":"sb"}}`)
	fx.Answers["git -c core.quotePath=false -C "+canon+" diff -z --no-renames --name-only cb..HEAD"] = ok("README.md\x00")
	fx.Answers["git -C "+sibling+" rev-parse --path-format=absolute --git-common-dir"] = ok("/repos/front/.git\n")
	return canon, sibling, fx, fakeEnv("/", fx, "PATH="+bin)
}

// A configured change covers each worktree whose diff touches `ui paths`,
// a sibling's paths prefixed by its repository name, and one whose diff
// cannot be answered.
func TestVisualVerdictCoversWorktreesWithAUIDiff(t *testing.T) {
	t.Parallel()
	canon, sibling, fx, env := vvConfigured(t)
	sibDiff := "git -c core.quotePath=false -C " + sibling + " diff -z --no-renames --name-only sb..HEAD"

	fx.Answers[sibDiff] = ok("stats/web/src/App.tsx\x00")
	if rc, out, _ := runGuard("visual-verdict", []string{"-change", "ch", canon}, env); rc != 0 || !strings.Contains(out, "no change worktree's diff touches") {
		t.Fatalf("no UI diff: rc=%d out=%q, want a trivial PASS", rc, out)
	}

	fx.Answers[sibDiff] = ok("stats/web/src/App.tsx\x00")
	guardtest.WriteFile(t, filepath.Join(canon, ".flow", "project.yaml"), vtSection("front/**"))
	verified := strings.Repeat("a", 40)
	vvReport(t, canon, "1", "PASS", "head: "+verified)
	since := "git -c core.quotePath=false -C " + sibling + " diff -z --no-renames --name-only " + verified + "..HEAD"
	check := func(want int, wantOut string) {
		t.Helper()
		rc, out, errOut := runGuard("visual-verdict", []string{"-change", "ch", canon}, env)
		if rc != want || !strings.Contains(out+errOut, wantOut) || strings.Contains(out+errOut, " "+canon+"\n") {
			t.Fatalf("rc=%d out=%q, want %d with %q for the sibling alone", rc, out+errOut, want, wantOut)
		}
	}
	fx.Answers[since] = ok("src/App.kt\x00")
	check(1, "STALE")

	// A later commit off `ui paths` keeps the verdict.
	guardtest.WriteFile(t, filepath.Join(canon, ".flow", "project.yaml"), vtSection("front/stats/**"))
	fx.Answers[since] = ok("README.md\x00")
	check(0, "PASS s1 "+sibling)

	delete(fx.Answers, sibDiff)
	check(0, "PASS s1 "+sibling)
	delete(fx.Answers, since)
	check(1, "STALE")
}

// With no state record the verdict covers the canonical worktree alone, a
// same-named worktree of another repository beside it left out. A record that
// cannot be read is no verdict.
func TestVisualVerdictWithoutARecord(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	canon, sibling := filepath.Join(root, "a-worktrees", "ch"), filepath.Join(root, "b-worktrees", "ch")
	guardtest.WriteFile(t, filepath.Join(canon, ".flow", "project.yaml"), vtMinimal)
	guardtest.WriteFile(t, filepath.Join(sibling, "x"), "")
	head := strings.Repeat("a", 40)
	vvReport(t, canon, "1", "PASS", "head: "+head)
	bin := fakeBin(t, "flow")
	fx := vvFake(map[string]string{canon: head})
	env := fakeEnv("/", fx, "PATH="+bin)
	get := bin + "/flow state get -C " + canon + " ch"
	fx.Answers[get] = fail(1, "flow: no state recorded for a/ch\n")
	rc, out, errOut := runGuard("visual-verdict", []string{"-change", "ch", canon}, env)
	if rc != 0 || !strings.Contains(out, "PASS "+head+" "+canon) || strings.Contains(out+errOut, sibling) {
		t.Fatalf("rc=%d stdout=%q stderr=%q, want a PASS for the canonical worktree alone", rc, out, errOut)
	}
	fx.Answers[get] = fail(1, "flow: store unreachable\n")
	if rc, out, errOut := runGuard("visual-verdict", []string{"-change", "ch", canon}, env); rc != 2 || out != "" || !strings.Contains(errOut, "store unreachable") {
		t.Fatalf("store unreachable: rc=%d stdout=%q stderr=%q, want 2 with flow's stderr", rc, out, errOut)
	}
}
