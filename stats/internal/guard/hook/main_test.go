package hook

import (
	"testing"

	"github.com/tweety53/agents/stats/internal/guard/guardtest"
)

// Every test here runs with hookBound lifted: a stub starved past a bound under parallel load
// would fail a hook open and the test with it. A test of a bound passes its own duration to
// hookRun or hookInProcess, never through hookBound.
func TestMain(m *testing.M) {
	hookTestsUnbounded = true
	guardtest.Main(m)
}
