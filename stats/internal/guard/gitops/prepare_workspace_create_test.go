package gitops

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tweety53/agents/stats/internal/guard/guardtest"
)

// TestPrepareWorkspaceCreateRunsTheDeclaredRow: --create runs the project's
// own `create` command, <id> substituted, and a plain call runs nothing.
func TestPrepareWorkspaceCreateRunsTheDeclaredRow(t *testing.T) {
	t.Parallel()
	cfg := "## workspace isolation\n\n| Command | Runs |\n|---------|------|\n" +
		"| `create` | `touch created-<id>` |\n| `remove` | `true` |\n"
	repo := guardtest.ProjectRepo(t, "kan-20-create", cfg)
	created := func(r pwResult) bool {
		id, _, _ := strings.Cut(strings.TrimPrefix(r.out, "WORKSPACE_ID="), "\n")
		_, err := os.Stat(filepath.Join(repo, "created-"+id))
		return err == nil
	}
	if r := pwRun(t, repo); r.rc != 0 || created(r) {
		t.Fatalf("without --create: rc=%d created=%v stderr=%q", r.rc, created(r), r.err)
	}
	if r := pwRun(t, "--create", repo); r.rc != 0 || !created(r) {
		t.Fatalf("--create: rc=%d created=%v stderr=%q", r.rc, created(r), r.err)
	}
}
