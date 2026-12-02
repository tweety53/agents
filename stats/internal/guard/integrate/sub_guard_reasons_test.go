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
			env.Nest = func(name string, args []string, env core.Env, stdout, stderr io.Writer) int {
				nested = append(nested, name)
				return core.Registry[name](args, core.QuietReasons(env), stdout, stderr)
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
