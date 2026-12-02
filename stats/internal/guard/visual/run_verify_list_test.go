package visual

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

// TestRunVerifyListRecordsTheVerifyRow pins kan-1033's self-review: given
// the five trailing arguments the list records its own verify row — begin
// before its first command, end once its commands ran (TestRunVerifyListEndsEveryRun
// pins each outcome).
// smoke: core — the verify row a list records for itself
func TestRunVerifyListRecordsTheVerifyRow(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	log := filepath.Join(dir, "calls")
	guardtest.WriteExec(t, filepath.Join(dir, "flow"), "#!/bin/sh\n[ \"$1\" = state ] && exit 0\n[ \"$2\" = dispatches ] && exit 0\necho \"flow $*\" >> "+log+"\n")
	wt, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path := dir + ":" + os.Getenv("PATH")
	environ := append(os.Environ(), "FLOW_GUARD_CACHE_DIR="+guardtest.GuardCache(t), "PATH="+path, "FLOW_SESSION_TOKEN=mf-k1")
	getenv := func(k string) string {
		for i := len(environ) - 1; i >= 0; i-- {
			if v, ok := strings.CutPrefix(environ[i], k+"="); ok {
				return v
			}
		}
		return ""
	}
	run := func(args ...string) (int, string) {
		os.Remove(log)
		var o, e bytes.Buffer
		rc := RunVerifyList(args, core.Env{Getenv: getenv, Environ: func() []string { return environ }, Dir: wt}, &o, &e)
		calls, _ := os.ReadFile(log)
		if strings.Contains(string(calls), "-tokens") {
			t.Errorf("an end carries -tokens:\n%s", calls)
		}
		return rc, string(calls)
	}
	project := func(cmds string) {
		guardtest.WriteFile(t, filepath.Join(wt, ".flow/project.md"), "## test\n\n```bash\n"+cmds+"\n```\n")
	}
	rec := []string{"kan-1", "verify", "mf-k1", "opus", "low"}
	begin := "flow record dispatch begin -C " + wt + " -change kan-1 -role verifier -model opus -effort low -agent-id inline -key verify -session-token mf-k1\n"
	end := "flow record dispatch end -C " + wt + " -change kan-1 -key verify -session-token mf-k1 -outcome completed\n"

	project("echo first >> " + log + "\necho last >> " + log)
	rc, calls := run(append([]string{wt, "test"}, rec...)...)
	if rc != 0 || !strings.HasPrefix(calls, begin) || !strings.HasSuffix(calls, end) || strings.Count(calls, "flow ") != 2 {
		t.Errorf("a passing list: exit %d, calls:\n%s", rc, calls)
	}
	if rc, calls := run(wt, "test", "kan-1", "verify", "-", "opus", "low"); rc != 0 || !strings.HasPrefix(calls, begin) || !strings.HasSuffix(calls, end) {
		t.Errorf("token `-` is the session's own token: exit %d, calls:\n%s", rc, calls)
	}

	project("echo ran >> " + log + "; exit 1")
	if rc, calls := run(append([]string{wt, "test"}, rec...)...); rc != 1 || calls != begin+"ran\n"+strings.Replace(end, "-outcome completed", "-outcome blocked -cause test-failure", 1) {
		t.Errorf("a failing list: exit %d, calls:\n%s", rc, calls)
	}

	project("true")
	if rc, calls := run(wt, "test"); rc != 0 || calls != "" {
		t.Errorf("the two-argument form: exit %d, calls:\n%s", rc, calls)
	}
	for n := 3; n <= 6; n++ {
		if rc, calls := run(append([]string{wt, "test"}, rec[:n-2]...)...); rc != 2 || calls != "" {
			t.Errorf("%d arguments: exit %d, calls %q", n, rc, calls)
		}
	}
}

// TestRunVerifyListStopsOnARefusedBegin pins kan-1032's self-review: a begin
// the store refuses stops the list, exit 4, before any command; a failed end
// never changes the exit code.
func TestRunVerifyListStopsOnARefusedBegin(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	log := filepath.Join(dir, "calls")
	wt, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	environ := append(os.Environ(), "FLOW_GUARD_CACHE_DIR="+guardtest.GuardCache(t), "PATH="+dir+":"+os.Getenv("PATH"))
	getenv := func(k string) string {
		for i := len(environ) - 1; i >= 0; i-- {
			if v, ok := strings.CutPrefix(environ[i], k+"="); ok {
				return v
			}
		}
		return ""
	}
	guardtest.WriteFile(t, filepath.Join(wt, ".flow/project.md"), "## test\n\n```bash\necho ran >> "+log+"\n```\n")
	run := func(flow string) (int, string, string) {
		os.Remove(log)
		guardtest.WriteExec(t, filepath.Join(dir, "flow"), flow)
		var o, e bytes.Buffer
		rc := RunVerifyList([]string{wt, "test", "kan-1", "verify", "mf-k1", "opus", "low"},
			core.Env{Getenv: getenv, Environ: func() []string { return environ }, Dir: wt}, &o, &e)
		calls, _ := os.ReadFile(log)
		return rc, string(calls), e.String()
	}

	rc, calls, stderr := run("#!/bin/sh\ncase \"$3\" in begin) echo 'flow: record dispatch refused: dirty'; exit 2;; esac\n")
	want := "run-verify-list: flow record dispatch begin refused — no command ran: flow: record dispatch refused: dirty"
	if rc != 4 || calls != "" || !strings.Contains(stderr, want) {
		t.Errorf("a refused begin: exit %d, calls %q, stderr %q", rc, calls, stderr)
	}

	if rc, calls, _ := run("#!/bin/sh\ncase \"$3\" in end) exit 1;; esac\n"); rc != 0 || calls != "ran\n" {
		t.Errorf("a failed end: exit %d, calls %q", rc, calls)
	}
}

