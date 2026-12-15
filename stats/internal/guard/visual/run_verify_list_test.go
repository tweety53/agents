package visual

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/tweety53/agents/stats/internal/guard/core"
	"github.com/tweety53/agents/stats/internal/guard/guardtest"
	"github.com/tweety53/agents/stats/internal/smoke"
)

// TestRunVerifyListRecordsNoDispatchRow: a lint or test run is no agent
// dispatch. Given a change -- alone, or in the legacy five-argument form an
// older skill passes -- the list records no dispatch row and names the change
// on its own guard run (core.RecordChange).
// smoke: core — lint and test runs record no dispatch row
func TestRunVerifyListRecordsNoDispatchRow(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	log := filepath.Join(dir, "calls")
	guardtest.WriteExec(t, filepath.Join(dir, "flow"), "#!/bin/sh\n[ \"$1\" = state ] && exit 0\necho \"flow $*\" >> "+log+"\n")
	wt, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	guardtest.WriteFile(t, filepath.Join(wt, ".flow/project.md"), "## test\n\n```bash\ntrue\n```\n")
	environ := append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"))
	getenv := func(k string) string {
		for i := len(environ) - 1; i >= 0; i-- {
			if v, ok := strings.CutPrefix(environ[i], k+"="); ok {
				return v
			}
		}
		return ""
	}
	for _, tc := range []struct {
		args   []string
		change string
	}{
		{[]string{wt, "test"}, ""},
		{[]string{wt, "test", "kan-1"}, "kan-1"},
		{[]string{wt, "test", "kan-1", wt}, "kan-1"},
		{[]string{wt, "test", "kan-1", "verify", "mf-k1", "opus", "low"}, "kan-1"},
		{[]string{wt, "test", "kan-1", "verify", "-", "opus", "low", wt}, "kan-1"},
	} {
		os.Remove(log)
		reasons := &core.Reasons{}
		var o, e bytes.Buffer
		rc := RunVerifyList(tc.args, core.Env{Getenv: getenv, Environ: func() []string { return environ }, Dir: wt, Reasons: reasons}, &o, &e)
		calls, _ := os.ReadFile(log)
		if rc != 0 || strings.Contains(string(calls), "dispatch") || reasons.Change() != tc.change {
			t.Errorf("%v: exit %d, change %q (want %q), flow calls:\n%s%s", tc.args[2:], rc, reasons.Change(), tc.change, calls, e.String())
		}
	}
	for _, args := range [][]string{{wt, "test", "kan-1", "verify", "mf-k1"}, {wt, "test", "kan-1", "verify", "mf-k1", "opus", "low", wt, "extra"}} {
		var o, e bytes.Buffer
		if rc := RunVerifyList(args, core.Env{Getenv: getenv, Environ: func() []string { return environ }, Dir: wt}, &o, &e); rc != 2 {
			t.Errorf("%v: exit %d, want 2 (usage)", args[2:], rc)
		}
	}
}

