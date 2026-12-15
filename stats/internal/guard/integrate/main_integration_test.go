//go:build integration

package integrate

import (
	"fmt"
	"os"
	"testing"

	"github.com/tweety53/agents/stats/internal/guard/core"
	"github.com/tweety53/agents/stats/internal/guard/guardtest"
)

// TestMain builds the flow-guard the land integration test's child processes
// (project-get, run-verify-list) run as.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "flow-guard-build")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	bin, err := guardtest.BuildGuard(dir)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	core.SiblingExe = bin
	os.Setenv("FLOW_GUARD_TELEMETRY", "off")
	os.Setenv("FLOW_RECORDS_ADDR", "http://127.0.0.1:1")
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}
