package gitops

import (
	"github.com/tweety53/agents/stats/internal/guard/core"
	"github.com/tweety53/agents/stats/internal/guard/guardtest"
)

// runGuard runs the guard named name in process: check-base-moved and
// check-finish-preflight, which no Registry key names, or a Registry one.
func runGuard(name string, args []string, env core.Env) guardtest.GuardResult {
	fn := core.Registry[name]
	switch name {
	case "check-base-moved":
		fn = CheckBaseMoved
	case "check-finish-preflight":
		fn = CheckFinishPreflight
	}
	return guardtest.RunFunc(name, fn, args, env)
}