// TestRunVerifyListSurvivesAClosedStdout pins decision f6-ignore-sigpipe
// (kan-1037): with stdout a pipe whose reader is gone (`| head`), the list is
// not killed by SIGPIPE and still exits 0 once its commands ran. The guard runs in a
// child copy of this test binary, since SIGPIPE ends its process.
func TestRunVerifyListSurvivesAClosedStdout(t *testing.T) {
	smoke.Heavy(t)
	t.Parallel()
	if wt := os.Getenv("RVL_SIGPIPE_WT"); wt != "" {
		os.Exit(RunVerifyList([]string{wt, "test", "kan-1", "verify", "mf-k1", "opus", "low"},
			core.Env{Getenv: os.Getenv, Environ: os.Environ, Dir: wt}, os.Stdout, os.Stderr))
	}
	dir := t.TempDir()
	guardtest.WriteExec(t, filepath.Join(dir, "flow"), "#!/bin/sh\nexit 0\n")
	wt, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	guardtest.WriteFile(t, filepath.Join(wt, ".flow/project.md"), "## test\n\n```bash\nseq 1 200000\ntrue\n```\n")
	guardtest.FixtureRepo(t, wt, guardtest.RepoShape{})
	for _, args := range [][]string{{"add", "-A"}, {"commit", "-q", "-m", "one"}} {
		if out, err := exec.Command(guardtest.FixtureGit, append([]string{"-C", wt, "-c", "user.name=t", "-c", "user.email=t@t"}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	r.Close()
	cmd := exec.Command(os.Args[0], "-test.run=^TestRunVerifyListSurvivesAClosedStdout$")
	cmd.Env = append(os.Environ(), "RVL_SIGPIPE_WT="+wt,
		"PATH="+dir+":"+os.Getenv("PATH"))
	var stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = w, &stderr
	err = cmd.Run()
	w.Close()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		if ws := exit.Sys().(syscall.WaitStatus); ws.Signaled() {
			t.Fatalf("run-verify-list died of %v; stderr %q", ws.Signal(), stderr.String())
		}
	}
	if err != nil {
		t.Errorf("err %v, want exit 0; stderr %q", err, stderr.String())
	}
}

// TestRunVerifyListKeepsSIGPIPEForCommands pins decision f6-ignore-sigpipe's
// Notify form: a list command's pipeline producer still dies of SIGPIPE (141),
// which an inherited signal.Ignore would turn into an EPIPE write error.
func TestRunVerifyListKeepsSIGPIPEForCommands(t *testing.T) {
	wt, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	guardtest.WriteFile(t, filepath.Join(wt, ".flow/project.md"), "## test\n\n```bash\nbash -c 'yes | head -1 >/dev/null; test ${PIPESTATUS[0]} = 141'\n```\n")
	var out, errb bytes.Buffer
	if rc := RunVerifyList([]string{wt, "test"}, core.Env{Getenv: os.Getenv, Environ: os.Environ, Dir: wt}, &out, &errb); rc != 0 {
		t.Fatalf("rc %d, want 0: the producer did not die of SIGPIPE\nstdout:\n%s\nstderr:\n%s", rc, out.String(), errb.String())
	}
}

// rvlVisualRun runs RunVerifyList's list on a fresh seed→origin→wt fixture:
// a project whose `## lint` and `## test` lines `echo LIST-RAN`, with `ui
// paths` `web/src/**` and the given `verify` and `specs` rows, and a `work`
// branch committing file. decision, when set, is written to decision.json;
// noOrigin drops the remote, so the base does not resolve; checkout declares
// a `regression checkout` whose `work` worktree is appWT, unless noAppWT
// leaves that checkout with no worktree on the branch. It returns the exit
// code and stdout+stderr.
func rvlVisualRun(t *testing.T, list, verify, file, decision, specs string, noOrigin, checkout, noAppWT bool) (rc int, out, appWT string) {
	t.Helper()
	wt, appWT := rvlVisualSetup(t, verify, file, decision, specs, noOrigin, checkout, noAppWT)
	rc, out = rvlRunIn(t, wt, "", wt, list)
	return rc, out, appWT
}

// rvlRunIn runs run-verify-list with args from dir, path prepended to PATH
// when set, and returns its exit code and stdout+stderr. PATH never holds
// the real `flow`, whose record calls would write to the dev store: a test
// wanting one passes its stub's directory as path.
func rvlRunIn(t *testing.T, dir, path string, args ...string) (int, string) {
	t.Helper()
	return rvlRunEnv(t, dir, path, nil, args...)
}

// rvlOperator is the environment entry only the operator sets (THE
// OPERATOR'S SWITCH).
var rvlOperator = []string{rvlOperatorFull + "=1"}

// rvlRunEnv is rvlRunIn with extra appended to the environment, after the
// entries that make every run a default one no operator asked to widen.
func rvlRunEnv(t *testing.T, dir, path string, extra []string, args ...string) (int, string) {
	t.Helper()
	var bare []string
	for _, d := range filepath.SplitList(os.Getenv("PATH")) {
		if _, err := os.Stat(filepath.Join(d, "flow")); err != nil {
			bare = append(bare, d)
		}
	}
	if path != "" {
		bare = append([]string{path}, bare...)
	}
	// FLOW_VERIFY_FULL= last: every run through here is a default run,
	// whatever the process carries.
	environ := append(os.Environ(), "PATH="+strings.Join(bare, ":"), "FLOW_VERIFY_FULL=", rvlOperatorFull+"=")
	environ = append(environ, extra...)
	getenv := func(k string) string {
		for i := len(environ) - 1; i >= 0; i-- {
			if v, ok := strings.CutPrefix(environ[i], k+"="); ok {
				return v
			}
		}
		return ""
	}
	var o, e bytes.Buffer
	rc := RunVerifyList(args, core.Env{Getenv: getenv, Environ: func() []string { return environ }, Dir: dir}, &o, &e)
	return rc, o.String() + e.String()
}

// rvlGit runs git in dir with a fixed identity, failing the test on error.
func rvlGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := exec.Command(guardtest.FixtureGit, append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@t"}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// rvlVisualSetup builds rvlVisualRun's fixture and returns the worktree on
// branch `work` and the regression checkout's worktree path.
func rvlVisualSetup(t *testing.T, verify, file, decision, specs string, noOrigin, checkout, noAppWT bool) (wt, appWT string) {
	t.Helper()
	git := func(t *testing.T, dir string, args ...string) { t.Helper(); rvlGit(t, dir, args...) }
	project := func(verify, checkout, specs string) string {
		row, specsRow := "", ""
		if checkout != "" {
			row = "| `regression checkout` | `" + checkout + "` |\n"
		}
		if specs != "" {
			specsRow = "| `specs` | `" + specs + "` |\n"
		}
		return "## lint\n\n```bash\necho LIST-RAN\n```\n\n## test\n\n```bash\necho LIST-RAN\n```\n\n## visual verification\n\n| Setting | Value |\n|---------|-------|\n| `ui paths` | `web/src/**` |\n| `screenshots` | `web/tests/visual` |\n" + row + "\n| Command | Runs |\n|---------|------|\n| `verify` | `" + verify + "` |\n| `capture` | `true <spec>` |\n" + specsRow
	}
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	seed := filepath.Join(base, "seed")
	wt = filepath.Join(base, "wt")
	app := filepath.Join(base, "app")
	appWT = filepath.Join(base, "app-wt")
	checkoutPath := ""
	if checkout {
		checkoutPath = app
		guardtest.WriteFile(t, filepath.Join(app, "a"), "x\n")
		guardtest.FixtureRepo(t, app, guardtest.RepoShape{Branch: "main"})
		git(t, app, "add", "-A")
		git(t, app, "commit", "-q", "-m", "base")
		if !noAppWT {
			git(t, app, "worktree", "add", "-q", "-b", "work", appWT)
		}
	}
	guardtest.WriteFile(t, filepath.Join(seed, ".flow/project.md"), project(verify, checkoutPath, specs))
	guardtest.WriteFile(t, filepath.Join(seed, ".gitignore"), ".superpowers/\n")
	guardtest.FixtureRepo(t, seed, guardtest.RepoShape{Branch: "main"})
	git(t, seed, "add", "-A")
	git(t, seed, "commit", "-q", "-m", "base")
	if noOrigin {
		git(t, base, "clone", "-q", seed, wt)
		git(t, wt, "remote", "remove", "origin")
	} else {
		git(t, base, "clone", "-q", "--bare", seed, filepath.Join(base, "origin.git"))
		git(t, base, "clone", "-q", filepath.Join(base, "origin.git"), wt)
	}
	git(t, wt, "checkout", "-q", "-b", "work")
	guardtest.WriteFile(t, filepath.Join(wt, file), "x\n")
	git(t, wt, "add", "-A")
	git(t, wt, "commit", "-q", "-m", "change")
	if decision != "" {
		guardtest.WriteFile(t, filepath.Join(wt, ".superpowers/sdd/decision.json"), decision)
	}
	return wt, appWT
}

// TestRunVerifyListRunsTheVisualVerify pins verify-list-runs-visual: a `test`
// list ends with the `## visual verification` `verify` row when the branch's
// diff from its base touches `ui paths`, unless decision.json records the
// visual verify skipped; a `lint` list never runs it.
func TestRunVerifyListRunsTheVisualVerify(t *testing.T) {
	smoke.Heavy(t)
	t.Parallel()
	for _, tc := range []struct {
		name, verify, file, decision, list string
		specs, wantOut                     string
		noOrigin                           bool
		want                               int
		ran, checkout                      bool
	}{
		{"a ui change runs it", "echo VISUAL-RAN <specs>", "web/src/a.tsx", "", "test", "", "", false, 0, true, false},
		{"a failing visual verify fails the list", "false <specs>", "web/src/a.tsx", "", "test", "", "", false, 1, false, false},
		{"a skipped visual verify", "echo VISUAL-RAN <specs>", "web/src/a.tsx", `{"visual":{"verify":"skipped","reason":"r"}}`, "test", "", "", false, 0, false, false},
		{"a change outside ui paths", "echo VISUAL-RAN <specs>", "docs/a.md", "", "test", "", "", false, 0, false, false},
		{"an unresolved base runs it", "echo VISUAL-RAN <specs>", "web/src/a.tsx", "", "test", "", "", true, 0, true, false},
		{"a lint list never runs it", "echo VISUAL-RAN <specs>", "web/src/a.tsx", "", "lint", "", "", false, 0, false, false},
		{"a regression checkout runs it from the change's worktree of that repo", "echo VISUAL-RAN in $PWD <specs>", "web/src/a.tsx", "", "test", "", "", false, 0, true, true},
		// verify-list-runs-targeted: a `specs` row scopes the run, and never
		// falls back to the whole suite.
		{"specs scopes it to the mapped specs", "echo VISUAL-RAN [<specs>]", "web/src/a.tsx", "", "test", "test -d <frontend-root> && git rev-parse -q --verify <merge-base> >/dev/null && { echo a.spec.ts; echo b.spec.ts; }", "VISUAL-RAN [a.spec.ts b.spec.ts]", false, 0, true, false},
		{"specs notes on stderr never reach the list", "echo VISUAL-RAN [<specs>]", "web/src/a.tsx", "", "test", "echo 'note: shared rendering code -- no spec selected' >&2; echo a.spec.ts", "VISUAL-RAN [a.spec.ts]", false, 0, true, false},
		// THE SMOKE FALLBACK: the smoke set fills `<specs>` wherever no
		// selection can, and the row never runs with it empty.
		{"no specs row runs the smoke set", "echo VISUAL-RAN [<specs>]", "web/src/a.tsx", "", "test", "", "VISUAL-RAN [--grep @smoke]", false, 0, true, false},
		{"no specs row and an unresolved base runs the smoke set", "echo VISUAL-RAN [<specs>]", "web/src/a.tsx", "", "test", "", "VISUAL-RAN [--grep @smoke]", true, 0, true, false},
		{"specs mapping nothing runs the smoke set", "echo VISUAL-RAN [<specs>]", "web/src/a.tsx", "", "test", "true <frontend-root> <merge-base>", "VISUAL-RAN [--grep @smoke]", false, 0, true, false},
		{"a failing specs fails the list and runs the smoke set", "echo VISUAL-RAN [<specs>]", "web/src/a.tsx", "", "test", "exit 3", "VISUAL-RAN [--grep @smoke]", false, 1, true, false},
		{"specs with an unresolved base fails the list and runs the smoke set", "echo VISUAL-RAN [<specs>]", "web/src/a.tsx", "", "test", "echo a.spec.ts <merge-base>", "VISUAL-RAN [--grep @smoke]", true, 1, true, false},
		{"a verify cell with no <specs> is not run", "echo WHOLE", "web/src/a.tsx", "", "test", "", "no <specs> placeholder", false, 1, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rc, out, appWT := rvlVisualRun(t, tc.list, tc.verify, tc.file, tc.decision, tc.specs, tc.noOrigin, tc.checkout, false)
			if rc != tc.want {
				t.Fatalf("exit %d, want %d\n%s", rc, tc.want, out)
			}
			if strings.Contains(out, "VISUAL-RAN") != tc.ran {
				t.Fatalf("VISUAL-RAN printed = %v, want %v\n%s", !tc.ran, tc.ran, out)
			}
			if !strings.Contains(out, tc.wantOut) {
				t.Fatalf("output lacks %q\n%s", tc.wantOut, out)
			}
			if strings.Contains(out, "VISUAL-RAN []") || strings.Contains(out, "VISUAL-RAN \n") {
				t.Fatalf("the visual verify ran with <specs> empty\n%s", out)
			}
			if smoke := strings.Contains(out, "--grep @smoke"); smoke != strings.Contains(out, "runs the smoke set alone") {
				t.Fatalf("the smoke set ran = %v, and stderr does not say the same\n%s", smoke, out)
			}
			if tc.checkout && !strings.Contains(out, "VISUAL-RAN in "+appWT+" --grep @smoke\n") {
				t.Fatalf("the visual verify did not run from %s\n%s", appWT, out)
			}
			if tc.ran && strings.Index(out, "VISUAL-RAN") < strings.Index(out, "LIST-RAN") {
				t.Fatalf("the visual verify ran before the list\n%s", out)
			}
		})
	}
}

// TestRunVerifyListVisualList pins the kan-1052 self-review fix (F2): a
// `visual` list runs the `verify` row alone, under the conditions a `test`
// list's tail applies, never the `## lint` or `## test` commands, and prints a
// not-run line and exits 0 when those conditions skip it.
func TestRunVerifyListVisualList(t *testing.T) {
	smoke.Heavy(t)
	t.Parallel()
	for _, tc := range []struct {
		name, verify, file, decision string
		want                         int
		ran, notRun, noAppWT         bool
	}{
		{"a ui change runs the verify row alone", "echo VISUAL-RAN <specs>", "web/src/a.tsx", "", 0, true, false, false},
		{"a failing verify row fails the list", "false <specs>", "web/src/a.tsx", "", 1, false, false, false},
		{"a change outside ui paths runs nothing", "echo VISUAL-RAN <specs>", "docs/a.md", "", 0, false, true, false},
		{"a skipped visual verify runs nothing", "echo VISUAL-RAN <specs>", "web/src/a.tsx", `{"visual":{"verify":"skipped","reason":"r"}}`, 0, false, true, false},
		// kan-1052 self-review R1: /flow-fast and /flow-interactive create no
		// regression-checkout worktree; the row must never run from the main
		// checkout, against a build that is not the change's.
		{"a regression checkout with no worktree on the branch refuses", "echo VISUAL-RAN <specs>", "web/src/a.tsx", "", 1, false, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rc, out, _ := rvlVisualRun(t, "visual", tc.verify, tc.file, tc.decision, "", false, tc.noAppWT, tc.noAppWT)
			if rc != tc.want {
				t.Fatalf("exit %d, want %d\n%s", rc, tc.want, out)
			}
			if strings.Contains(out, "VISUAL-RAN") != tc.ran {
				t.Fatalf("VISUAL-RAN printed = %v, want %v\n%s", !tc.ran, tc.ran, out)
			}
			if strings.Contains(out, "LIST-RAN") {
				t.Fatalf("a visual list ran a lint or test command\n%s", out)
			}
			if strings.Contains(out, "- visual verify — not run") != tc.notRun {
				t.Fatalf("not-run line printed = %v, want %v\n%s", !tc.notRun, tc.notRun, out)
			}
		})
	}
}

// TestRunVerifyListTestListRefusesTheMainCheckout: a `test` list's visual
// tail never falls back to a `regression checkout`'s main checkout either --
// its `verify` row would stop and start that checkout's stack.
func TestRunVerifyListTestListRefusesTheMainCheckout(t *testing.T) {
	smoke.Heavy(t)
	t.Parallel()
	rc, out, _ := rvlVisualRun(t, "test", "echo VISUAL-RAN <specs>", "web/src/a.tsx", "", "", false, true, true)
	// The refused row is named on its failing: line; only an output line
	// opening with VISUAL-RAN is the row having run.
	ran := regexp.MustCompile(`(?m)^\s*VISUAL-RAN`).MatchString(out)
	if rc != 1 || ran || !strings.Contains(out, "holds no worktree on this branch") {
		t.Fatalf("exit %d, want 1 and a not-run line with no visual run\n%s", rc, out)
	}
}

// TestProjectTestListRunsGoSuitesOnACoreShare pins the kan-1052 self-review
// fix (F5): the `## test` list's suites run at once, so each Go suite's
// command runs under a third of the cores — both `-race` suites taking every
// core starved the SPA suite until a 235 ms vitest test passed its 5 s
// timeout. GOMAXPROCS alone is no share: `go test` also defaults -p to it,
// running that many test binaries at once, each on that many cores, so each
// line runs one package at a time (-p 1) -- with the default the SPA suite's
// first test still passed its 5 s timeout.
func TestProjectTestListRunsGoSuitesOnACoreShare(t *testing.T) {
	t.Parallel()
	const share = "GOMAXPROCS=$(( ($(getconf _NPROCESSORS_ONLN) + 2) / 3 )) go test -p 1 "
	b, err := os.ReadFile("../../../../.flow/project.md")
	if err != nil {
		t.Fatal(err)
	}
	_, sec, ok := strings.Cut(string(b), "\n## test\n")
	if !ok {
		t.Fatal(".flow/project.md has no `## test` section")
	}
	_, fence, ok := strings.Cut(sec, "```bash\n")
	if !ok {
		t.Fatal("`## test` has no ```bash fence")
	}
	fence, _, _ = strings.Cut(fence, "```")
	lines := strings.Split(fence, "\n")
	goLines := 0
	for _, line := range lines {
		if !strings.Contains(line, "go test ") {
			continue
		}
		goLines++
		if !strings.Contains(line, share) {
			t.Errorf("a Go line runs without the core share %q: %s", share, line)
		}
	}
	if goLines != 2 {
		t.Errorf("`## test` holds %d Go lines, want 2", goLines)
	}
}

// TestProjectTestListSelectsTheDefaultGoRun: the `## test` list's default run
// hands the Go packages to `rts go run`, which runs only the packages whose
// inputs changed since they last passed, and a plain `go test` line runs only
// under FLOW_VERIFY_FULL, where every package must run. rts learns a
// package's inputs from the files read while its tests run, so nothing else
// may read the worktree meanwhile: the SPA suite follows rts on its line, and
// every other line runs under FLOW_VERIFY_FULL alone.
func TestProjectTestListSelectsTheDefaultGoRun(t *testing.T) {
	t.Parallel()
	const full = `if [ -n "${FLOW_VERIFY_FULL:-}" ]; then `
	b, err := os.ReadFile("../../../../.flow/project.md")
	if err != nil {
		t.Fatal(err)
	}
	_, sec, ok := strings.Cut(string(b), "\n## test\n")
	if !ok {
		t.Fatal(".flow/project.md has no `## test` section")
	}
	_, fence, ok := strings.Cut(sec, "```bash\n")
	if !ok {
		t.Fatal("`## test` has no ```bash fence")
	}
	fence, _, _ = strings.Cut(fence, "```")
	defaults := 0
	for line := range strings.SplitSeq(fence, "\n") {
		if strings.TrimSpace(line) == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if !strings.HasPrefix(line, full) {
			t.Errorf("a line runs whatever FLOW_VERIFY_FULL says: %s", line)
			continue
		}
		_, byDefault, ok := strings.Cut(line, "; else ")
		if !ok {
			continue
		}
		defaults++
		if !strings.HasPrefix(byDefault, "rts go run ") || !strings.HasSuffix(byDefault, " && npm test; fi") {
			t.Errorf("the default run is not rts and then the SPA suite: %s", byDefault)
		}
		if strings.Contains(byDefault, "go test ") {
			t.Errorf("the default run calls `go test` itself: %s", byDefault)
		}
	}
	if defaults != 1 {
		t.Errorf("`## test` holds %d default runs, want 1", defaults)
	}
}

// TestRunVerifyListStampsGreen pins the kan-1081 self-review fix (F1): a
// `lint` list that exits 0 on a tree clean before and after it writes HEAD to
// the worktree's `flow-lint-green`, the evidence a landed request end reads;
// a failing or dirty run writes nothing. A `test` list does the same into
// `flow-test-green`. A list whose stamp names HEAD on a clean tree is skipped;
// an older stamp or a dirty tree runs it.
func TestRunVerifyListStampsGreen(t *testing.T) {
	t.Parallel()
	for _, list := range []string{"lint", "test"} {
		t.Run(list, func(t *testing.T) { stampsGreen(t, list) })
	}
}

func stampsGreen(t *testing.T, list string) {
	head := func(t *testing.T, d string) string {
		out, err := exec.Command("git", "-C", d, "rev-parse", "HEAD").Output()
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(out))
	}
	setup := func(t *testing.T, cmd string) (string, string) {
		wt, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		guardtest.WriteFile(t, filepath.Join(wt, ".flow/project.md"), "## "+list+"\n\n```bash\n"+cmd+"\n```\n")
		guardtest.FixtureRepo(t, wt, guardtest.RepoShape{})
		guardtest.GitRun(t, wt, "add", "-A")
		guardtest.GitRun(t, wt, "commit", "-qm", "a")
		out, err := exec.Command("git", "-C", wt, "rev-parse", "--path-format=absolute", "--git-path", "flow-"+list+"-green").Output()
		if err != nil {
			t.Fatal(err)
		}
		return wt, strings.TrimSpace(string(out))
	}
	environ := os.Environ()
	getenv := func(k string) string {
		for i := len(environ) - 1; i >= 0; i-- {
			if v, ok := strings.CutPrefix(environ[i], k+"="); ok {
				return v
			}
		}
		return ""
	}
	lint := func(wt string) (int, string) {
		var o, e bytes.Buffer
		rc := RunVerifyList([]string{wt, list}, core.Env{Getenv: getenv, Environ: func() []string { return environ }, Dir: wt}, &o, &e)
		return rc, o.String() + e.String()
	}
	stamp := func(f string) (string, bool) {
		b, err := os.ReadFile(f)
		return string(b), err == nil
	}
	t.Run("green", func(t *testing.T) {
		wt, f := setup(t, "true")
		rc, out := lint(wt)
		if got, ok := stamp(f); rc != 0 || !ok || got != head(t, wt)+"\n" {
			t.Fatalf("exit %d, stamp %q (%v), want %s\n%s", rc, got, ok, head(t, wt), out)
		}
	})
	t.Run("failing", func(t *testing.T) {
		wt, f := setup(t, "false")
		rc, _ := lint(wt)
		if _, ok := stamp(f); rc != 1 || ok {
			t.Fatalf("exit %d, stamp written %v; want exit 1, no stamp", rc, ok)
		}
	})
	t.Run("dirty", func(t *testing.T) {
		wt, f := setup(t, "true")
		guardtest.WriteFile(t, filepath.Join(wt, "untracked"), "x")
		rc, out := lint(wt)
		if _, ok := stamp(f); rc != 0 || ok {
			t.Fatalf("exit %d, stamp written %v; want exit 0, no stamp\n%s", rc, ok, out)
		}
	})
	t.Run("green at this HEAD is skipped", func(t *testing.T) {
		wt, f := setup(t, "touch ran")
		guardtest.WriteFile(t, f, head(t, wt)+"\n")
		rc, out := lint(wt)
		if _, err := os.Stat(filepath.Join(wt, "ran")); rc != 0 || err == nil || !strings.Contains(out, "skipped, green at this HEAD") {
			t.Fatalf("exit %d, ran %v; want exit 0, the list skipped\n%s", rc, err == nil, out)
		}
	})
	t.Run("green on a dirty tree is re-run", func(t *testing.T) {
		wt, f := setup(t, "touch ran")
		guardtest.WriteFile(t, f, head(t, wt)+"\n")
		guardtest.WriteFile(t, filepath.Join(wt, "untracked"), "x")
		rc, out := lint(wt)
		if _, err := os.Stat(filepath.Join(wt, "ran")); rc != 0 || err != nil {
			t.Fatalf("exit %d, ran %v; want the list run\n%s", rc, err == nil, out)
		}
	})
	t.Run("stale", func(t *testing.T) {
		wt, f := setup(t, "true")
		old := head(t, wt)
		guardtest.WriteFile(t, f, old+"\n")
		guardtest.GitRun(t, wt, "commit", "-q", "--allow-empty", "-m", "b")
		rc, out := lint(wt)
		if got, _ := stamp(f); rc != 0 || got != head(t, wt)+"\n" || got == old+"\n" {
			t.Fatalf("exit %d, stamp %q, want the newer %s\n%s", rc, got, head(t, wt), out)
		}
	})
}

