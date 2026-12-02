package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestBuiltRepoRootIsExported: a flow-guard built with -X main.builtRepoRoot
// (the ldflags setup's goBuild passes) carries that value, and main exports it
// as FLOW_GUARD_REPO_ROOT over an inherited one -- so pair-judge, plan-check and
// review-decide read the baked checkout's skills, not a stale caller's.
func TestBuiltRepoRootIsExported(t *testing.T) {
	if os.Getenv("FG_ROOT_CHILD") == "1" {
		exportBuiltRoot()
		os.Stdout.WriteString(os.Getenv("FLOW_GUARD_REPO_ROOT") + "\n")
		return
	}
	root := t.TempDir()
	bin := filepath.Join(t.TempDir(), "flow-guard.test")
	build := exec.Command("go", "test", "-c", "-ldflags", "-X 'github.com/tweety53/agents/stats/cmd/flow-guard.builtRepoRoot="+root+"'", "-o", bin, ".")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go test -c: %v\n%s", err, out)
	}
	cmd := exec.Command(bin, "-test.run=^TestBuiltRepoRootIsExported$")
	cmd.Env = append(os.Environ(), "FG_ROOT_CHILD=1", "FLOW_GUARD_REPO_ROOT=/inherited/elsewhere")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("child: %v\n%s", err, out)
	}
	if got := strings.SplitN(string(out), "\n", 2)[0]; got != root {
		t.Fatalf("FLOW_GUARD_REPO_ROOT = %q, want the baked %q over the inherited value", got, root)
	}
}
