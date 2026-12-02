package repotest

// TestFlowGuardRebuildCoversEveryDependency pins scripts/flow-guard's rebuild
// check to the packages the cmd/flow-guard binary is actually built from. The
// bootstrap rebuilds when a source under the directories its find names is
// newer than the binary; a package of this module that the binary imports
// outside them is an edit that never triggers a rebuild, so every later call
// execs a stale binary. The test parses the find's directories out of the
// script and fails naming each dependency of `go list -deps ./cmd/flow-guard`
// under this module that none of them holds, or that a `-path … -prune` skips.

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

const statsModule = "github.com/tweety53/agents/stats"

func TestFlowGuardRebuildCoversEveryDependency(t *testing.T) {
	b, err := os.ReadFile(filepath.Join(repoRoot(t), "scripts", "flow-guard"))
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`find go\.mod go\.sum ((?:[\w/-]+ )+)`).FindSubmatch(b)
	if m == nil {
		t.Fatal("scripts/flow-guard: no `find go.mod go.sum <dirs>` rebuild check")
	}
	dirs := strings.Fields(string(m[1]))
	var pruned []string
	for _, p := range regexp.MustCompile(`-path ([\w/-]+)`).FindAllSubmatch(b, -1) {
		pruned = append(pruned, string(p[1]))
	}
	cmd := exec.Command(goBinary(t), "list", "-deps", "-f", "{{.ImportPath}}", "./cmd/flow-guard")
	cmd.Dir = filepath.Join(repoRoot(t), "stats")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list: %v", err)
	}
	for _, pkg := range strings.Fields(string(out)) {
		rel, ok := strings.CutPrefix(pkg, statsModule+"/")
		if !ok {
			continue
		}
		covered := false
		for _, d := range dirs {
			if rel == d || strings.HasPrefix(rel, d+"/") {
				covered = true
				break
			}
		}
		for _, p := range pruned {
			if rel == p || strings.HasPrefix(rel, p+"/") {
				covered = false
			}
		}
		if !covered {
			t.Errorf("scripts/flow-guard's rebuild check does not look under %s, which cmd/flow-guard imports (dirs %v, pruned %v)", rel, dirs, pruned)
		}
	}
}