// TestRunVerifyListRunsConcurrentLintTogether (request 72): a `lint` list's
// consecutive `# concurrent` commands run at once, an unannotated command runs
// alone after every earlier one exited and before any later one starts, the
// blocks print in list order, and one failure fails the list.
func TestRunVerifyListRunsConcurrentLintTogether(t *testing.T) {
	t.Parallel()
	wt, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	guardtest.WriteFile(t, filepath.Join(wt, ".flow/project.md"), "## lint\n\n```bash\n"+
		"# concurrent\nsleep 1; touch a; echo one\n"+
		"# concurrent\nsleep 1; touch b; echo two; exit 3\n"+
		"ls a b >/dev/null && touch m && echo three\n"+
		"# concurrent\ntest -e m && sleep 1 && echo four\n"+
		"# concurrent\ntest -e m && sleep 1 && echo five\n"+
		"```\n")
	start := time.Now()
	rc, out := rvlRunIn(t, wt, "", wt, "lint")
	took := time.Since(start)
	if rc != 1 {
		t.Errorf("exit %d, want 1 — a failing concurrent command fails the list\n%s", rc, out)
	}
	if took >= 3500*time.Millisecond {
		t.Errorf("took %v: four 1 s commands in two concurrent groups must take about 2 s, not 4 s\n%s", took, out)
	}
	want := []string{"exit 0\n  one", "exit 3\n  two", "exit 0\n  three", "exit 0\n  four", "exit 0\n  five"}
	at := 0
	for _, w := range want {
		i := strings.Index(out[at:], w)
		if i < 0 {
			t.Fatalf("block %q missing or out of list order\n%s", w, out)
		}
		at += i + len(w)
	}
}

// TestRunVerifyListClassifiesAFailingTestCommand: THE VERDICT — a failing
// `test` command runs once: each Go test it names failed is a defect; naming
// none, the command is undecided, or a defect when it carries a data race. No
// command is re-run.
func TestRunVerifyListClassifiesAFailingTestCommand(t *testing.T) {
	t.Parallel()
	wt, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	g := `"$(git rev-parse --git-dir)"`
	defect := `echo ran >> ` + g + `/d; echo '--- FAIL: TestBroken (0.00s)'; exit 1`
	undecided := `echo 'make: no rule'; exit 2`
	race := `echo ran >> ` + g + `/r; echo 'WARNING: DATA RACE'; exit 1`
	environ := os.Environ()
	getenv := func(k string) string {
		for i := len(environ) - 1; i >= 0; i-- {
			if v, ok := strings.CutPrefix(environ[i], k+"="); ok {
				return v
			}
		}
		return ""
	}
	test := func(cmds ...string) (int, string) {
		guardtest.WriteFile(t, filepath.Join(wt, ".flow/project.md"), "## test\n\n```bash\n"+strings.Join(cmds, "\n")+"\n```\n")
		var o, e bytes.Buffer
		rc := RunVerifyList([]string{wt, "test"}, core.Env{Getenv: getenv, Environ: func() []string { return environ }, Dir: wt}, &o, &e)
		return rc, o.String()
	}
	guardtest.FixtureRepo(t, wt, guardtest.RepoShape{})
	runs := func(f string) int {
		b, _ := os.ReadFile(filepath.Join(wt, ".git", f))
		return strings.Count(string(b), "\n")
	}

	rc, out := test(defect, undecided, race)
	if want := "VERDICT: FAIL\n  failing: TestBroken — defect\n  failing: `" + undecided + "` — undecided\n  failing: `" + race + "` — defect\n"; !strings.HasSuffix(out, want) {
		t.Errorf("missing %q", want)
	}
	if rc != 1 || runs("d") != 1 || runs("r") != 1 || strings.Contains(out, "flake-or-defect") {
		t.Errorf("exit %d, defect runs %d, race runs %d; want 1, 1, 1 and no re-run line\n%s", rc, runs("d"), runs("r"), out)
	}
}

