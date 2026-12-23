package main

import (
	"bytes"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tweety53/agents/stats/internal/config"
	"github.com/tweety53/agents/stats/internal/guard/core"
)

func TestUnknownGuardExits2(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	if code := runGuard([]string{"no-such-guard"}, nil, &stdout, &stderr); code != 2 {
		t.Fatalf("exit = %d, want 2", code)
	}
	if !strings.Contains(stderr.String(), "unknown guard no-such-guard") {
		t.Fatalf("stderr = %q, want it to name the unknown guard", stderr.String())
	}
	if stdout.Len() != 0 {
		t.Fatalf("stdout = %q, want empty", stdout.String())
	}
}

func TestNoGuardNameExits2(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	if code := runGuard(nil, nil, &stdout, &stderr); code != 2 {
		t.Fatalf("exit = %d, want 2", code)
	}
	if !strings.Contains(stderr.String(), "usage: flow-guard <name> [arguments]") {
		t.Fatalf("stderr = %q, want the usage", stderr.String())
	}
}

// TestRunGuardHandsGuardsTheFlowCLI: the Env runGuard builds runs flow commands
// in process. Not parallel: it adds a probe to the guard registry.
func TestRunGuardHandsGuardsTheFlowCLI(t *testing.T) {
	registry["flow-probe"] = func(_ []string, env core.Env, stdout, stderr io.Writer) int {
		return env.Flow(env, []string{"state", "dir"}, nil, stdout, stderr)
	}
	defer delete(registry, "flow-probe")
	var stdout, stderr bytes.Buffer
	if code := runGuard([]string{"flow-probe"}, &core.Reasons{}, &stdout, &stderr); code != 0 || stdout.Len() == 0 {
		t.Fatalf("flow state dir = %d %q, want 0 and a directory\nstderr: %s", code, stdout.String(), stderr.String())
	}
}

// A -caller-agent right after the guard name names the agent outright: main drops it and exports
// the agent, so the guard sees its own arguments and every flow it runs
// carries the agent's token.
func TestCallerAgentAfterTheNameIsExported(t *testing.T) {
	t.Setenv("FLOW_CALLER_AGENT", "")
	got := callerArgs([]string{"integrate-change", "-caller-agent", "a7", "prepare", "x"})
	if strings.Join(got, " ") != "integrate-change prepare x" || os.Getenv("FLOW_CALLER_AGENT") != "a7" {
		t.Fatalf("callerArgs = %q, FLOW_CALLER_AGENT %q; want integrate-change prepare x, a7", got, os.Getenv("FLOW_CALLER_AGENT"))
	}
	if got := callerArgs([]string{"hook"}); strings.Join(got, " ") != "hook" {
		t.Fatalf("callerArgs(hook) = %q", got)
	}
}

// TestGuardFlowRunsInTheGuardsEnv: a flow command a guard runs in process
// takes its project from -C, its relative paths from Env.Dir and flowd's
// address from the guard's Getenv, never from this process.
func TestGuardFlowRunsInTheGuardsEnv(t *testing.T) {
	d := newInProc(genuineDaemon(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("saved plan")) }))
	defer d.Close()
	t.Setenv("FLOW_RECORDS_ADDR", deadPortAddr(t))
	root := t.TempDir()
	newFakeRepo(t, filepath.Join(root, "here"), "main")
	other := newFakeRepo(t, filepath.Join(root, "other"), "main")
	wt := other.addWorktree(t, filepath.Join(root, "other-worktrees", "demo"), "flow/demo")
	plan := filepath.Join(root, "here", ".flow", "changes", "demo", "tasks.md")
	if err := os.MkdirAll(filepath.Dir(plan), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(plan, []byte("- [ ] 1. a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	vars := newTestEnv(t)
	vars["FLOW_RECORDS_ADDR"] = d.URL
	env := routedDeps().guardEnv(vars.get, filepath.Join(root, "here"))

	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"-C reads that worktree's project", []string{"state", "dir", "-C", wt}, "/" + config.CheckoutKey(other.root)},
		{"a relative -C resolves against Dir", []string{"state", "dir", "-C", "../other"}, "/" + config.CheckoutKey(other.root)},
		{"no -C is Dir", []string{"tasks", "tick", "demo", "1"}, "ticked task 1"},
		{"the guard's address", []string{"change", "file", "demo", "plan.md"}, "saved plan"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			if code := env.Flow(env, tc.args, nil, &stdout, &stderr); code != 0 || !strings.Contains(stdout.String(), tc.want) {
				t.Errorf("flow %q = %d %q, want 0 carrying %q\nstderr: %s", tc.args, code, stdout.String(), tc.want, stderr.String())
			}
		})
	}
}
