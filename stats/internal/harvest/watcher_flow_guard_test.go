package harvest_test

import (
	"testing"
)

// TestWatcherParsesFlowGuardRunVerifyList: a verify row begun by
// `flow-guard run-verify-list …` — bare or as `…/scripts/flow-guard` — is
// measured exactly as the older `run-verify-list.sh` spelling, which
// transcripts written before the port still carry.
func TestWatcherParsesFlowGuardRunVerifyList(t *testing.T) {
	t.Parallel()
	for _, call := range []string{
		"flow-guard run-verify-list /wt test c verify mf-s opus medium",
		"/a/scripts/flow-guard run-verify-list /wt test c verify mf-s opus medium > /tmp/x 2>&1",
		"scripts/run-verify-list.sh /wt test c verify mf-s opus medium",
	} {
		deps := runVerifyListSettleFixture(t, call, mainThreadLine("00:02:00", 3), mainThreadLine("00:03:00", 4))
		if p, ok := deps.restamps[7]; !ok || mainOutput(t, p) != 7 {
			t.Errorf("%s: verify restamp = %s (%v), want output 7", call, p, ok)
		}
	}
}