// TestRunVerifyListCommaRunFailsOnAFailingLint: a `lint,test` run whose lint
// fails and whose tests pass prints one `VERDICT: FAIL` naming the failing
// lint command, never the test list's `VERDICT: PASS`, and exits non-zero.
func TestRunVerifyListCommaRunFailsOnAFailingLint(t *testing.T) {
	t.Parallel()
	repo, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	guardtest.WriteFile(t, filepath.Join(repo, ".flow/project.md"), "## lint\n\n```bash\ntrue\necho bad; exit 4\n```\n\n## test\n\n```bash\ntrue\n```\n")
	guardtest.FixtureRepo(t, repo, guardtest.RepoShape{Branch: "main"})
	rc, out := rvlRunIn(t, repo, "", repo, "lint,test")
	if rc == 0 || strings.Contains(out, "VERDICT: PASS") || strings.Count(out, "VERDICT:") != 1 {
		t.Errorf("exit %d, want non-zero and one VERDICT, never PASS:\n%s", rc, out)
	}
	if want := "VERDICT: FAIL\n  failing: `echo bad; exit 4` — lint\n"; !strings.Contains(out, want) {
		t.Errorf("missing %q:\n%s", want, out)
	}
}

// TestRunVerifyListCommaRunRunsTheListsInOrder: in `lint,test` the test list
// starts only after the lint list finished, so tests see what lint wrote.
func TestRunVerifyListCommaRunRunsTheListsInOrder(t *testing.T) {
	t.Parallel()
	repo, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	guardtest.WriteFile(t, filepath.Join(repo, ".flow/project.md"), "## lint\n\n```bash\nsleep 0.3; touch formatted.txt\n```\n\n## test\n\n```bash\ntest -f formatted.txt\n```\n")
	guardtest.FixtureRepo(t, repo, guardtest.RepoShape{Branch: "main"})
	rc, out := rvlRunIn(t, repo, "", repo, "lint,test")
	if rc != 0 || !strings.Contains(out, "VERDICT: PASS") {
		t.Errorf("exit %d, want 0 and PASS:\n%s", rc, out)
	}
}

// TestRunVerifyListCommaRunReportsAnUndeclaredList: an undeclared list in a
// comma run is reported `not declared`, never failing the verdict, and an
// undeclared test list never yields PASS.
func TestRunVerifyListCommaRunReportsAnUndeclaredList(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, md, want string
		rc             int
		verdict        string // "" = no VERDICT line
	}{
		{"lint", "## test\n\n```bash\ntrue\n```\n", "- lint — not declared", 0, "VERDICT: PASS"},
		{"test", "## lint\n\n```bash\ntrue\n```\n", "- test — not declared", 0, ""},
		{"lint with a failing test", "## test\n\n```bash\nexit 4\n```\n", "- lint — not declared", 1, "VERDICT: FAIL"},
		{"both", "# project\n", "- test — not declared", 0, ""},
	} {
		repo, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		guardtest.WriteFile(t, filepath.Join(repo, ".flow/project.md"), tc.md)
		guardtest.FixtureRepo(t, repo, guardtest.RepoShape{Branch: "main"})
		rc, out := rvlRunIn(t, repo, "", repo, "lint,test")
		bad := (tc.rc == 0) != (rc == 0) || !strings.Contains(out, tc.want) || strings.Contains(out, "list — exit 3")
		if tc.verdict == "" {
			bad = bad || strings.Contains(out, "VERDICT:")
		} else {
			bad = bad || strings.Count(out, "VERDICT:") != 1 || !strings.Contains(out, tc.verdict)
		}
		if tc.name == "both" {
			bad = bad || !strings.Contains(out, "- lint — not declared")
		}
		if tc.name == "lint with a failing test" {
			bad = bad || strings.Count(out, "failing:") != 1
		}
		if bad {
			t.Errorf("%s: exit %d, want zero=%v, %q, verdict %q:\n%s", tc.name, rc, tc.rc == 0, tc.want, tc.verdict, out)
		}
	}
}

// rvlScript writes body as an executable script and returns `bash <path>`,
// a table-safe `verify` or `specs` cell.
func rvlScript(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "cell.sh")
	guardtest.WriteExec(t, p, "#!/usr/bin/env bash\n"+body)
	return "bash " + p
}

// TestRunVerifyListKeepsTheTestListsRunStartCleanup: a run removes its own
// list's earlier failure logs, never another list's.
func TestRunVerifyListKeepsTheTestListsRunStartCleanup(t *testing.T) {
	t.Parallel()
	wt, _ := rvlVisualSetup(t, "true <specs>", "docs/a.md", "", "", false, false, false)
	keep := filepath.Join(wt, ".git", "flow-verify-failed")
	guardtest.WriteFile(t, filepath.Join(keep, "test-0.log"), "stale\n")
	guardtest.WriteFile(t, filepath.Join(keep, "lint-0.log"), "lint\n")
	rvlRunIn(t, wt, "", wt, "test")
	if _, err := os.Stat(filepath.Join(keep, "test-0.log")); err == nil {
		t.Error("a test run left the stale test-0.log")
	}
	if _, err := os.Stat(filepath.Join(keep, "lint-0.log")); err != nil {
		t.Errorf("a test run removed lint-0.log: %v", err)
	}
}

// rvlFlowStub writes a `flow` stub into a new directory and returns it with
// its call log: every call appends its argv to the log; `state get` prints
// the file state, exiting stateRC; anything else exits 0.
func rvlFlowStub(t *testing.T, state string, stateRC int) (dir, log string) {
	t.Helper()
	dir = t.TempDir()
	log = filepath.Join(dir, "calls")
	guardtest.WriteFile(t, filepath.Join(dir, "state.json"), state)
	guardtest.WriteExec(t, filepath.Join(dir, "flow"), "#!/usr/bin/env bash\necho \"$*\" >> "+log+"\n"+
		"if [ \"$1 $2\" = \"state get\" ]; then cat "+filepath.Join(dir, "state.json")+"; exit "+strconv.Itoa(stateRC)+"; fi\n")
	return dir, log
}

