package integrate

import (
	"io"
	"slices"
	"testing"

	"github.com/tweety53/agents/stats/internal/guard/core"
	_ "github.com/tweety53/agents/stats/internal/guard/gitops"
	"github.com/tweety53/agents/stats/internal/guard/guardtest"
	_ "github.com/tweety53/agents/stats/internal/guard/plans"
	_ "github.com/tweety53/agents/stats/internal/guard/visual"
)

// runGuard runs the Registry guard named name in process; the blank imports
// register the other families' guards these tests call.
func runGuard(name string, args []string, env core.Env) guardtest.GuardResult {
	return guardtest.RunFunc(name, core.Registry[name], args, env)
}

// TestSubGuardReasonsStayOffTheDriversRun: a guard integrate-change calls in
// process answers the driver; its non-zero exit's reason id is never
// recorded on the driver's run, and the driver hands it to env.Nest, which
// records it as its own run.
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
		c.call(probe)
		c.runIn(core.Registry[probe])
		if ids := driver.IDs(); len(ids) != 0 {
			t.Errorf("nest=%v: the driver's run recorded the sub-guard's reasons %v", nest, ids)
		}
		if nest && !slices.Equal(nested, []string{probe}) {
			t.Errorf("nest=%v: call nested %v, want each recorded as its own run", nest, nested)
		}
	}
}

// TestPRURLArgRefusesAnEmptyValue: parse refuses `<worktree>=`, so `none` is
// the only way to answer "no PR".
func TestPRURLArgRefusesAnEmptyValue(t *testing.T) {
	for _, s := range []string{"/w=", "=", "/w"} {
		if icPairArg(s) {
			t.Errorf("icPairArg(%q) = true, want false", s)
		}
	}
	for _, s := range []string{"/w=none", "/w==", "/w=https://forge.invalid/1"} {
		if !icPairArg(s) {
			t.Errorf("icPairArg(%q) = false, want true", s)
		}
		c := &ic{wt: []string{"/w"}, repo: []string{"/r"}, prArgs: []string{s}}
		if v, ok := c.prArg(0); !ok || v == "" {
			t.Errorf("prArg for %q = %q, %v; want a non-empty value", s, v, ok)
		}
	}
}