// TestRunVerifyListRecordsAgainstTheCanonicalWorktree pins kan-1014's
// self-review: verifying a worktree that holds no spectre/changes/<name>, the
// optional eighth argument names the worktree that does, and every recording
// call carries it as -C.
func TestRunVerifyListRecordsAgainstTheCanonicalWorktree(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	log := filepath.Join(dir, "calls")
	guardtest.WriteExec(t, filepath.Join(dir, "flow"), "#!/bin/sh\n[ \"$1\" = state ] && exit 0\n[ \"$2\" = dispatches ] && exit 0\necho \"flow $*\" >> "+log+"\n")
	wt, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	canon, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	guardtest.WriteFile(t, filepath.Join(canon, "spectre/changes/kan-1/tasks.md"), "")
	guardtest.WriteFile(t, filepath.Join(wt, ".flow/project.md"), "## test\n\n```bash\ntrue\n```\n")
	environ := append(os.Environ(), "FLOW_GUARD_CACHE_DIR="+guardtest.GuardCache(t), "PATH="+dir+":"+os.Getenv("PATH"))
	getenv := func(k string) string {
		for i := len(environ) - 1; i >= 0; i-- {
			if v, ok := strings.CutPrefix(environ[i], k+"="); ok {
				return v
			}
		}
		return ""
	}
	run := func(args ...string) (int, string) {
		os.Remove(log)
		var o, e bytes.Buffer
		rc := RunVerifyList(args, core.Env{Getenv: getenv, Environ: func() []string { return environ }, Dir: wt}, &o, &e)
		calls, _ := os.ReadFile(log)
		return rc, string(calls)
	}
	rec := []string{wt, "test", "kan-1", "verify", "mf-k1", "opus", "low"}
	allCarry := func(calls, target string) bool {
		lines := strings.Split(strings.TrimSpace(calls), "\n")
		for _, l := range lines {
			if !strings.Contains(l, " -C "+target+" ") {
				return false
			}
		}
		return len(lines) == 2 // begin, end
	}

	if rc, calls := run(append(rec, canon)...); rc != 0 || !allCarry(calls, canon) {
		t.Errorf("eight arguments: exit %d, calls:\n%s", rc, calls)
	}
	if rc, calls := run(rec...); rc != 0 || !allCarry(calls, wt) {
		t.Errorf("seven arguments: exit %d, calls:\n%s", rc, calls)
	}
	for _, args := range [][]string{rec[:6], append(rec, canon, "extra")} {
		if rc, calls := run(args...); rc != 2 || calls != "" {
			t.Errorf("%d arguments: exit %d, calls %q", len(args), rc, calls)
		}
	}
}

