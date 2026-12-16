package main

import (
	"os"
	"testing"
)

// TestBuiltRepoRootIsExported: a flow-guard carrying a baked builtRepoRoot
// (the -ldflags -X setup's goBuild passes) exports it as FLOW_GUARD_REPO_ROOT
// over an inherited one -- so pair-judge, plan-check and review-decide read the
// baked checkout's skills, not a stale caller's. An unbaked binary leaves the
// inherited value alone. Not parallel: it sets a package var and the env.
func TestBuiltRepoRootIsExported(t *testing.T) {
	orig := builtRepoRoot
	defer func() { builtRepoRoot = orig }()

	t.Setenv("FLOW_GUARD_REPO_ROOT", "/inherited/elsewhere")
	builtRepoRoot = ""
	exportBuiltRoot()
	if got := os.Getenv("FLOW_GUARD_REPO_ROOT"); got != "/inherited/elsewhere" {
		t.Fatalf("unbaked: FLOW_GUARD_REPO_ROOT = %q, want the inherited value", got)
	}

	root := t.TempDir()
	builtRepoRoot = root
	exportBuiltRoot()
	if got := os.Getenv("FLOW_GUARD_REPO_ROOT"); got != root {
		t.Fatalf("FLOW_GUARD_REPO_ROOT = %q, want the baked %q over the inherited value", got, root)
	}
}
