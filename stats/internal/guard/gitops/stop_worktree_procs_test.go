package gitops

import (
	"bytes"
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

// stop runs StopProcesses over the worktrees and returns its count, its NA reason and its output.
func (f *fx) stop(wts ...string) (int, string, string) {
	var o bytes.Buffer
	n, na := StopProcesses(f.env, wts, &o)
	return n, na, o.String()
}

// A process whose cwd is inside the worktree is SIGTERMed; one outside it is not.
func TestStopWorktreeProcesses(t *testing.T) {
	wt := t.TempDir()
	wt, _ = filepath.EvalSymlinks(wt)
	kills := swpFake(t, map[int]int{7: 7, 8: 8})
	f := swpEnv(t, "p7\nn"+wt+"/src/app\np8\nn/elsewhere\n")
	n, na, out := f.stop(wt)
	if na != "" || n != 1 {
		t.Fatalf("stopped %d, na %q", n, na)
	}
	if strings.Join(*kills, ",") != "terminated 7" {
		t.Errorf("kills %q, want only pid 7 terminated", *kills)
	}
	if out != "STOPPED: 7 "+wt+" — sleep 300\n" {
		t.Errorf("output %q", out)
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
	n, _, out := f.stop(wt)
	if n != 0 || len(*kills) != 0 || out != "" {
		t.Errorf("n %d, kills %q, output %q", n, *kills, out)
	}

	// The guard's own process and its ancestors (via `ps -o ppid=`) are
	// spared even outside its process group.
	self, parent := os.Getpid(), 4242
	kills = swpFake(t, map[int]int{self: 4241, parent: 4241})
	f = swpEnv(t, "p"+strconv.Itoa(self)+"\nn"+wt+"\np"+strconv.Itoa(parent)+"\nn"+wt+"\n")
	f.fe.Answers["ps -o ppid= -p "+strconv.Itoa(self)] = ok(strconv.Itoa(parent) + "\n")
	f.fe.Answers["ps -o ppid= -p "+strconv.Itoa(parent)] = ok("1\n")
	n, _, out = f.stop(wt)
	if n != 0 || len(*kills) != 0 || out != "" {
		t.Errorf("ancestors: n %d, kills %q, output %q", n, *kills, out)
	}
}

// No lsof on PATH is NA; a failing lsof with no output is NA too.
func TestStopWorktreeProcessesNA(t *testing.T) {
	f := newFx(t.TempDir(), nil, map[string]string{"PATH": t.TempDir()})
	if _, na, _ := f.stop("wt"); na != "lsof is not on PATH" {
		t.Errorf("no lsof: na %q", na)
	}
	bin := t.TempDir()
	onPath(t, bin+"/lsof")
	f = newFx(t.TempDir(), map[string]core.Result{bin + "/lsof -nP -d cwd -Fpn": code(1)}, map[string]string{"PATH": bin})
	if _, na, _ := f.stop("wt"); na != "lsof failed: exit status 1" {
		t.Errorf("lsof failed: na %q", na)
	}
}