// TestRunVerifyListEndsEveryRun pins kan-1017's self-review: every list that
// began its row ends it -- blocked with cause test-failure on a failure,
// completed otherwise -- and no end
// carries -tokens.
func TestRunVerifyListEndsEveryRun(t *testing.T) {
	smoke.Heavy(t)
	t.Parallel()
	dir := t.TempDir()
	log := filepath.Join(dir, "calls")
	guardtest.WriteExec(t, filepath.Join(dir, "flow"), "#!/bin/sh\n[ \"$1\" = state ] && exit 0\n[ \"$2\" = dispatches ] && exit 0\necho \"flow $*\" >> "+log+"\n")
	wt, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	environ := append(os.Environ(), "FLOW_GUARD_CACHE_DIR="+guardtest.GuardCache(t), "PATH="+dir+":"+os.Getenv("PATH"))
	getenv := func(k string) string {
		for i := len(environ) - 1; i >= 0; i-- {
			if v, ok := strings.CutPrefix(environ[i], k+"="); ok {
				return v
			}
		}
		return ""
	}
	rec := []string{"kan-1", "verify", "mf-k1", "opus", "low"}
	list := "test"
	run := func() (int, string) {
		os.Remove(log)
		var o, e bytes.Buffer
		rc := RunVerifyList(append([]string{wt, list}, rec...), core.Env{Getenv: getenv, Environ: func() []string { return environ }, Dir: wt}, &o, &e)
		calls, _ := os.ReadFile(log)
		return rc, string(calls)
	}
	endWith := func(outcome string) string {
		return "flow record dispatch end -C " + wt + " -change kan-1 -key verify -session-token mf-k1 " + outcome + "\n"
	}
	gitIn := func(t *testing.T, dir string, args ...string) {
		t.Helper()
		if out, err := exec.Command(guardtest.FixtureGit, append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@t"}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	commit := func(cmds, msg string) {
		guardtest.WriteFile(t, filepath.Join(wt, ".flow/project.md"), "## test\n\n```bash\n"+cmds+"\n```\n")
		gitIn(t, wt, "add", "-A")
		gitIn(t, wt, "commit", "-q", "-m", msg)
	}
	guardtest.FixtureRepo(t, wt, guardtest.RepoShape{})

	commit("exit 1", "one")
	if rc, calls := run(); rc != 1 || !strings.HasSuffix(calls, endWith("-outcome blocked -cause test-failure -cause-detail "+filepath.Join(wt, ".git", "flow-verify-failed", "test-0.log"))) {
		t.Errorf("a failing list: exit %d, calls:\n%s", rc, calls)
	}
	commit("true", "two")
	if rc, calls := run(); rc != 0 || !strings.HasSuffix(calls, endWith("-outcome completed")) {
		t.Errorf("a green list: exit %d, calls:\n%s", rc, calls)
	}
	guardtest.WriteFile(t, filepath.Join(wt, ".flow/project.md"), "## test\n\n```bash\ntrue\n```\n\n## visual verification\n\n| Setting | Value |\n|---------|-------|\n| `ui paths` | `web/src/**` |\n| `screenshots` | `web/tests/visual` |\n\n| Command | Runs |\n|---------|------|\n| `verify` | `echo VISUAL-RAN <specs>` |\n| `capture` | `true <spec>` |\n")
	gitIn(t, wt, "add", "-A")
	gitIn(t, wt, "commit", "-q", "-m", "visual")
	if rc, calls := run(); rc != 0 || !strings.HasSuffix(calls, endWith("-outcome completed")) {
		t.Errorf("a green list with a visual verify: exit %d, calls:\n%s", rc, calls)
	}
	guardtest.WriteFile(t, filepath.Join(wt, "web/src/a.tsx"), "x\n")
	gitIn(t, wt, "add", "-A")
	gitIn(t, wt, "commit", "-q", "-m", "ui")
	if rc, calls := run(); rc != 0 || !strings.HasSuffix(calls, endWith("-outcome completed")) {
		t.Errorf("a green list whose visual verify ran: exit %d, calls:\n%s", rc, calls)
	}
	// A lint list whose every command is skipped ends completed, never skipped.
	list = "lint"
	guardtest.WriteFile(t, filepath.Join(wt, ".flow/project.md"), "## lint\n\n```bash\ntrue\n```\n")
	gitIn(t, wt, "add", "-A")
	gitIn(t, wt, "commit", "-q", "-m", "three")
	if rc, calls := run(); rc != 0 || !strings.HasSuffix(calls, endWith("-outcome completed")) {
		t.Errorf("a green lint list: exit %d, calls:\n%s", rc, calls)
	}
	if rc, calls := run(); rc != 0 || !strings.HasSuffix(calls, endWith("-outcome completed")) {
		t.Errorf("an all-skipped lint list: exit %d, calls:\n%s", rc, calls)
	}
	// A blocked lint group is never masked by the test group ending the same
	// row later, whether that test group ends skipped or completed.
	guardtest.WriteFile(t, filepath.Join(wt, ".flow/project.md"), "## lint\n\n```bash\nexit 1\n```\n\n## test\n\n```bash\ntrue\n```\n")
	gitIn(t, wt, "add", "-A")
	gitIn(t, wt, "commit", "-q", "-m", "four")
	list = "test"
	run()
	list = "lint"
	if rc, calls := run(); rc != 1 || !strings.HasSuffix(calls, endWith("-outcome blocked -cause test-failure -cause-detail "+filepath.Join(wt, ".git", "flow-verify-failed", "lint-0.log"))) {
		t.Errorf("a failing lint list: exit %d, calls:\n%s", rc, calls)
	}
	list = "test"
	if rc, calls := run(); rc != 0 || !strings.HasSuffix(calls, endWith("-outcome blocked -cause test-failure")) {
		t.Errorf("a skipped test list after a blocked lint: exit %d, calls:\n%s", rc, calls)
	}
	guardtest.WriteFile(t, filepath.Join(wt, ".flow/project.md"), "## lint\n\n```bash\nexit 1\n```\n\n## test\n\n```bash\necho changed\n```\n")
	gitIn(t, wt, "add", "-A")
	gitIn(t, wt, "commit", "-q", "-m", "five")
	if rc, calls := run(); rc != 0 || !strings.HasSuffix(calls, endWith("-outcome blocked -cause test-failure")) {
		t.Errorf("a completed test list after a blocked lint: exit %d, calls:\n%s", rc, calls)
	}
	list = "lint"
	guardtest.WriteFile(t, filepath.Join(wt, ".flow/project.md"), "## lint\n\n```bash\ntrue\n```\n\n## test\n\n```bash\ntrue\n```\n")
	gitIn(t, wt, "add", "-A")
	gitIn(t, wt, "commit", "-q", "-m", "six")
	run()
	list = "test"
	if rc, calls := run(); rc != 0 || !strings.HasSuffix(calls, endWith("-outcome completed")) {
		t.Errorf("a test list after a lint list re-run green: exit %d, calls:\n%s", rc, calls)
	}
	// Both groups run at once under one key, so either may end first: a
	// blocked test group is never masked by the lint group ending green later
	// (kan-1058 self-review, R2).
	guardtest.WriteFile(t, filepath.Join(wt, ".flow/project.md"), "## lint\n\n```bash\ntrue\n```\n\n## test\n\n```bash\nexit 1\n```\n")
	gitIn(t, wt, "add", "-A")
	gitIn(t, wt, "commit", "-q", "-m", "seven")
	if rc, calls := run(); rc != 1 || !strings.HasSuffix(calls, endWith("-outcome blocked -cause test-failure -cause-detail "+filepath.Join(wt, ".git", "flow-verify-failed", "test-0.log"))) {
		t.Errorf("a failing test list: exit %d, calls:\n%s", rc, calls)
	}
	list = "lint"
	if rc, calls := run(); rc != 0 || !strings.HasSuffix(calls, endWith("-outcome blocked -cause test-failure")) {
		t.Errorf("a green lint list after a blocked test: exit %d, calls:\n%s", rc, calls)
	}
}

// TestRunVerifyListLeavesTheRowOpenWhileASiblingRuns pins kan-1086
// self-review, F3: lint and test share one row, and a group that ends green
// while its sibling still runs — or was killed before its end — records no
// end; the last group to finish ends the row.
func TestRunVerifyListLeavesTheRowOpenWhileASiblingRuns(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	log := filepath.Join(dir, "calls")
	gate := filepath.Join(dir, "go")
	guardtest.WriteExec(t, filepath.Join(dir, "flow"), "#!/bin/sh\n[ \"$1\" = state ] && exit 0\n[ \"$2\" = dispatches ] && exit 0\necho \"flow $*\" >> "+log+"\n")
	wt, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	environ := append(os.Environ(), "FLOW_GUARD_CACHE_DIR="+guardtest.GuardCache(t), "PATH="+dir+":"+os.Getenv("PATH"))
	getenv := func(k string) string {
		for i := len(environ) - 1; i >= 0; i-- {
			if v, ok := strings.CutPrefix(environ[i], k+"="); ok {
				return v
			}
		}
		return ""
	}
	git := func(args ...string) string {
		t.Helper()
		out, err := exec.Command(guardtest.FixtureGit, append([]string{"-C", wt, "-c", "user.name=t", "-c", "user.email=t@t"}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	run := func(list string) int {
		var o, e bytes.Buffer
		return RunVerifyList([]string{wt, list, "kan-1", "verify", "mf-k1", "opus", "low"},
			core.Env{Getenv: getenv, Environ: func() []string { return environ }, Dir: wt}, &o, &e)
	}
	calls := func() string { b, _ := os.ReadFile(log); return string(b) }
	guardtest.FixtureRepo(t, wt, guardtest.RepoShape{})
	guardtest.WriteFile(t, filepath.Join(wt, ".flow/project.md"),
		"## lint\n\n```bash\ntrue\n```\n\n## test\n\n```bash\nwhile [ ! -f "+gate+" ]; do sleep 0.05; done\n```\n")
	git("add", "-A")
	git("commit", "-q", "-m", "one")

	done := make(chan int)
	go func() { done <- run("test") }()
	for deadline := time.Now().Add(30 * time.Second); !strings.Contains(calls(), "dispatch begin"); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the test group never began")
		}
	}
	before := len(calls())
	if rc := run("lint"); rc != 0 {
		t.Fatalf("lint exit %d", rc)
	}
	lint := calls()[before:]
	if !strings.Contains(lint, "dispatch begin") || strings.Contains(lint, "dispatch end") {
		t.Errorf("a lint group ending green while test runs must begin and not end the row, calls:\n%s", lint)
	}
	guardtest.WriteFile(t, gate, "")
	if rc := <-done; rc != 0 {
		t.Fatalf("test exit %d", rc)
	}
	all := strings.Split(strings.TrimRight(calls(), "\n"), "\n")
	if last := all[len(all)-1]; !strings.Contains(last, "dispatch end") || !strings.HasSuffix(last, "-outcome completed") {
		t.Errorf("the last group to finish must end the row completed, last call %q", last)
	}

	// A test group killed before its end leaves its running mark: a later
	// green lint group leaves the row open for the parent.
	guardtest.WriteFile(t, git("rev-parse", "--path-format=absolute", "--git-path", "flow-verify-running-verify-mf-k1-test"), "")
	os.Remove(log)
	if rc := run("lint"); rc != 0 {
		t.Fatalf("lint exit %d", rc)
	}
	if c := calls(); strings.Contains(c, "dispatch end") {
		t.Errorf("a green lint group beside a killed test group's mark must not end the row, calls:\n%s", c)
	}
}

// TestRunVerifyListSurvivesAClosedStdout pins decision f6-ignore-sigpipe
// (kan-1037): with stdout a pipe whose reader is gone (`| head`), the list is
// not killed by SIGPIPE and still records its row's end. The guard runs in a
// child copy of this test binary, since SIGPIPE ends its process.
func TestRunVerifyListSurvivesAClosedStdout(t *testing.T) {
	smoke.Heavy(t)
	t.Parallel()
	if wt := os.Getenv("RVL_SIGPIPE_WT"); wt != "" {
		os.Exit(RunVerifyList([]string{wt, "test", "kan-1", "verify", "mf-k1", "opus", "low"},
			core.Env{Getenv: os.Getenv, Environ: os.Environ, Dir: wt}, os.Stdout, os.Stderr))
	}
	dir := t.TempDir()
	log := filepath.Join(dir, "calls")
	guardtest.WriteExec(t, filepath.Join(dir, "flow"), "#!/bin/sh\n[ \"$1\" = state ] && exit 0\n[ \"$2\" = dispatches ] && exit 0\necho \"flow $*\" >> "+log+"\n")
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
	cmd.Env = append(os.Environ(), "RVL_SIGPIPE_WT="+wt, "FLOW_GUARD_CACHE_DIR="+guardtest.GuardCache(t),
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
	calls, _ := os.ReadFile(log)
	if want := "flow record dispatch end -C " + wt + " -change kan-1 -key verify -session-token mf-k1 -outcome completed\n"; !strings.HasSuffix(string(calls), want) {
		t.Errorf("err %v, calls:\n%s\nwant the row's end %q; stderr %q", err, calls, want, stderr.String())
	}
}

// TestRunVerifyListKeepsSIGPIPEForCommands pins decision f6-ignore-sigpipe's
// Notify form: a list command's pipeline producer still dies of SIGPIPE (141),
// which an inherited signal.Ignore would turn into an EPIPE write error.
func TestRunVerifyListKeepsSIGPIPEForCommands(t *testing.T) {
	t.Setenv("FLOW_GUARD_CACHE_DIR", guardtest.GuardCache(t))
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
	return rvlRunRows(t, dir, path, extra, nil, args...)
}

// rvlRunRows is rvlRunEnv with dispatches standing for `flow record
// dispatches` when set.
func rvlRunRows(t *testing.T, dir, path string, extra []string, dispatches func(string) ([]byte, error), args ...string) (int, string) {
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
	environ := append(os.Environ(), "FLOW_GUARD_CACHE_DIR="+guardtest.GuardCache(t), "PATH="+strings.Join(bare, ":"), "FLOW_VERIFY_FULL=", rvlOperatorFull+"=")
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
	rc := RunVerifyList(args, core.Env{Getenv: getenv, Environ: func() []string { return environ }, Dir: dir, Dispatches: dispatches}, &o, &e)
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

// TestRunVerifyListRefusesAnOffContractKey pins the kan-1067 self-review fix,
// 1-C: a recording key that does not fold to verify or verify-<repository
// name> is refused, exit 2, before the begin and before any command.
func TestRunVerifyListRefusesAnOffContractKey(t *testing.T) {
	smoke.Heavy(t)
	t.Parallel()
	dir := t.TempDir()
	log := filepath.Join(dir, "calls")
	guardtest.WriteExec(t, filepath.Join(dir, "flow"), "#!/bin/sh\n[ \"$1\" = state ] && exit 0\n[ \"$2\" = dispatches ] && exit 0\necho \"flow $*\" >> "+log+"\n")
	tmp, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	wt := filepath.Join(tmp, "repo-x")
	guardtest.FixtureRepo(t, wt, guardtest.RepoShape{})
	environ := append(os.Environ(), "FLOW_GUARD_CACHE_DIR="+guardtest.GuardCache(t), "PATH="+dir+":"+os.Getenv("PATH"))
	getenv := func(k string) string {
		for i := len(environ) - 1; i >= 0; i-- {
			if v, ok := strings.CutPrefix(environ[i], k+"="); ok {
				return v
			}
		}
		return ""
	}
	run := func(on, key string) (int, string, string) {
		os.Remove(log)
		var o, e bytes.Buffer
		rc := RunVerifyList([]string{on, "lint", "kan-1", key, "mf-k1", "opus", "low"}, core.Env{Getenv: getenv, Environ: func() []string { return environ }, Dir: on}, &o, &e)
		calls, _ := os.ReadFile(log)
		return rc, string(calls), e.String()
	}
	project := func(on string) {
		guardtest.WriteFile(t, filepath.Join(on, ".flow/project.md"), "## lint\n\n```bash\ntrue\n```\n")
	}
	project(wt)
	base := filepath.Base(wt)
	admitted := func(on, key string) {
		rc, calls, errs := run(on, key)
		if rc != 0 || !strings.HasPrefix(calls, "flow record dispatch begin ") || !strings.Contains(strings.SplitN(calls, "\n", 2)[0], "-key "+key+" ") {
			t.Errorf("key %s on %s: exit %d, calls %q, stderr %q", key, on, rc, calls, errs)
		}
	}
	for _, key := range []string{"verify", "verify-2", "verify-fix-1", "verify-" + base, "verify-fix-2-" + base} {
		admitted(wt, key)
	}
	for _, key := range []string{"verify-fix-1b", "verify-2b", "verify-other"} {
		rc, calls, errs := run(wt, key)
		if rc != 2 || calls != "" || !strings.Contains(errs, key) || !strings.Contains(errs, "verify.md") {
			t.Errorf("key %s: exit %d, calls %q, stderr %q", key, rc, calls, errs)
		}
	}
	guardtest.GitRun(t, wt, "commit", "-q", "--allow-empty", "-m", "init")
	other := filepath.Join(tmp, "other")
	guardtest.GitRun(t, wt, "worktree", "add", "-q", other)
	project(other)
	admitted(other, "verify-"+base)
}

// TestRunVerifyListRecordsHead pins verify-row-records-head: the recording
// begin carries `-diff-base` with the HEAD of the verified worktree (the first
// argument), never the canonical one.
func TestRunVerifyListRecordsHead(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	log := filepath.Join(dir, "calls")
	guardtest.WriteExec(t, filepath.Join(dir, "flow"), "#!/bin/sh\n[ \"$1\" = state ] && exit 0\n[ \"$2\" = dispatches ] && exit 0\necho \"flow $*\" >> "+log+"\n")
	wt, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	canon, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	guardtest.WriteFile(t, filepath.Join(wt, ".flow/project.md"), "## test\n\n```bash\ntrue\n```\n")
	guardtest.FixtureRepo(t, wt, guardtest.RepoShape{})
	guardtest.GitRun(t, wt, "add", "-A")
	guardtest.GitRun(t, wt, "commit", "-qm", "a")
	guardtest.FixtureRepo(t, canon, guardtest.RepoShape{Commit: "c"})
	head := func(d string) string {
		out, err := exec.Command("git", "-C", d, "rev-parse", "HEAD").Output()
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(out))
	}
	environ := append(os.Environ(), "FLOW_GUARD_CACHE_DIR="+guardtest.GuardCache(t), "PATH="+dir+":"+os.Getenv("PATH"))
	getenv := func(k string) string {
		for i := len(environ) - 1; i >= 0; i-- {
			if v, ok := strings.CutPrefix(environ[i], k+"="); ok {
				return v
			}
		}
		return ""
	}
	var o, e bytes.Buffer
	rc := RunVerifyList([]string{wt, "test", "kan-1", "verify", "mf-k1", "opus", "low", canon}, core.Env{Getenv: getenv, Environ: func() []string { return environ }, Dir: wt}, &o, &e)
	calls, _ := os.ReadFile(log)
	first := strings.SplitN(string(calls), "\n", 2)[0]
	if rc != 0 || !strings.HasPrefix(first, "flow record dispatch begin ") || !strings.HasSuffix(first, " -diff-base "+head(wt)) {
		t.Fatalf("exit %d, begin %q, want -diff-base %s\n%s", rc, first, head(wt), e.String())
	}
}

// TestProjectTestListRunsGoSuitesOnACoreShare pins the kan-1052 self-review
// fix (F5): the `## test` list's suites run at once, so each Go suite's
// command runs under a third of the cores — both `-race` suites taking every
// core starved the SPA suite until a 235 ms vitest test passed its 5 s
// timeout.
func TestProjectTestListRunsGoSuitesOnACoreShare(t *testing.T) {
	t.Parallel()
	const share = "GOMAXPROCS=$(( ($(getconf _NPROCESSORS_ONLN) + 2) / 3 ))"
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
	environ := append(os.Environ(), "FLOW_GUARD_CACHE_DIR="+guardtest.GuardCache(t))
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
	environ := append(os.Environ(), "FLOW_GUARD_CACHE_DIR="+guardtest.GuardCache(t))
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
// in every command's environment, -full puts FLOW_VERIFY_FULL=1 there and
// records its row like any run.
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
	calls, _ := os.ReadFile(log)
	for _, want := range []string{"dispatch begin", "-role verifier", "-outcome completed"} {
		if !strings.Contains(string(calls), want) {
			t.Errorf("flow log lacks %q:\n%s", want, calls)
		}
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

// rvlRows is a `flow record dispatches` answer of verifier rows, key then
// diffBase.
func rvlRows(t *testing.T, pairs ...string) func(string) ([]byte, error) {
	t.Helper()
	var rows []map[string]string
	for i := 0; i < len(pairs); i += 2 {
		rows = append(rows, map[string]string{"key": pairs[i], "role": "verifier", "diffBase": pairs[i+1]})
	}
	b, err := json.Marshal(rows)
	if err != nil {
		t.Fatal(err)
	}
	return func(string) ([]byte, error) { return b, nil }
}

// TestRunVerifyListRefusesAnUnsuffixedKeyInAMultiWorktreeChange pins
// f5-verify-key-suffix (kan-1099 self-review, F5): a key folding to bare
// `verify` is refused when the change's state record holds more than one
// worktree, before any `begin`; the suffixed key, or a one-worktree change,
// runs.
func TestRunVerifyListRefusesAnUnsuffixedKeyInAMultiWorktreeChange(t *testing.T) {
	t.Parallel()
	tmp, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	wt := filepath.Join(tmp, "repo-a")
	if err := os.MkdirAll(wt, 0o755); err != nil {
		t.Fatal(err)
	}
	guardtest.WriteFile(t, filepath.Join(wt, ".flow/project.md"), "## lint\n\n```bash\ntrue\n```\n")
	run := func(state, key string) (int, string, string) {
		dir, log := rvlFlowStub(t, state, 0)
		environ := append(os.Environ(), "FLOW_GUARD_CACHE_DIR="+guardtest.GuardCache(t), "PATH="+dir+":"+os.Getenv("PATH"))
		getenv := func(k string) string {
			for i := len(environ) - 1; i >= 0; i-- {
				if v, ok := strings.CutPrefix(environ[i], k+"="); ok {
					return v
				}
			}
			return ""
		}
		var o, e bytes.Buffer
		rc := RunVerifyList([]string{wt, "lint", "kan-1", key, "mf-k1", "sonnet", "medium", wt}, core.Env{Getenv: getenv, Environ: func() []string { return environ }, Dir: wt}, &o, &e)
		calls, _ := os.ReadFile(log)
		return rc, string(calls), e.String()
	}
	two := rvlStateJSON(t, map[string]string{wt: "abc", filepath.Join(tmp, "repo-b"): "def"})
	one := rvlStateJSON(t, map[string]string{wt: "abc"})
	if rc, calls, errs := run(two, "verify-fix-5"); rc != 2 || strings.Contains(calls, "record dispatch begin") || !strings.Contains(errs, "-<repository name>") {
		t.Errorf("unsuffixed key, two worktrees: exit %d, calls %q, stderr %q", rc, calls, errs)
	}
	if rc, calls, errs := run(two, "verify-fix-5-repo-a"); rc != 0 || !strings.Contains(calls, "record dispatch begin") {
		t.Errorf("suffixed key, two worktrees: exit %d, calls %q, stderr %q", rc, calls, errs)
	}
	if rc, calls, errs := run(one, "verify-fix-5"); rc != 0 || !strings.Contains(calls, "record dispatch begin") {
		t.Errorf("unsuffixed key, one worktree: exit %d, calls %q, stderr %q", rc, calls, errs)
	}
}

// TestRunVerifyListAppliesPrepareWorkspace pins f16-run-prepares-workspace
// (kan-1099 self-review, F16): the list runs prepare-workspace itself and
// gives every command its KEY=value lines, the caller's own value winning; a
// failing prepare-workspace stops the list, exit 2, before any command.
func TestRunVerifyListAppliesPrepareWorkspace(t *testing.T) {
	t.Parallel()
	iso := func(res string) string {
		return "## workspace isolation\n\n| Resource | Variable | Default | In a workspace |\n|----------|----------|---------|----------------|\n" +
			"| `" + res + "` | `FRONTEND_URL` | `http://localhost:3000` | `http://localhost:4290` |\n" + guardtest.ProjectCommands +
			"\n## lint\n\n```bash\ntouch ran\nprintf '%s\\n' \"$FRONTEND_URL\" > out.txt\n```\n"
	}
	run := func(wt string, extra ...string) (int, string) {
		environ := append(append(slices.DeleteFunc(os.Environ(), func(kv string) bool { return strings.HasPrefix(kv, "FRONTEND_URL=") }), "FLOW_GUARD_CACHE_DIR="+guardtest.GuardCache(t)), extra...)
		getenv := func(k string) string {
			for i := len(environ) - 1; i >= 0; i-- {
				if v, ok := strings.CutPrefix(environ[i], k+"="); ok {
					return v
				}
			}
			return ""
		}
		var o, e bytes.Buffer
		rc := RunVerifyList([]string{wt, "lint"}, core.Env{Getenv: getenv, Environ: func() []string { return environ }, Dir: wt}, &o, &e)
		b, _ := os.ReadFile(filepath.Join(wt, "out.txt"))
		return rc, strings.TrimSpace(string(b)) + "\n" + o.String() + e.String()
	}
	wt := guardtest.ProjectRepo(t, "demo", iso("url"))
	if _, out := run(wt); !strings.HasPrefix(out, "http://localhost:4290\n") {
		t.Errorf("unset: out.txt not the workspace value:\n%s", out)
	}
	if _, out := run(wt, "FRONTEND_URL=mine"); !strings.HasPrefix(out, "mine\n") {
		t.Errorf("caller's value: out.txt not mine:\n%s", out)
	}
	bad := guardtest.ProjectRepo(t, "demo", iso("widget"))
	if rc, out := run(bad); rc != 2 || strings.Contains(out, "`touch ran`") {
		t.Errorf("failing prepare-workspace: exit %d, a command ran:\n%s", rc, out)
	}
	// A /flow-fast or /flow-interactive worktree is on `<name>`, carries no
	// workspace, and ran the list before f16: it still does, with no value.
	fast := guardtest.ProjectRepo(t, "demo", iso("url"))
	guardtest.GitRun(t, fast, "checkout", "-q", "-b", "kan-1-demo")
	if rc, out := run(fast); rc != 0 || !strings.HasPrefix(out, "\n") || !strings.Contains(out, "`touch ran`") {
		t.Errorf("a worktree on a bare <name> branch: exit %d, want 0, the list run and no workspace value:\n%s", rc, out)
	}
}

// TestRunVerifyListAbortsTheSupersededOpenRow pins kan-1099 self-review F11:
// a verify group's begin ends `-outcome aborted` the open inline verifier row
// of its own token and group that a killed run left, and nothing else.
func TestRunVerifyListAbortsTheSupersededOpenRow(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	log := filepath.Join(dir, "calls")
	rows := `[{"key":"verify-a","role":"verifier","agentId":"inline","sessionToken":"mf-k1"},` +
		`{"key":"verify-b","role":"verifier","agentId":"inline","sessionToken":"mf-k1"},` +
		`{"key":"verify-fix-1-a","role":"verifier","agentId":"inline","sessionToken":"mf-k1"},` +
		`{"key":"verify-a","role":"verifier","agentId":"inline","sessionToken":"mf-other"},` +
		`{"key":"verify-2-a","role":"verifier","agentId":"inline","sessionToken":"mf-k1","outcome":"completed"}]`
	wt, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	a := filepath.Join(wt, "a")
	guardtest.FixtureRepo(t, a, guardtest.RepoShape{})
	guardtest.WriteFile(t, filepath.Join(a, ".flow/project.md"), "## lint\n\n```bash\necho ran >> "+log+"\n```\n")
	environ := append(os.Environ(), "FLOW_GUARD_CACHE_DIR="+guardtest.GuardCache(t), "PATH="+dir+":"+os.Getenv("PATH"))
	getenv := func(k string) string {
		for i := len(environ) - 1; i >= 0; i-- {
			if v, ok := strings.CutPrefix(environ[i], k+"="); ok {
				return v
			}
		}
		return ""
	}
	run := func(endRC int) (int, string, string) {
		os.Remove(log)
		guardtest.WriteExec(t, filepath.Join(dir, "flow"), fmt.Sprintf("#!/bin/sh\n[ \"$1\" = state ] && exit 0\n"+
			"[ \"$2\" = dispatches ] && { echo '%s'; exit 0; }\necho \"flow $*\" >> %s\n"+
			"[ \"$3\" = end ] && echo nope && exit %d\nexit 0\n", rows, log, endRC))
		var o, e bytes.Buffer
		rc := RunVerifyList([]string{a, "lint", "kan-1", "verify-fix-1-a", "mf-k1", "opus", "low"},
			core.Env{Getenv: getenv, Environ: func() []string { return environ }, Dir: a}, &o, &e)
		calls, _ := os.ReadFile(log)
		return rc, string(calls), e.String()
	}
	abort := "flow record dispatch end -C " + a + " -change kan-1 -key verify-a -session-token mf-k1 -outcome aborted\n"
	rc, calls, _ := run(0)
	if i := strings.Index(calls, "dispatch begin"); rc != 0 || !strings.HasPrefix(calls, abort) || i < len(abort) ||
		strings.Count(calls, "-outcome aborted") != 1 {
		t.Errorf("the superseded row must be ended aborted before the begin, alone: exit %d, calls:\n%s", rc, calls)
	}
	rc, calls, stderr := run(1)
	if !strings.Contains(stderr, "superseded row verify-a failed") || !strings.Contains(calls, "ran\n") {
		t.Errorf("a failing abort must warn and run the list: exit %d, stderr %q, calls:\n%s", rc, stderr, calls)
	}
}

// TestRunVerifyListPadsAFastCompletedRow pins the store's inline window: a
// list that runs in milliseconds still ends its completed row no sooner than
// the three seconds the store demands, or the end is refused (kan-1157).
func TestRunVerifyListPadsAFastCompletedRow(t *testing.T) {
	smoke.Heavy(t)
	t.Parallel()
	dir := t.TempDir()
	guardtest.WriteExec(t, filepath.Join(dir, "flow"), "#!/bin/sh\n[ \"$1\" = state ] && exit 0\n[ \"$2\" = dispatches ] && exit 0\n[ \"$3\" = begin ] && touch "+dir+"/begin\n[ \"$3\" = end ] && touch "+dir+"/end\nexit 0\n")
	wt, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	guardtest.FixtureRepo(t, wt, guardtest.RepoShape{})
	guardtest.WriteFile(t, filepath.Join(wt, ".flow/project.md"), "## test\n\n```bash\ntrue\n```\n")
	if out, err := exec.Command(guardtest.FixtureGit, "-C", wt, "add", "-A").CombinedOutput(); err != nil {
		t.Fatalf("git add: %v\n%s", err, out)
	}
	if out, err := exec.Command(guardtest.FixtureGit, "-C", wt, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "x").CombinedOutput(); err != nil {
		t.Fatalf("git commit: %v\n%s", err, out)
	}
	environ := append(os.Environ(), "FLOW_GUARD_CACHE_DIR="+guardtest.GuardCache(t), "PATH="+dir+":"+os.Getenv("PATH"))
	getenv := func(k string) string {
		for i := len(environ) - 1; i >= 0; i-- {
			if v, ok := strings.CutPrefix(environ[i], k+"="); ok {
				return v
			}
		}
		return ""
	}
	var o, e bytes.Buffer
	if rc := RunVerifyList([]string{wt, "test", "kan-1", "verify", "mf-k1", "opus", "low"}, core.Env{Getenv: getenv, Environ: func() []string { return environ }, Dir: wt}, &o, &e); rc != 0 {
		t.Fatalf("exit %d:\n%s%s", rc, o.String(), e.String())
	}
	b, err1 := os.Stat(filepath.Join(dir, "begin"))
	en, err2 := os.Stat(filepath.Join(dir, "end"))
	if err1 != nil || err2 != nil {
		t.Fatalf("begin/end marks: %v, %v", err1, err2)
	}
	if d := en.ModTime().Sub(b.ModTime()); d < 3*time.Second {
		t.Errorf("a fast completed row closed %s after its begin, want at least 3s", d)
	}
}

// TestRunVerifyListUsageNamesAnExitOnStdout pins that a usage refusal prints a report-shaped
// `— exit 2` line on stdout, so a reader counting `— exit [1-9]` lines never reads it as green.
func TestRunVerifyListUsageNamesAnExitOnStdout(t *testing.T) {
	t.Parallel()
	var out, errb bytes.Buffer
	rc := core.Registry["run-verify-list"]([]string{t.TempDir(), "lint", "-caller-agent", "x"}, core.Env{Getenv: func(string) string { return "" }, Environ: os.Environ, Dir: t.TempDir()}, &out, &errb)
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

// TestRunVerifyListPadsOnlyARecordedRun: the wait out to the store's inline
// window guards a recorded row's end; a run recording nothing never waits.
func TestRunVerifyListPadsOnlyARecordedRun(t *testing.T) {
	t.Parallel()
	repo := rvlFullRepo(t, "true\n")
	start := time.Now()
	if rc, out := rvlRunIn(t, repo, "", repo, "test"); rc != 0 || time.Since(start) >= 3*time.Second {
		t.Errorf("exit %d after %v, want 0 well inside the 3.1 s pad:\n%s", rc, time.Since(start), out)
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
