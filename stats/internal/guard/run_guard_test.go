package guard

import (
	"github.com/tweety53/agents/stats/internal/guard/core"
	"github.com/tweety53/agents/stats/internal/guard/guardtest"
)

// runGuard runs the Registry guard named name in process through runFunc.
func runGuard(name string, args []string, env core.Env) guardtest.GuardResult {
	return guardtest.RunFunc(name, Registry[name], args, env)
}
