package gitops

import (
	"fmt"
	"io"

	"github.com/tweety53/agents/stats/internal/guard/core"
	"github.com/tweety53/agents/stats/internal/guard/guardtest"
)

// runGuard runs the guard named name in process: check-finish-preflight (a
// FinishPreflight wrapper) and refresh-main-checkout, which no Registry key
// names, or a Registry one.
func runGuard(name string, args []string, env core.Env) guardtest.GuardResult {
	fn := core.Registry[name]
	switch name {
	case "check-finish-preflight":
		fn = func(args []string, env core.Env, stdout, stderr io.Writer) int {
			if len(args) != 3 {
				return 2
			}
			p, rc := FinishPreflight(env, args[0], args[1], args[2], stderr)
			if rc == 0 {
				fmt.Fprintln(stdout, p.Line)
			}
			return rc
		}
	case "refresh-main-checkout":
		fn = RefreshMainCheckout
	}
	return guardtest.RunFunc(name, fn, args, env)
}
