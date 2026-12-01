package visual

import (
	"github.com/tweety53/agents/stats/internal/guard/core"
	_ "github.com/tweety53/agents/stats/internal/guard/gitops"
	"github.com/tweety53/agents/stats/internal/guard/guardtest"
	_ "github.com/tweety53/agents/stats/internal/guard/hook"
	_ "github.com/tweety53/agents/stats/internal/guard/plans"
)

// runGuard runs the guard named name in process through core.Registry; the
// blank imports register the other families' guards these tests call.
func runGuard(name string, args []string, env core.Env) guardtest.GuardResult {
	return guardtest.RunFunc(name, core.Registry[name], args, env)
}