// rvlStateJSON is a state record whose worktrees map each path to its base.
func rvlStateJSON(t *testing.T, bases map[string]string) string {
	t.Helper()
	b, err := json.Marshal(map[string]any{"worktrees": bases})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestRunVerifyListScopesSpecsToTheKickoffBase(t *testing.T) {
	t.Parallel()
	// origin/main: K, then a ui change, then M; the branch spectre/demo
	// leaves M with a docs change only, so only K's diff touches ui paths.
	wt, _ := rvlVisualSetup(t, "echo VISUAL [<specs>]", "docs/a.md", "", "echo <merge-base>", false, false, false)
	k := rvlGit(t, wt, "rev-parse", "HEAD~1")
	rvlGit(t, wt, "checkout", "-q", "-b", "spectre/demo", k)
	guardtest.WriteFile(t, filepath.Join(wt, "web/src/k.tsx"), "x\n")
	rvlGit(t, wt, "add", "-A")
	rvlGit(t, wt, "commit", "-q", "-m", "ui")
	guardtest.WriteFile(t, filepath.Join(wt, "README"), "m\n")
	rvlGit(t, wt, "add", "-A")
	rvlGit(t, wt, "commit", "-q", "-m", "m")
	rvlGit(t, wt, "push", "-q", "-f", "origin", "HEAD:main")
	rvlGit(t, wt, "fetch", "-q", "origin")
	guardtest.WriteFile(t, filepath.Join(wt, "docs/b.md"), "x\n")
	rvlGit(t, wt, "add", "-A")
	rvlGit(t, wt, "commit", "-q", "-m", "change")
	stub, _ := rvlFlowStub(t, rvlStateJSON(t, map[string]string{wt: k}), 0)
	if rc, out := rvlRunIn(t, wt, stub, wt, "visual"); rc != 0 || !strings.Contains(out, "VISUAL ["+k+"]") {
		t.Errorf("exit %d, the verify row did not run on the kickoff base %s:\n%s", rc, k, out)
	}
}

// TestRunVerifyListMatchesTheKickoffBaseThroughSymlinks: a record naming
// the worktree by a symlinked path still gives its kickoff base.
func TestRunVerifyListMatchesTheKickoffBaseThroughSymlinks(t *testing.T) {
	t.Parallel()
	wt, _ := rvlVisualSetup(t, "echo VISUAL [<specs>]", "web/src/a.tsx", "", "echo <merge-base>", false, false, false)
	k := rvlGit(t, wt, "rev-parse", "HEAD~1")
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(wt, link); err != nil {
		t.Fatal(err)
	}
	stub, _ := rvlFlowStub(t, rvlStateJSON(t, map[string]string{link: k}), 0)
	if _, out := rvlRunIn(t, wt, stub, wt, "visual"); !strings.Contains(out, "VISUAL ["+k+"]") || strings.Contains(out, "kickoff base: not recorded") {
		t.Errorf("the symlinked record key gave no kickoff base %s:\n%s", k, out)
	}
}

func TestRunVerifyListFallsBackWithoutAKickoffBase(t *testing.T) {
	smoke.Heavy(t)
	t.Parallel()
	wt, _ := rvlVisualSetup(t, "echo VISUAL [<specs>]", "web/src/a.tsx", "", "echo <merge-base>", false, false, false)
	mb := rvlGit(t, wt, "merge-base", "HEAD", "origin/main")
	for name, rc := range map[string]int{"no entry": 0, "flow fails": 1} {
		stub, _ := rvlFlowStub(t, rvlStateJSON(t, map[string]string{"/elsewhere": "abc"}), rc)
		_, out := rvlRunIn(t, wt, stub, wt, "visual")
		if !strings.Contains(out, "VISUAL ["+mb+"]") || !strings.Contains(out, "- kickoff base: not recorded for "+wt+" — selecting from merge-base HEAD origin/main\n") {
			t.Errorf("%s: output:\n%s", name, out)
		}
	}
}

func TestRunVerifyListReadsTheRecordFromTheCanonicalWorktree(t *testing.T) {
	smoke.Heavy(t)
	t.Parallel()
	wt, _ := rvlVisualSetup(t, "echo VISUAL [<specs>]", "web/src/a.tsx", "", "echo <merge-base>", false, false, false)
	rvlGit(t, wt, "branch", "-m", "spectre/demo")
	canon := t.TempDir()
	for _, tc := range []struct {
		want string
		args []string
	}{
		{"state get -C " + canon + " kan-9\n", []string{wt, "visual", "kan-9", "verify", "mf-t", "opus", "low", canon}},
		{"state get -C " + wt + " demo\n", []string{wt, "visual"}},
	} {
		stub, log := rvlFlowStub(t, "{}", 0)
		_, out := rvlRunIn(t, wt, stub, tc.args...)
		if calls, _ := os.ReadFile(log); !strings.Contains(string(calls), tc.want) {
			t.Errorf("%v: flow calls %q, want %q\n%s", tc.args, calls, tc.want, out)
		}
	}
}

func TestSiblingFrontendPicksTheFirstMatchingSibling(t *testing.T) {
	t.Parallel()
	bases := map[string]string{"canon": "c", "s1": "b1", "s2": "b2"}
	for _, tc := range []struct {
		name       string
		match      []string
		root, base string
	}{
		{"s2 only", []string{"s2"}, "s2", "b2"},
		{"both", []string{"s1", "s2"}, "s1", "b1"},
		{"none", nil, "canon", "c"},
	} {
		root, base := siblingFrontend("canon", []string{"s1", "s2"}, bases, func(s string) bool { return slices.Contains(tc.match, s) })
		if root != tc.root || base != tc.base {
			t.Errorf("%s: %s %s, want %s %s", tc.name, root, base, tc.root, tc.base)
		}
	}
}

func TestRunVerifyListRunsSpecsFromTheSiblingFrontend(t *testing.T) {
	smoke.Heavy(t)
	t.Parallel()
	wt, _ := rvlVisualSetup(t, "echo VISUAL [<specs>]", "docs/a.md", "", "echo <frontend-root> <merge-base>", false, false, false)
	// A sibling worktree of a repository named `web`, whose diff touches
	// src/a.tsx -- web/src/a.tsx under the canonical `ui paths`.
	sib := filepath.Join(t.TempDir(), "web")
	guardtest.WriteFile(t, filepath.Join(sib, "README"), "x\n")
	guardtest.FixtureRepo(t, sib, guardtest.RepoShape{Branch: "main"})
	rvlGit(t, sib, "add", "-A")
	rvlGit(t, sib, "commit", "-q", "-m", "base")
	sibBase := rvlGit(t, sib, "rev-parse", "HEAD")
	guardtest.WriteFile(t, filepath.Join(sib, "src/a.tsx"), "x\n")
	rvlGit(t, sib, "add", "-A")
	rvlGit(t, sib, "commit", "-q", "-m", "ui")
	stub, _ := rvlFlowStub(t, rvlStateJSON(t, map[string]string{wt: rvlGit(t, wt, "merge-base", "HEAD", "origin/main"), sib: sibBase}), 0)
	if rc, out := rvlRunIn(t, wt, stub, wt, "visual"); rc != 0 || !strings.Contains(out, "VISUAL ["+sib+" "+sibBase+"]") {
		t.Errorf("exit %d, the specs row did not read the sibling frontend %s at %s:\n%s", rc, sib, sibBase, out)
	}
}

// TestRunVerifyListRunsSpecsFromANamedSiblingFrontend: with no state record
// -- /flow-interactive keeps none -- a worktree of the same name under
// another `*-worktrees` directory is a sibling, so a request whose UI change
// lives in the frontend repository runs the visual row on the specs its
// frontend diff maps, never "not run" and then by hand.
func TestRunVerifyListRunsSpecsFromANamedSiblingFrontend(t *testing.T) {
	t.Parallel()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// repo is a main checkout <root>/<name>, cloned from a bare origin seeded
	// with files, and its worktree <root>/<name>-worktrees/req-r1.
	repo := func(name string, files map[string]string) (wt string) {
		seed := filepath.Join(root, name+"-seed")
		for f, body := range files {
			guardtest.WriteFile(t, filepath.Join(seed, f), body)
		}
		guardtest.FixtureRepo(t, seed, guardtest.RepoShape{Branch: "main"})
		rvlGit(t, seed, "add", "-A")
		rvlGit(t, seed, "commit", "-q", "-m", "base")
		rvlGit(t, root, "clone", "-q", "--bare", seed, filepath.Join(root, name+".git"))
		rvlGit(t, root, "clone", "-q", filepath.Join(root, name+".git"), filepath.Join(root, name))
		wt = filepath.Join(root, name+"-worktrees", "req-r1")
		rvlGit(t, filepath.Join(root, name), "worktree", "add", "-q", "-b", "req-r1", wt)
		return wt
	}
	app := repo("app", map[string]string{".flow/project.md": "## visual verification\n\n| Setting | Value |\n|---------|-------|\n| `ui paths` | `web/src/**` |\n\n" +
		"| Command | Runs |\n|---------|------|\n| `verify` | `echo VISUAL [<specs>]` |\n| `specs` | `echo <frontend-root> <merge-base>` |\n"})
	web := repo("web", map[string]string{"README": "x\n"})
	webBase := rvlGit(t, web, "rev-parse", "HEAD")
	guardtest.WriteFile(t, filepath.Join(web, "src/a.tsx"), "x\n")
	rvlGit(t, web, "add", "-A")
	rvlGit(t, web, "commit", "-q", "-m", "ui")
	if rc, out := rvlRunIn(t, app, "", app, "visual"); rc != 0 || !strings.Contains(out, "VISUAL ["+web+" "+webBase+"]") {
		t.Errorf("exit %d, the specs row did not read the named sibling %s at %s:\n%s", rc, web, webBase, out)
	}
}

// rvlFullRepo is a clean repository whose origin/main is its HEAD and whose
// `## test` fence is list.
func rvlFullRepo(t *testing.T, list string) string {
	t.Helper()
	repo, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	guardtest.WriteFile(t, filepath.Join(repo, ".flow/project.md"), "## test\n\n```bash\n"+list+"```\n")
	guardtest.FixtureRepo(t, repo, guardtest.RepoShape{Branch: "main"})
	rvlGit(t, repo, "add", "-A")
	rvlGit(t, repo, "commit", "-q", "-m", "base")
	rvlGit(t, repo, "update-ref", "refs/remotes/origin/main", "HEAD")
	return repo
}

// TestRunVerifyListFullRunsEverySuite: a default run puts FLOW_VERIFY_FULL=
// in every command's environment, -full puts FLOW_VERIFY_FULL=1 there.
func TestRunVerifyListFullRunsEverySuite(t *testing.T) {
	smoke.Heavy(t)
	t.Parallel()
	repo := rvlFullRepo(t, "echo \"FULL=$FLOW_VERIFY_FULL\"\n")
	stub, log := rvlFlowStub(t, "", 1)
	if rc, out := rvlRunIn(t, repo, stub, repo, "test"); rc != 0 || !strings.Contains(out, "  FULL=\n") {
		t.Fatalf("default run: exit %d, want 0 and FULL= printed:\n%s", rc, out)
	}
	os.Remove(log)
	if rc, out := rvlRunEnv(t, repo, stub, rvlOperator, "-full", repo, "test", "kan-1", "verify", "mf-k1", "opus", "low"); rc != 0 || !strings.Contains(out, "  FULL=1\n") {
		t.Errorf("-full run: exit %d, want 0 and FULL=1:\n%s", rc, out)
	}
	if calls, _ := os.ReadFile(log); strings.Contains(string(calls), "dispatch") {
		t.Errorf("-full recorded a dispatch:\n%s", calls)
	}
}

// TestRunVerifyListFullRunsTheVisualSuiteWhole pins
// full-runs-the-visual-suite-whole.
func TestRunVerifyListFullRunsTheVisualSuiteWhole(t *testing.T) {
	t.Parallel()
	wt, _ := rvlVisualSetup(t, "echo VISUAL [<specs>]", "docs/x.md", `{"visual":{"verify":"skipped"}}`, "echo SPECS-ROW-RAN", false, false, false)
	stub, log := rvlFlowStub(t, "", 1)
	if _, out := rvlRunIn(t, wt, stub, wt, "visual"); !strings.Contains(out, "- visual verify — not run:") {
		t.Errorf("default visual list ran the row:\n%s", out)
	}
	for _, list := range []string{"visual", "test"} {
		os.Remove(log)
		rc, out := rvlRunEnv(t, wt, stub, rvlOperator, "-full", wt, list)
		if rc != 0 || !strings.Contains(out, "VISUAL []") || strings.Contains(out, "SPECS-ROW-RAN") {
			t.Errorf("-full %s: exit %d, want the whole suite run:\n%s", list, rc, out)
		}
	}
}

// TestRunVerifyListFullUsage: -full refuses the lint list, a narrowing flag
// and a missing worktree before any command runs.
func TestRunVerifyListFullUsage(t *testing.T) {
	t.Parallel()
	repo := rvlFullRepo(t, "touch ran\n")
	guardtest.WriteFile(t, filepath.Join(repo, "only.txt"), "a.spec.ts\n")
	for _, args := range [][]string{
		{"-full", repo, "lint"},
		{"-full", "-only", filepath.Join(repo, "only.txt"), repo, "visual"},
		{"-full"},
	} {
		var out, errb bytes.Buffer
		rc := RunVerifyList(args, core.Env{Getenv: func(k string) string { return map[string]string{rvlOperatorFull: "1"}[k] }, Environ: os.Environ, Dir: repo}, &out, &errb)
		if _, err := os.Stat(filepath.Join(repo, "ran")); rc != 2 || errb.Len() == 0 || err == nil {
			t.Errorf("%q: rc=%d stderr=%q, want 2, a stderr line and no command run", args, rc, errb.String())
		}
	}
}

// TestRunVerifyListFullNeedsTheOperator pins THE OPERATOR'S SWITCH: -full
// runs nothing unless FLOW_OPERATOR_FULL_SUITE=1 is set, and a default run
// drops an inherited FLOW_VERIFY_FULL.
func TestRunVerifyListFullNeedsTheOperator(t *testing.T) {
	t.Parallel()
	repo := rvlFullRepo(t, "touch ran\necho \"FULL=$FLOW_VERIFY_FULL\"\n")
	for _, list := range []string{"test", "visual"} {
		for _, extra := range [][]string{nil, {rvlOperatorFull + "=yes"}} {
			rc, out := rvlRunEnv(t, repo, "", extra, "-full", repo, list)
			if _, err := os.Stat(filepath.Join(repo, "ran")); rc != 2 || err == nil || !strings.Contains(out, rvlOperatorFull+"=1") {
				t.Errorf("-full %s with %q: exit %d, want 2, no command run and the variable named:\n%s", list, extra, rc, out)
			}
		}
	}
	if rc, out := rvlRunEnv(t, repo, "", []string{"FLOW_VERIFY_FULL=1"}, repo, "test"); rc != 0 || !strings.Contains(out, "  FULL=\n") {
		t.Errorf("default run under an inherited FLOW_VERIFY_FULL=1: exit %d, want 0 and FULL= printed:\n%s", rc, out)
	}
}

// TestRunVerifyListUsageNamesAnExitOnStdout pins that a usage refusal prints a report-shaped
// `— exit 2` line on stdout, so a reader counting `— exit [1-9]` lines never reads it as green.
func TestRunVerifyListUsageNamesAnExitOnStdout(t *testing.T) {
	t.Parallel()
	var out, errb bytes.Buffer
	rc := core.Registry["run-verify-list"]([]string{t.TempDir(), "lint", "-caller-agent", "x", "y"}, core.Env{Getenv: func(string) string { return "" }, Environ: os.Environ, Dir: t.TempDir()}, &out, &errb)
	if rc != 2 || !strings.Contains(out.String(), "— exit 2") {
		t.Errorf("rc=%d stdout=%q, want 2 and a `— exit 2` line", rc, out.String())
	}
}

// TestRgtRunStopsItsCommandsWhenTheGuardIsKilled pins rgtRun's process
// groups: a SIGTERM to the guard ends a command's own children too, so no
// Playwright run outlives a killed list. Runs rgtRun in a child copy of this
// test binary, since the signal ends that process.
func TestRgtRunStopsItsCommandsWhenTheGuardIsKilled(t *testing.T) {
	if pidFile := os.Getenv("RVL_KILL_PIDFILE"); pidFile != "" {
		dir := filepath.Dir(pidFile)
		rgtRun(context.Background(), [][]string{{"bash", "-c", "sleep 300 & echo $! > '" + pidFile + "'; wait"}}, 1, dir, dir, os.Environ())
		os.Exit(0)
	}
	pidFile := filepath.Join(t.TempDir(), "grandchild.pid")
	cmd := exec.Command(os.Args[0], "-test.run=^TestRgtRunStopsItsCommandsWhenTheGuardIsKilled$")
	cmd.Env = append(os.Environ(), "RVL_KILL_PIDFILE="+pidFile)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	var pid int
	for deadline := time.Now().Add(10 * time.Second); pid == 0; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			_ = cmd.Process.Kill()
			t.Fatal("the command never started its child")
		}
		b, _ := os.ReadFile(pidFile)
		pid, _ = strconv.Atoi(strings.TrimSpace(string(b)))
	}
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	for deadline := time.Now().Add(5 * time.Second); syscall.Kill(pid, 0) == nil; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("the command's child %d outlived the killed guard", pid)
		}
	}
}

