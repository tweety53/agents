//go:build integration

package gitops

import (
	"testing"

	"github.com/tweety53/agents/stats/internal/guard/guardtest"
)

// TestMain sets up the fixture git the integration test runs; the unit
// tests run every command through FakeExec and need none of it.
func TestMain(m *testing.M) { guardtest.Main(m) }
