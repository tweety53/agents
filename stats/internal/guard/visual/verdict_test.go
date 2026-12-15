package visual

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tweety53/agents/stats/internal/guard/core"
	"github.com/tweety53/agents/stats/internal/guard/guardtest"
)

// vvFake answers HEAD and the verdict's git path for each worktree.
func vvFake(heads map[string]string) *guardtest.FakeExec {
	fx := &guardtest.FakeExec{Answers: map[string]core.Result{}}
	for wt, h := range heads {
		fx.Answers["git -C "+wt+" rev-parse HEAD"] = ok(h + "\n")
		fx.Answers["git -C "+wt+" rev-parse --git-path flow-visual-verdict"] = ok("verdict\n")
	}
	return fx
}

func TestVisualVerdictUsage(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{{}, {"-change"}, {"-change", "-x", "wt"}, {"-x"}, {"wt", "bogus"}, {"wt", "fail"}, {"wt", "pass", "x"}, {"wt", "check", "x"}} {
		if rc, _, errOut := runGuard("visual-verdict", args, fakeEnv("/", vvFake(nil))); rc != 2 || !strings.Contains(errOut, "usage:") {
			t.Errorf("%q: rc=%d stderr=%q, want 2 usage", args, rc, errOut)
		}
	}
}

// With no visual section the worktree alone is covered: pass, check, a
// moved HEAD, fail, and an unreadable or missing stamp.
func TestVisualVerdictLifecycle(t *testing.T) {
	t.Parallel()
	wt := t.TempDir()
	fx := vvFake(map[string]string{wt: "aaa"})
	env := fakeEnv("/", fx)
	stamp := filepath.Join(wt, "verdict")
	check := func(want int, wantOut string) {
		t.Helper()
		rc, out, errOut := runGuard("visual-verdict", []string{wt}, env)
		if rc != want || !strings.Contains(out+errOut, wantOut) {
			t.Fatalf("check: rc=%d out=%q, want %d with %q", rc, out+errOut, want, wantOut)
		}
	}
	check(1, "MISSING")
	if rc, out, _ := runGuard("visual-verdict", []string{wt, "pass"}, env); rc != 0 || out != "VISUAL-VERDICT: PASS aaa "+wt+"\n" {
		t.Fatalf("pass: rc=%d out=%q", rc, out)
	}
	check(0, "PASS aaa")
	fx.Answers["git -C "+wt+" rev-parse HEAD"] = ok("bbb\n")
	check(1, "STALE — "+wt+" recorded at aaa, HEAD is bbb")
	if rc, out, _ := runGuard("visual-verdict", []string{wt, "fail", "home", "list"}, env); rc != 1 || !strings.Contains(out, "FAIL bbb "+wt+" (home, list)") {
		t.Fatalf("fail: rc=%d out=%q", rc, out)
	}
	check(1, "VISUAL-VERDICT: FAIL "+wt+" (home, list)")
	guardtest.WriteFile(t, stamp, "{")
	check(1, "UNREADABLE")
}

func TestVisualVerdictGitFailure(t *testing.T) {
	t.Parallel()
	wt := t.TempDir()
	fx := vvFake(nil)
	if rc, _, errOut := runGuard("visual-verdict", []string{wt, "pass"}, fakeEnv("/", fx)); rc != 2 || !strings.Contains(errOut, "cannot resolve HEAD") {
		t.Fatalf("rc=%d stderr=%q, want 2", rc, errOut)
	}
	fx.Answers["git -C "+wt+" rev-parse HEAD"] = ok("aaa\n")
	if rc, _, errOut := runGuard("visual-verdict", []string{wt, "pass"}, fakeEnv("/", fx)); rc != 2 || !strings.Contains(errOut, "cannot resolve git-path") {
		t.Fatalf("rc=%d stderr=%q, want 2", rc, errOut)
	}
}

// vvConfigured is a canonical worktree declaring `ui paths` and a change
// whose `flow state` record names it and a sibling, both with a base.
func vvConfigured(t *testing.T) (canon, sibling string, fx *guardtest.FakeExec, env core.Env) {
	t.Helper()
	canon, sibling = t.TempDir(), t.TempDir()
	guardtest.WriteFile(t, filepath.Join(canon, ".flow", "project.md"), vtMinimal+"\n")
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
	guardtest.WriteFile(t, filepath.Join(canon, ".flow", "project.md"), vtSection("`front/**`")+"\n")
	if rc, out, _ := runGuard("visual-verdict", []string{"-change", "ch", canon, "pass"}, env); rc != 0 || out != "VISUAL-VERDICT: PASS s1 "+sibling+"\n" {
		t.Fatalf("sibling UI diff: rc=%d out=%q, want the sibling alone stamped", rc, out)
	}

	delete(fx.Answers, sibDiff)
	if rc, out, _ := runGuard("visual-verdict", []string{"-change", "ch", canon, "pass"}, env); rc != 0 || !strings.Contains(out, "PASS s1 "+sibling) {
		t.Fatalf("unanswerable sibling diff: rc=%d out=%q, want it covered", rc, out)
	}
	if _, err := os.Stat(filepath.Join(canon, "verdict")); err == nil {
		t.Fatal("the canonical worktree, with no UI diff, was stamped")
	}
}