// TestRunVerifyListRefusesAnUnlistableRegressionCheckout: a `regression
// checkout` whose `git worktree list` fails is refused naming the failure,
// never read as a checkout holding no worktree.
func TestRunVerifyListRefusesAnUnlistableRegressionCheckout(t *testing.T) {
	t.Parallel()
	wt, appWT := rvlVisualSetup(t, "echo VISUAL-RAN <specs>", "web/src/a.tsx", "", "", false, true, false)
	app := filepath.Join(filepath.Dir(appWT), "app")
	if err := os.RemoveAll(filepath.Join(app, ".git")); err != nil {
		t.Fatal(err)
	}
	rc, out := rvlRunIn(t, wt, "", wt, "visual")
	if rc != 1 || strings.Contains(out, "VISUAL-RAN") || !strings.Contains(out, "cannot list its worktrees") {
		t.Fatalf("exit %d, want 1 and a not-run line naming the failed listing\n%s", rc, out)
	}
}

// TestRunVerifyListListContract pins four behaviours of THE LIST and OUTPUT:
// a command's output past 20 lines prints its last 20 after the truncation
// line; a `<word>` line is a template, refused with exit 2 before anything
// runs; an undeclared list exits 3 so the caller auto-detects; and a `test`
// list's commands run at once -- each of the two below waits for the
// other's mark, which only a concurrent run can leave.
func TestRunVerifyListListContract(t *testing.T) {
	t.Parallel()
	d := t.TempDir()
	await := func(mine, theirs string) string {
		return "touch " + d + "/" + mine + "; for i in $(seq 100); do [ -f " + d + "/" + theirs + " ] && exit 0; sleep 0.02; done; exit 1\n"
	}
	for _, tc := range []struct {
		name, list, arg string
		rc              int
		want, not       string
	}{
		{"truncation", "seq 25\n", "test", 0, "  (truncated — last 20 of 25 lines)\n  6\n", "\n  5\n"},
		{"template", "echo ran\ntrue <specs>\n", "test", 2, "is a template", "  ran\n"},
		{"undeclared", "true\n", "lint", 3, "", "— exit"},
		{"at once", await("a", "b") + await("b", "a"), "test", 0, "VERDICT: PASS", "— exit 1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := rvlFullRepo(t, tc.list)
			rc, out := rvlRunIn(t, repo, "", repo, tc.arg)
			if rc != tc.rc || !strings.Contains(out, tc.want) || strings.Contains(out, tc.not) {
				t.Errorf("exit %d, want %d, %q and no %q:\n%s", rc, tc.rc, tc.want, tc.not, out)
			}
		})
	}
}

// TestRunVerifyListNamesEveryVisualFailure: every visual-verify failure that
// fails a `test` list -- a refused regression checkout, a failing `specs`
// row -- prints a `failing:` line, the block the parent routes from.
func TestRunVerifyListNamesEveryVisualFailure(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, specs, want string }{
		{"refused checkout", "", "  failing: `echo VISUAL-RAN <specs>` — visual\n"},
		{"failing specs row", "exit 3", "  failing: `exit 3` — visual\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wt, appWT := rvlVisualSetup(t, "echo VISUAL-RAN <specs>", "web/src/a.tsx", "", tc.specs, false, tc.specs == "", false)
			if tc.specs == "" {
				if err := os.RemoveAll(filepath.Join(filepath.Dir(appWT), "app", ".git")); err != nil {
					t.Fatal(err)
				}
			}
			if rc, out := rvlRunIn(t, wt, "", wt, "test"); rc != 1 || !strings.Contains(out, "VERDICT: FAIL\n"+tc.want) {
				t.Errorf("exit %d, want 1 and %q after VERDICT: FAIL:\n%s", rc, tc.want, out)
			}
		})
	}
}

// TestRunVerifyListRefusesANonDirectoryCanonicalWorktree: a
// <canonical-worktree> that is no directory -- a typo, or an old caller's
// effort word in its place -- is a usage error before any command runs.
func TestRunVerifyListRefusesANonDirectoryCanonicalWorktree(t *testing.T) {
	t.Parallel()
	wt := t.TempDir()
	for _, args := range [][]string{
		{wt, "lint", "kan-1", filepath.Join(wt, "missing")},
		{wt, "lint", "kan-1", "verify", "-", "opus", "low", "medium"},
	} {
		var out, errb bytes.Buffer
		rc := core.Registry["run-verify-list"](args, core.Env{Getenv: func(string) string { return "" }, Environ: os.Environ, Dir: wt}, &out, &errb)
		if rc != 2 || !strings.Contains(errb.String(), "is no directory") {
			t.Errorf("%v: rc=%d stderr=%q, want 2 naming the canonical worktree", args, rc, errb.String())
		}
	}
}

// TestRunVerifyListRunsTheRowForAnUnanswerableSibling pins that a sibling
// worktree whose diff cannot be answered (no base) runs the visual row even
// when the canonical worktree's own diff misses `ui paths`.
func TestRunVerifyListRunsTheRowForAnUnanswerableSibling(t *testing.T) {
	t.Parallel()
	v := newVVRepos(t)
	app := v.repo("app", map[string]string{".flow/project.md": "## visual verification\n\n| Setting | Value |\n|---------|-------|\n| `ui paths` | `web/src/**` |\n\n" +
		"| Command | Runs |\n|---------|------|\n| `verify` | `echo VISUAL-RAN <specs>` |\n"})
	web := v.repo("web", nil)
	v.commit(web, "src/a.tsx")
	rvlGit(t, web, "remote", "remove", "origin")
	if rc, out := rvlRunIn(t, app, "", app, "visual"); rc != 0 || !strings.Contains(out, "VISUAL-RAN") {
		t.Errorf("exit %d, the row did not run for the unanswerable sibling %s:\n%s", rc, web, out)
	}
}

// rvlSiblings is a change over a canonical `app` and the siblings `admin`
// and `web`, each declaring its own `ui paths` and `verify` row; app's `ui
// paths` reach both siblings (admin sorts first: the specs are filled from
// it) and both commit src/a.tsx. canonSpecs is app's `specs` table row ("" for
// none), canonPre sections before its visual section.
func rvlSiblings(t *testing.T, canonRow, canonSpecs, canonPre string) (app, web, admin string, v vvRepos) {
	t.Helper()
	v = newVVRepos(t)
	ui := func(pre, paths, row, specs string) map[string]string {
		return map[string]string{".flow/project.md": pre + "## visual verification\n\n| Setting | Value |\n|---------|-------|\n| `ui paths` | `" + paths + "` |\n\n" +
			"| Command | Runs |\n|---------|------|\n| `verify` | `" + row + "` |\n" + specs}
	}
	const own = "| `specs` | `echo <frontend-root>` |\n"
	app = v.repo("app", ui(canonPre, "web/src/**,admin/src/**", canonRow, canonSpecs))
	web = v.repo("web", ui("", "src/**", "echo VISUAL-WEB <specs>", own))
	admin = v.repo("admin", ui("", "src/**", "echo VISUAL-ADMIN <specs>", own))
	v.commit(web, "src/a.tsx")
	v.commit(admin, "src/a.tsx")
	return app, web, admin, v
}

const (
	rvlCanonRow   = "echo VISUAL-CANON <specs>"
	rvlCanonSpecs = "| `specs` | `echo <frontend-root>` |\n"
)

func rvlVisual(t *testing.T, wt, app string) (int, string) {
	t.Helper()
	return rvlRunIn(t, wt, "", wt, "visual", "chg", app)
}

func rvlRecordPath(t *testing.T, app string) string {
	t.Helper()
	return rvlGit(t, app, "rev-parse", "--path-format=absolute", "--git-path", "flow-visual-row")
}

// rvlRan reports whether out shows the row marker (`- `echo VISUAL-<m> `) ran.
func rvlRan(out, m string) bool { return strings.Contains(out, "- `echo VISUAL-"+m+" ") }

