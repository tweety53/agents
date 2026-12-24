package gitops

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tweety53/agents/stats/internal/guard/guardtest"
)

// A process running from the change's design worktree (its `serve` server) is
// stopped; one in another change's is not. A project with no `design_repo`
// looks at nothing; one whose settings cannot be read says so and stops nothing.
func TestStopDesignProcesses(t *testing.T) {
	// A relative `path` is resolved against the project root.
	main, _ := filepath.EvalSymlinks(t.TempDir())
	clone := filepath.Join(main, "design")
	wt := clone + "-worktrees/kan-1"
	guardtest.Mkdir(t, wt)
	guardtest.WriteFile(t, filepath.Join(main, ".flow", "project.yaml"),
		"visual_verification:\n  design_repo: {path: design, remote: origin}\n")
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
		t.Errorf("no design_repo: kills %q, output %q", *kills, out.String())
	}

	for _, tc := range brokenSettings {
		root := t.TempDir()
		guardtest.WriteFile(t, filepath.Join(root, ".flow", tc.file), tc.body)
		out.Reset()
		StopDesignProcesses(f.env, root, "kan-1", &out)
		if len(*kills) != 1 || !strings.Contains(out.String(), tc.want) {
			t.Errorf("%s: kills %q, output %q; want no kill and %q", tc.name, *kills, out.String(), tc.want)
		}
	}
}
