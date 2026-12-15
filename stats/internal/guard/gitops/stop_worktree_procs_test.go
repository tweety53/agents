package gitops

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/tweety53/agents/stats/internal/guard/core"
	"github.com/tweety53/agents/stats/internal/guard/guardtest"
)

// swpFake swaps the signal boundary for the test: getpgid answers group per
// pid (other pids are gone), and every kill is recorded; a SIGTERMed pid is
// gone at once.
func swpFake(t *testing.T, group map[int]int) *[]string {
	t.Helper()
	var kills []string
	alive := map[int]bool{}
	for pid := range group {
		alive[pid] = true
	}
	oldKill, oldPgid := swpKill, swpGetpgid
	t.Cleanup(func() { swpKill, swpGetpgid = oldKill, oldPgid })
	swpGetpgid = func(pid int) (int, error) {
		if g, ok := group[pid]; ok {
			return g, nil
		}
		return 0, syscall.ESRCH
	}
	swpKill = func(pid int, sig syscall.Signal) error {
		if sig != 0 {
			kills = append(kills, sig.String()+" "+strconv.Itoa(pid))
		}
		if sig == syscall.SIGTERM {
			alive[pid] = false
		}
		if !alive[pid] {
			return syscall.ESRCH
		}
		return nil
	}
	return &kills
}

// onPath writes an empty executable at path, for a LookPath over PATH to
// find; FakeExec answers every call to it.
func onPath(t *testing.T, path string) {
	t.Helper()
	guardtest.Mkdir(t, filepath.Dir(path))
	if err := os.WriteFile(path, nil, 0o755); err != nil {
		t.Fatal(err)
	}
}

// swpEnv is an env whose PATH holds an `lsof` (found, never run) and whose
// lsof call answers out.
func swpEnv(t *testing.T, out string) *fx {
	t.Helper()
	bin := t.TempDir()
	onPath(t, bin+"/lsof")
	answers := map[string]core.Result{
		bin + "/lsof -nP -d cwd -Fpn": ok(out),
		"ps -o command= -p 7":         ok("sleep 300\n"),
	}
	return newFx(t.TempDir(), answers, map[string]string{"PATH": bin})
}

// A process whose cwd is inside the worktree is SIGTERMed; one outside it is not.
func TestStopWorktreeProcesses(t *testing.T) {
	wt := t.TempDir()
	wt, _ = filepath.EvalSymlinks(wt)
	kills := swpFake(t, map[int]int{7: 7, 8: 8})
	f := swpEnv(t, "p7\nn"+wt+"/src/app\np8\nn/elsewhere\n")
	rc, out, errb := f.run(stopWorktreeProcesses, wt)
	if rc != 0 {
		t.Fatalf("exit %d: %s", rc, errb)
	}
	if strings.Join(*kills, ",") != "terminated 7" {
		t.Errorf("kills %q, want only pid 7 terminated", *kills)
	}
	if out != "STOPPED: 7 "+wt+" — sleep 300\nSTOP-WORKTREE-PROCESSES-OK: 1 stopped\n" {
		t.Errorf("output %q", out)
	}
	if rc, _, _ := f.run(stopWorktreeProcesses); rc != 2 {
		t.Errorf("no argument: exit %d, want 2", rc)
	}
}

// A process of the invoking pipeline's own process group is spared, so the
// pipeline is not killed under the guard; so is a listed process gone by the
// time it is looked at (lsof itself).
func TestStopWorktreeProcessesSparesItsOwnPipeline(t *testing.T) {
	wt := t.TempDir()
	wt, _ = filepath.EvalSymlinks(wt)
	kills := swpFake(t, map[int]int{7: syscall.Getpgrp()})
	f := swpEnv(t, "p7\nn"+wt+"\np9\nn"+wt+"\n")
	rc, out, _ := f.run(stopWorktreeProcesses, wt)
	if rc != 0 || len(*kills) != 0 || out != "STOP-WORKTREE-PROCESSES-OK: 0 stopped\n" {
		t.Errorf("rc %d, kills %q, output %q", rc, *kills, out)
	}

	// The guard's own process and its ancestors (via `ps -o ppid=`) are
	// spared even outside its process group.
	self, parent := os.Getpid(), 4242
	kills = swpFake(t, map[int]int{self: 4241, parent: 4241})
	f = swpEnv(t, "p"+strconv.Itoa(self)+"\nn"+wt+"\np"+strconv.Itoa(parent)+"\nn"+wt+"\n")
	f.fe.Answers["ps -o ppid= -p "+strconv.Itoa(self)] = ok(strconv.Itoa(parent) + "\n")
	f.fe.Answers["ps -o ppid= -p "+strconv.Itoa(parent)] = ok("1\n")
	rc, out, _ = f.run(stopWorktreeProcesses, wt)
	if rc != 0 || len(*kills) != 0 || out != "STOP-WORKTREE-PROCESSES-OK: 0 stopped\n" {
		t.Errorf("ancestors: rc %d, kills %q, output %q", rc, *kills, out)
	}
}

// No lsof on PATH is NA, exit 0; a failing lsof with no output is NA too.
func TestStopWorktreeProcessesNA(t *testing.T) {
	f := newFx(t.TempDir(), nil, map[string]string{"PATH": t.TempDir()})
	if rc, out, _ := f.run(stopWorktreeProcesses, "wt"); rc != 0 || out != "STOP-WORKTREE-PROCESSES-NA: lsof is not on PATH\n" {
		t.Errorf("no lsof: rc %d, output %q", rc, out)
	}
	bin := t.TempDir()
	onPath(t, bin+"/lsof")
	f = newFx(t.TempDir(), map[string]core.Result{bin + "/lsof -nP -d cwd -Fpn": code(1)}, map[string]string{"PATH": bin})
	if rc, out, _ := f.run(stopWorktreeProcesses, "wt"); rc != 0 || out != "STOP-WORKTREE-PROCESSES-NA: lsof failed: exit status 1\n" {
		t.Errorf("lsof failed: rc %d, output %q", rc, out)
	}
}