// TestRunVerifyListDefersOnlyOnAnExactRecord pins that a sibling prints `not
// run here` only when the canonical run recorded a passing row at the
// sibling's own root, HEAD and base.
func TestRunVerifyListDefersOnlyOnAnExactRecord(t *testing.T) {
	t.Parallel()
	t.Run("exact record defers; only the root", func(t *testing.T) {
		app, web, admin, _ := rvlSiblings(t, rvlCanonRow, rvlCanonSpecs, "")
		if rc, out := rvlVisual(t, app, app); rc != 0 || !rvlRan(out, "CANON") {
			t.Fatalf("canonical: exit %d:\n%s", rc, out)
		}
		if rc, out := rvlVisual(t, admin, app); rc != 0 || rvlRan(out, "ADMIN") || !strings.Contains(out, "not run here") {
			t.Errorf("the root did not defer to the exact record: exit %d\n%s", rc, out)
		}
		if _, out := rvlVisual(t, web, app); !rvlRan(out, "WEB") {
			t.Errorf("a sibling the specs were not filled from did not keep its own row:\n%s", out)
		}
	})
	t.Run("sibling first, no record", func(t *testing.T) {
		app, _, admin, _ := rvlSiblings(t, rvlCanonRow, rvlCanonSpecs, "")
		if _, out := rvlVisual(t, admin, app); !rvlRan(out, "ADMIN") || strings.Contains(out, "not run here") {
			t.Errorf("the sibling deferred with no record:\n%s", out)
		}
	})
	t.Run("canonical smoke-only pass records nothing", func(t *testing.T) {
		for name, specs := range map[string]string{"no specs row": "", "specs maps nothing": "| `specs` | `true` |\n"} {
			app, _, admin, _ := rvlSiblings(t, rvlCanonRow, specs, "")
			if rc, out := rvlVisual(t, app, app); rc != 0 || !rvlRan(out, "CANON") {
				t.Fatalf("%s: canonical: exit %d:\n%s", name, rc, out)
			}
			if _, err := os.Stat(rvlRecordPath(t, app)); err == nil {
				t.Errorf("%s: a smoke-only pass left a record", name)
			}
			if _, out := rvlVisual(t, admin, app); !rvlRan(out, "ADMIN") {
				t.Errorf("%s: the sibling deferred to a smoke-only pass:\n%s", name, out)
			}
		}
	})
	t.Run("canonical fails, no record", func(t *testing.T) {
		app, _, admin, _ := rvlSiblings(t, rvlCanonRow+"; false", rvlCanonSpecs, "")
		if rc, _ := rvlVisual(t, app, app); rc == 0 {
			t.Fatal("the failing canonical row passed")
		}
		if _, err := os.Stat(rvlRecordPath(t, app)); err == nil {
			t.Error("a failed canonical row left a record")
		}
		if _, out := rvlVisual(t, admin, app); !rvlRan(out, "ADMIN") {
			t.Errorf("the sibling deferred to a failed row:\n%s", out)
		}
	})
	t.Run("sibling new HEAD after the record", func(t *testing.T) {
		app, _, admin, v := rvlSiblings(t, rvlCanonRow, rvlCanonSpecs, "")
		rvlVisual(t, app, app)
		v.commit(admin, "src/fix.tsx")
		if _, out := rvlVisual(t, admin, app); !rvlRan(out, "ADMIN") || strings.Contains(out, "not run here") {
			t.Errorf("a new HEAD was taken as covered:\n%s", out)
		}
	})
	t.Run("root moves at an unchanged HEAD", func(t *testing.T) {
		app, web, admin, _ := rvlSiblings(t, rvlCanonRow, rvlCanonSpecs, "")
		rvlVisual(t, app, app)
		rvlGit(t, admin, "rm", "-q", "src/a.tsx")
		rvlGit(t, admin, "commit", "-q", "-m", "revert")
		if _, out := rvlVisual(t, web, app); !rvlRan(out, "WEB") || strings.Contains(out, "not run here") {
			t.Errorf("web deferred to a pass that never selected it:\n%s", out)
		}
	})
	t.Run("base differs", func(t *testing.T) {
		app, _, admin, v := rvlSiblings(t, rvlCanonRow, rvlCanonSpecs, "")
		v.commit(admin, "src/b.tsx")
		bases := func(adminBase string) string {
			return rvlStateJSON(t, map[string]string{app: rvlGit(t, app, "merge-base", "HEAD", "origin/main"), admin: adminBase})
		}
		first, _ := rvlFlowStub(t, bases(rvlGit(t, admin, "merge-base", "HEAD", "origin/main")), 0)
		if rc, out := rvlRunIn(t, app, first, app, "visual", "chg", app); rc != 0 || !rvlRan(out, "CANON") {
			t.Fatalf("canonical: exit %d:\n%s", rc, out)
		}
		other, _ := rvlFlowStub(t, bases(rvlGit(t, admin, "rev-parse", "HEAD~1")), 0)
		if _, out := rvlRunIn(t, admin, other, admin, "visual", "chg", app); !rvlRan(out, "ADMIN") || strings.Contains(out, "not run here") {
			t.Errorf("a record at another base was taken as covered:\n%s", out)
		}
	})
	t.Run("same HEAD and base in another worktree", func(t *testing.T) {
		app, web, admin, _ := rvlSiblings(t, rvlCanonRow, rvlCanonSpecs, "")
		base := rvlGit(t, admin, "merge-base", "HEAD", "origin/main")
		rvlGit(t, web, "fetch", "-q", admin, "HEAD")
		rvlGit(t, web, "reset", "-q", "--hard", "FETCH_HEAD")
		stub, _ := rvlFlowStub(t, rvlStateJSON(t, map[string]string{app: rvlGit(t, app, "merge-base", "HEAD", "origin/main"), admin: base, web: base}), 0)
		if rc, out := rvlRunIn(t, app, stub, app, "visual", "chg", app); rc != 0 || !rvlRan(out, "CANON") {
			t.Fatalf("canonical: exit %d:\n%s", rc, out)
		}
		if _, out := rvlRunIn(t, web, stub, web, "visual", "chg", app); !rvlRan(out, "ADMIN") || strings.Contains(out, "not run here") {
			t.Errorf("a record naming another worktree was taken as covering this one:\n%s", out)
		}
	})
	t.Run("-full never defers", func(t *testing.T) {
		app, _, admin, _ := rvlSiblings(t, rvlCanonRow, rvlCanonSpecs, "")
		rvlVisual(t, app, app)
		rc, out := rvlRunEnv(t, admin, "", rvlOperator, "-full", admin, "visual", "chg", app)
		if rc != 0 || !rvlRan(out, "ADMIN") || strings.Contains(out, "not run here") {
			t.Errorf("-full deferred: exit %d\n%s", rc, out)
		}
	})
}

// TestRunVerifyListRecordsTheHeadReadBeforeTheRow pins that a commit landing
// in the root while the canonical row runs is not recorded as covered.
func TestRunVerifyListRecordsTheHeadReadBeforeTheRow(t *testing.T) {
	t.Parallel()
	app, _, admin, _ := rvlSiblings(t, "git -C ../../admin-worktrees/req-r1 -c user.name=t -c user.email=t@t commit -q --allow-empty -m late; "+rvlCanonRow, rvlCanonSpecs, "")
	if rc, out := rvlVisual(t, app, app); rc != 0 {
		t.Fatalf("canonical: exit %d:\n%s", rc, out)
	}
	if _, out := rvlVisual(t, admin, app); !rvlRan(out, "ADMIN") || strings.Contains(out, "not run here") {
		t.Errorf("a commit made while the row ran was recorded as covered:\n%s", out)
	}
}

// TestRunVerifyListFailsWhenThePassCannotBeRecorded pins that a record that
// cannot be written fails the list, and a record that cannot be read leaves
// the sibling its own row.
func TestRunVerifyListFailsWhenThePassCannotBeRecorded(t *testing.T) {
	t.Parallel()
	app, _, admin, _ := rvlSiblings(t, rvlCanonRow, rvlCanonSpecs, "")
	guardtest.WriteFile(t, filepath.Join(rvlRecordPath(t, app), "blocker"), "x\n")
	if rc, out := rvlVisual(t, app, app); rc != 1 || !strings.Contains(out, "pass not recorded") {
		t.Errorf("canonical: exit %d, want 1 naming the unrecorded pass:\n%s", rc, out)
	}
	if _, out := rvlVisual(t, admin, app); !rvlRan(out, "ADMIN") || strings.Contains(out, "not run here") {
		t.Errorf("the sibling deferred to an unreadable record:\n%s", out)
	}
}

// TestRunVerifyListKeepsTheSiblingRowWhenTheRecordCannotBeLocated pins that a
// canonical worktree whose git path cannot be resolved covers nothing.
func TestRunVerifyListKeepsTheSiblingRowWhenTheRecordCannotBeLocated(t *testing.T) {
	t.Parallel()
	v := newVVRepos(t)
	canon := filepath.Join(v.root, "canon")
	guardtest.WriteFile(t, filepath.Join(canon, ".flow/project.md"), "## visual verification\n\n| Setting | Value |\n|---------|-------|\n| `ui paths` | `web/src/**` |\n\n| Command | Runs |\n|---------|------|\n| `verify` | `echo VISUAL-CANON <specs>` |\n")
	web := v.repo("web", map[string]string{".flow/project.md": "## visual verification\n\n| Setting | Value |\n|---------|-------|\n| `ui paths` | `src/**` |\n\n| Command | Runs |\n|---------|------|\n| `verify` | `echo VISUAL-WEB <specs>` |\n"})
	base := rvlGit(t, web, "rev-parse", "HEAD")
	v.commit(web, "src/a.tsx")
	stub, _ := rvlFlowStub(t, rvlStateJSON(t, map[string]string{canon: "", web: base}), 0)
	if rc, out := rvlRunIn(t, web, stub, web, "visual", "chg", canon); rc != 0 || !rvlRan(out, "WEB") {
		t.Errorf("exit %d, the sibling did not keep its own row:\n%s", rc, out)
	}
}

