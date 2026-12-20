package gitops

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tweety53/agents/stats/internal/guard/guardtest"
)

// A process running from the change's design worktree (its `serve` server) is
// stopped; one in another change's is not. A project with no `design repo` row
// looks at nothing.
func TestStopDesignProcesses(t *testing.T) {
	main, clone := t.TempDir(), t.TempDir()
	clone, _ = filepath.EvalSymlinks(clone)
	wt := clone + "-worktrees/kan-1"
	guardtest.Mkdir(t, wt)
	guardtest.WriteFile(t, filepath.Join(main, ".flow", "project.md"),
		"## visual verification\n\n| Setting | Value |\n|---------|-------|\n| `design repo` | `"+clone+" origin` |\n")
	kills := swpFake(t, map[int]int{7: 7, 8: 8})
	f := swpEnv(t, "p7\nn"+wt+"\np8\nn"+clone+"-worktrees/kan-10\n")

	var out bytes.Buffer
	StopDesignProcesses(f.env, main, "kan-1", &out)
	if strings.Join(*kills, ",") != "terminated 7" {
		t.Errorf("kills %q, want only pid 7 terminated", *kills)
	}
	if out.String() != "STOPPED: 7 "+wt+" — sleep 300\n" {
		t.Errorf("output %q", out.String())
	}

	out.Reset()
	StopDesignProcesses(f.env, t.TempDir(), "kan-1", &out)
	if len(*kills) != 1 || out.Len() != 0 {
		t.Errorf("no design repo row: kills %q, output %q", *kills, out.String())
	}
}
