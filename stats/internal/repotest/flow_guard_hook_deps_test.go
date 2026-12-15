package repotest

// TestFlowGuardHookLinksOnlyTheHookFamily pins cmd/flow-guard-hook, the binary
// every Claude Code hook registration execs on each tool call, to the hook
// family and the core it stands on: a guard family it links is start-up cost
// paid per tool call for code no hook runs. The test fails naming each guard
// package of `go list -deps ./cmd/flow-guard-hook` outside guard/core and
// guard/hook.

import (
	"go/build"
	"path/filepath"
	"strings"
	"testing"
)

const statsModule = "github.com/tweety53/agents/stats"

// linked is the set of statsModule-relative packages the package at rel
// imports, directly or not, found by reading each package's non-test imports
// from its directory.
func linked(t *testing.T, stats, rel string, seen map[string]bool) {
	t.Helper()
	if seen[rel] {
		return
	}
	seen[rel] = true
	pkg, err := build.ImportDir(filepath.Join(stats, filepath.FromSlash(rel)), 0)
	if err != nil {
		t.Fatalf("reading %s: %v", rel, err)
	}
	for _, imp := range pkg.Imports {
		if next, ok := strings.CutPrefix(imp, statsModule+"/"); ok {
			linked(t, stats, next, seen)
		}
	}
}

func TestFlowGuardHookLinksOnlyTheHookFamily(t *testing.T) {
	seen := map[string]bool{}
	linked(t, filepath.Join(repoRoot(t), "stats"), "cmd/flow-guard-hook", seen)
	allowed := map[string]bool{"internal/guard/core": true, "internal/guard/hook": true}
	for rel := range seen {
		if !strings.HasPrefix(rel, "internal/guard") || allowed[rel] {
			continue
		}
		t.Errorf("cmd/flow-guard-hook links %s; a hook binary links only guard/core and guard/hook", rel)
	}
}