// TestRunVerifyListTiesThePassToACleanTree pins that a record names files
// committed at HEAD: a root with uncommitted or untracked changes before or
// during the row records nothing, and a covered sibling that has since gone
// dirty runs its own row.
func TestRunVerifyListTiesThePassToACleanTree(t *testing.T) {
	t.Parallel()
	t.Run("dirty before the row", func(t *testing.T) {
		app, _, admin, _ := rvlSiblings(t, rvlCanonRow, rvlCanonSpecs, "")
		guardtest.WriteFile(t, filepath.Join(admin, "wip.txt"), "x\n")
		rvlVisual(t, app, app)
		if _, err := os.Stat(rvlRecordPath(t, app)); err == nil {
			t.Error("a pass over a dirty root was recorded")
		}
		_ = os.Remove(filepath.Join(admin, "wip.txt"))
		if _, out := rvlVisual(t, admin, app); !rvlRan(out, "ADMIN") || strings.Contains(out, "not run here") {
			t.Errorf("the discarded edits were taken as covered:\n%s", out)
		}
	})
	t.Run("dirty before, clean after the row", func(t *testing.T) {
		app, _, _, _ := rvlSiblings(t, "rm ../../admin-worktrees/req-r1/wip.txt; "+rvlCanonRow, rvlCanonSpecs, "")
		admin := filepath.Join(filepath.Dir(filepath.Dir(app)), "admin-worktrees", "req-r1")
		guardtest.WriteFile(t, filepath.Join(admin, "wip.txt"), "x\n")
		if rc, out := rvlVisual(t, app, app); rc != 0 || !strings.Contains(out, "VISUAL-CANON") {
			t.Fatalf("canonical: exit %d:\n%s", rc, out)
		}
		if _, err := os.Stat(rvlRecordPath(t, app)); err == nil {
			t.Error("a pass that started on a dirty root was recorded")
		}
	})
	t.Run("dirty during the row", func(t *testing.T) {
		app, _, _, _ := rvlSiblings(t, "touch ../../admin-worktrees/req-r1/wip.txt; "+rvlCanonRow, rvlCanonSpecs, "")
		rvlVisual(t, app, app)
		if _, err := os.Stat(rvlRecordPath(t, app)); err == nil {
			t.Error("a pass during which the root went dirty was recorded")
		}
	})
	t.Run("dirty after the record", func(t *testing.T) {
		app, _, admin, _ := rvlSiblings(t, rvlCanonRow, rvlCanonSpecs, "")
		rvlVisual(t, app, app)
		guardtest.WriteFile(t, filepath.Join(admin, "src/a.tsx"), "edited\n")
		if _, out := rvlVisual(t, admin, app); !rvlRan(out, "ADMIN") || strings.Contains(out, "not run here") {
			t.Errorf("a sibling with uncommitted edits deferred:\n%s", out)
		}
	})
}

// TestRunVerifyListDropsTheRecordOfAnEarlierCanonicalRun pins that a
// canonical visual tail that records nothing leaves no earlier record to
// match: here the canonical's own commit makes its `specs` row map nothing.
func TestRunVerifyListDropsTheRecordOfAnEarlierCanonicalRun(t *testing.T) {
	t.Parallel()
	app, _, admin, _ := rvlSiblings(t, rvlCanonRow, rvlCanonSpecs, "")
	rvlVisual(t, app, app)
	if _, err := os.Stat(rvlRecordPath(t, app)); err != nil {
		t.Fatalf("the first canonical run recorded nothing: %v", err)
	}
	b, err := os.ReadFile(filepath.Join(app, ".flow/project.md"))
	if err != nil {
		t.Fatal(err)
	}
	guardtest.WriteFile(t, filepath.Join(app, ".flow/project.md"), strings.Replace(string(b), "`echo <frontend-root>`", "`true`", 1))
	rvlGit(t, app, "add", "-A")
	rvlGit(t, app, "commit", "-q", "-m", "specs map nothing")
	if rc, out := rvlVisual(t, app, app); rc != 0 || !rvlRan(out, "CANON") {
		t.Fatalf("canonical re-run: exit %d:\n%s", rc, out)
	}
	if _, out := rvlVisual(t, admin, app); !rvlRan(out, "ADMIN") || strings.Contains(out, "not run here") {
		t.Errorf("the sibling deferred to a record of an earlier canonical run:\n%s", out)
	}
}

// TestRunVerifyListOnlyTheCanonicalRunRecords pins that a sibling's own
// passing row writes no record, even when its `ui paths` reach another
// sibling's diff.
func TestRunVerifyListOnlyTheCanonicalRunRecords(t *testing.T) {
	t.Parallel()
	app, web, _, _ := rvlSiblings(t, rvlCanonRow, rvlCanonSpecs, "")
	b, err := os.ReadFile(filepath.Join(web, ".flow/project.md"))
	if err != nil {
		t.Fatal(err)
	}
	guardtest.WriteFile(t, filepath.Join(web, ".flow/project.md"), strings.Replace(string(b), "`src/**`", "`src/**,admin/src/**`", 1))
	rvlGit(t, web, "add", "-A")
	rvlGit(t, web, "commit", "-q", "-m", "reach admin")
	if rc, out := rvlVisual(t, web, app); rc != 0 || !rvlRan(out, "WEB") {
		t.Fatalf("web: exit %d:\n%s", rc, out)
	}
	if _, err := os.Stat(rvlRecordPath(t, app)); err == nil {
		t.Error("a sibling's own passing row wrote the canonical record")
	}
}

// TestRunVerifyListACanonicalReRunNeverDefersToItself pins that a canonical
// worktree that is its own root runs its row on a re-run at the same HEAD.
func TestRunVerifyListACanonicalReRunNeverDefersToItself(t *testing.T) {
	t.Parallel()
	app, _ := rvlVisualSetup(t, rvlCanonRow, "web/src/a.tsx", "", "echo <frontend-root>", false, false, false)
	stub, _ := rvlFlowStub(t, rvlStateJSON(t, map[string]string{app: rvlGit(t, app, "merge-base", "HEAD", "origin/main")}), 0)
	for i := 0; i < 2; i++ {
		if rc, out := rvlRunIn(t, app, stub, app, "visual", "chg", app); rc != 0 || !rvlRan(out, "CANON") || strings.Contains(out, "not run here") {
			t.Fatalf("run %d: exit %d, the canonical row did not run:\n%s", i+1, rc, out)
		}
	}
}

// TestRunVerifyListPinsTheDirectoryTheRowRanIn pins that the record also holds
// the row directory's HEAD and a clean tree: a canonical worktree that moved
// or went dirty since the pass, or that was dirty while the row ran, covers
// no sibling.
func TestRunVerifyListPinsTheDirectoryTheRowRanIn(t *testing.T) {
	t.Parallel()
	notDeferred := func(t *testing.T, admin, app, why string) {
		t.Helper()
		if _, out := rvlVisual(t, admin, app); !rvlRan(out, "ADMIN") || strings.Contains(out, "not run here") {
			t.Errorf("%s:\n%s", why, out)
		}
	}
	t.Run("canonical commits after the record", func(t *testing.T) {
		app, _, admin, v := rvlSiblings(t, rvlCanonRow, rvlCanonSpecs, "")
		rvlVisual(t, app, app)
		v.commit(app, "pages/new.ts")
		notDeferred(t, admin, app, "the sibling deferred to a pass at the canonical worktree's old HEAD")
	})
	t.Run("canonical dirty when the sibling checks", func(t *testing.T) {
		app, _, admin, _ := rvlSiblings(t, rvlCanonRow, rvlCanonSpecs, "")
		rvlVisual(t, app, app)
		guardtest.WriteFile(t, filepath.Join(app, "wip.ts"), "x\n")
		notDeferred(t, admin, app, "the sibling deferred to a dirty canonical worktree")
	})
	t.Run("canonical dirty before the row, clean after", func(t *testing.T) {
		app, _, admin, _ := rvlSiblings(t, "rm wip.ts; "+rvlCanonRow, rvlCanonSpecs, "")
		guardtest.WriteFile(t, filepath.Join(app, "wip.ts"), "x\n")
		rvlVisual(t, app, app)
		if _, err := os.Stat(rvlRecordPath(t, app)); err == nil {
			t.Error("a pass that started on a dirty canonical worktree was recorded")
		}
		notDeferred(t, admin, app, "the sibling deferred to a pass that started on a dirty canonical worktree")
	})
	t.Run("canonical dirty during the row", func(t *testing.T) {
		app, _, admin, _ := rvlSiblings(t, "touch wip.ts; "+rvlCanonRow, rvlCanonSpecs, "")
		rvlVisual(t, app, app)
		if _, err := os.Stat(rvlRecordPath(t, app)); err == nil {
			t.Error("a pass during which the canonical worktree went dirty was recorded")
		}
		notDeferred(t, admin, app, "the sibling deferred to a pass over a dirty canonical worktree")
	})
}

// TestRunVerifyListFailsWhenTheStaleRecordCannotBeRemoved pins that a canonical
// visual tail that cannot remove the earlier record fails the list rather
// than leaving a record it never refreshed.
func TestRunVerifyListFailsWhenTheStaleRecordCannotBeRemoved(t *testing.T) {
	t.Parallel()
	app, _, _, _ := rvlSiblings(t, rvlCanonRow, rvlCanonSpecs, "")
	if rc, out := rvlVisual(t, app, app); rc != 0 {
		t.Fatalf("first run: exit %d:\n%s", rc, out)
	}
	record := rvlRecordPath(t, app)
	b, err := os.ReadFile(filepath.Join(app, ".flow/project.md"))
	if err != nil {
		t.Fatal(err)
	}
	guardtest.WriteFile(t, filepath.Join(app, ".flow/project.md"), strings.Replace(string(b), "`echo <frontend-root>`", "`true`", 1))
	rvlGit(t, app, "add", "-A")
	rvlGit(t, app, "commit", "-q", "-m", "smoke only")
	gitDir := filepath.Dir(record)
	if err := os.Chmod(gitDir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(gitDir, 0o755) })
	if rc, out := rvlVisual(t, app, app); rc != 1 || !strings.Contains(out, "stale pass record not removed") {
		t.Errorf("exit %d, want 1 naming the record not removed:\n%s", rc, out)
	}
}

// TestRunVerifyListRecordsTheHeadsTheSpecsWereMappedFrom pins that the
// recorded HEADs are the ones read before the specs were mapped: a commit
// landing in the root while the `specs` row runs, or in the row directory
// while the row runs, is not recorded as covered.
func TestRunVerifyListRecordsTheHeadsTheSpecsWereMappedFrom(t *testing.T) {
	t.Parallel()
	commit := "-c user.name=t -c user.email=t@t commit -q --allow-empty -m late"
	for name, c := range map[string]struct {
		row, specs string
		switchBack bool
	}{
		"root commit while the specs are mapped":        {rvlCanonRow, "| `specs` | `git -C ../../admin-worktrees/req-r1 " + commit + " >/dev/null; echo <frontend-root>` |\n", false},
		"row dir commit while the row runs":             {"git " + commit + "; " + rvlCanonRow, rvlCanonSpecs, false},
		"root HEAD moves during the row and comes back": {"git -C ../../admin-worktrees/req-r1 checkout -q --detach HEAD~1; " + rvlCanonRow, rvlCanonSpecs, true},
	} {
		t.Run(name, func(t *testing.T) {
			app, _, admin, _ := rvlSiblings(t, c.row, c.specs, "")
			if rc, out := rvlVisual(t, app, app); rc != 0 {
				t.Fatalf("canonical: exit %d:\n%s", rc, out)
			}
			if c.switchBack {
				rvlGit(t, admin, "checkout", "-q", "-")
			}
			if _, out := rvlVisual(t, admin, app); !rvlRan(out, "ADMIN") || strings.Contains(out, "not run here") {
				t.Errorf("a commit made after the HEADs were read was recorded as covered:\n%s", out)
			}
		})
	}
}
