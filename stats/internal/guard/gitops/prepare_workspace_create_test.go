package gitops

import (
	"slices"
	"testing"

	"github.com/tweety53/agents/stats/internal/guard/core"
)

// TestPrepareWorkspaceCreateRunsTheDeclaredRow: --create runs the project's
// own `create` command, <id> substituted, from the worktree with the
// exported variables in its environment; a plain call runs nothing, and a
// failing command is exit 1.
func TestPrepareWorkspaceCreateRunsTheDeclaredRow(t *testing.T) {
	t.Parallel()
	cfg := "## workspace isolation\n\n| Command | Runs |\n|---------|------|\n" +
		"| `create` | `touch created-<id>` |\n| `remove` | `true` |\n"
	repo := pwProject(t, cfg)
	id := WorkspaceID("kan-20-create")
	create := "bash -c touch created-" + id
	build := func(r core.Result) *fx {
		return newFx(t.TempDir(), map[string]core.Result{
			"git -C " + repo + " symbolic-ref --quiet --short HEAD": ok("flow/kan-20-create\n"),
			create: r,
		}, nil)
	}

	f := build(ok(""))
	if rc, _, errb := f.run(prepareWorkspace, repo); rc != 0 || f.called(create) {
		t.Fatalf("without --create: rc=%d ran=%v stderr=%q", rc, f.called(create), errb)
	}

	f = build(ok("made it\n"))
	rc, _, errb := f.run(prepareWorkspace, "--create", repo)
	if rc != 0 || !f.called(create) || errb != "made it\n" {
		t.Fatalf("--create: rc=%d ran=%v stderr=%q", rc, f.called(create), errb)
	}
	c := f.fe.Calls[len(f.fe.Calls)-1]
	if c.Dir != repo || !slices.Contains(c.Env, "WORKSPACE_ID="+id) {
		t.Errorf("create ran in %q with WORKSPACE_ID missing from its env", c.Dir)
	}

	f = build(code(3))
	if rc, _, errb := f.run(prepareWorkspace, "--create", repo); rc != 1 ||
		errb != "prepare-workspace: create command failed (touch created-"+id+"): exit status 3\n" {
		t.Fatalf("a failing create: rc=%d stderr=%q", rc, errb)
	}
	f.wantReason(t, "create-failed")
}
