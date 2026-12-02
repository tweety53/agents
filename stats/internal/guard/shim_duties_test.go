package guard

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/tweety53/agents/stats/internal/guard/core"
)

func TestCannotAnswerCodes(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]int{
		"plan-check":    2,
		"no-such-guard": 2,
		"":              2,
	} {
		if got := core.CannotAnswer(name); got != want {
			t.Errorf("CannotAnswer(%q) = %d, want %d", name, got, want)
		}
	}
}

// TestRunSiblingSelfExec is not parallel: it clears SiblingExe, which the
// package's TestMain points at the built flow-guard, while no other test runs.
func TestRunSiblingSelfExec(t *testing.T) {
	saved := core.SiblingExe
	core.SiblingExe = ""
	t.Cleanup(func() { core.SiblingExe = saved })
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	cmd := core.RunSibling(core.Env{Dir: dir}, "plan-check", "a", "b")
	if cmd.Path != self || !slices.Equal(cmd.Args, []string{self, "plan-check", "a", "b"}) || cmd.Dir != dir {
		t.Fatalf("path %q args %q dir %q; want %q running plan-check a b in %q", cmd.Path, cmd.Args, cmd.Dir, self, dir)
	}
	// The real exec: this test binary dispatches a guard name as flow-guard
	// does, so the sibling answers with its own usage refusal.
	cmd = core.RunSibling(core.Env{Dir: dir}, "plan-check")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	err = cmd.Run()
	var ee *exec.ExitError
	if !errors.As(err, &ee) || ee.ExitCode() != 2 || !strings.Contains(stderr.String(), "usage: flow-guard plan-check") {
		t.Fatalf("the self-exec'd sibling: %v, stderr %q; want exit 2 and its usage", err, stderr.String())
	}
}
