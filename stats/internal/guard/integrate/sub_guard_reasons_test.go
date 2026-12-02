package integrate

import (
	"io"
	"slices"
	"testing"

	"github.com/tweety53/agents/stats/internal/guard/core"
)

// TestSubGuardReasonsStayOffTheDriversRun: a guard integrate-change,
// implement-change or verify-change calls in process answers the driver; its
// non-zero exit's reason id is never recorded on the driver's run, and the
// driver hands it to env.Nest, which records it as its own run.
func TestSubGuardReasonsStayOffTheDriversRun(t *testing.T) {
	const probe = "test-sub-guard-reason-probe"
	core.Registry[probe] = func(_ []string, env core.Env, _, _ io.Writer) int {
		core.Reason(env, "probe-refused")
		return 1
	}
	t.Cleanup(func() { delete(core.Registry, probe) })

	for _, nest := range []bool{false, true} {
		driver := &core.Reasons{}
		var nested []string
		env := core.Env{Reasons: driver}
		if nest {
			env.Nest = func(name string, fn core.Func, args []string, env core.Env, stdout, stderr io.Writer) int {
				nested = append(nested, name)
				return fn(args, core.QuietReasons(env), stdout, stderr)
			}
		}
		c := &ic{env: env, stdout: io.Discard, stderr: io.Discard}
		c.run(probe)
		c.call(probe)
		c.runIn(core.Registry[probe])
		if ids := driver.IDs(); len(ids) != 0 {
			t.Errorf("nest=%v: the driver's run recorded the sub-guard's reasons %v", nest, ids)
		}
		if nest && !slices.Equal(nested, []string{probe, probe}) {
			t.Errorf("nest=%v: run and call nested %v, want each recorded as its own run", nest, nested)
		}
	}
}

// TestSyncOntoBaseRecordsItsOwnRun: the value call prepare and land make to
// sync-onto-base is still recorded through env.Nest as sync-onto-base's own
// run, carrying its reason id, and never on the driver's run.
func TestSyncOntoBaseRecordsItsOwnRun(t *testing.T) {
	driver := &core.Reasons{}
	var nested []string
	var ids []string
	env := core.Env{Reasons: driver}
	env.Nest = func(name string, fn core.Func, args []string, env core.Env, stdout, stderr io.Writer) int {
		r := &core.Reasons{}
		env.Reasons = r
		rc := fn(args, env, stdout, stderr)
		nested, ids = append(nested, name), r.IDs()
		return rc
	}
	c := &ic{env: env, stdout: io.Discard, stderr: io.Discard}
	if _, rc := c.syncOntoBase(t.TempDir()+"/missing", "main", "-"); rc != 2 {
		t.Fatalf("syncOntoBase on a missing worktree = %d, want 2", rc)
	}
	if !slices.Equal(nested, []string{"sync-onto-base"}) || !slices.Contains(ids, "base-check-failed") {
		t.Errorf("nested %v with reasons %v, want one sync-onto-base run carrying base-check-failed", nested, ids)
	}
	if got := driver.IDs(); len(got) != 0 {
		t.Errorf("the driver's run recorded %v", got)
	}
}
