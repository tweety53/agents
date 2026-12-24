package storetest

import (
	"slices"
	"testing"
)

// TestLeftoverDatabasesAreOwnAndDeadOwnersOnly holds the drop to databases
// this process made and, where PIDs can be judged, those of dead owners.
func TestLeftoverDatabasesAreOwnAndDeadOwnersOnly(t *testing.T) {
	const self, dead = 10, 30
	names := []string{
		"flow_test_30_1", "flow_template_30_2", // dead owner
		"flow_test_20_1", "flow_template_20_2", // live owner
		"flow_test_10_1", "flow_template_10_2", // own
		"flow", "postgres", "flow_kan_30_1", "flow_apitest_30_1", "flow_test_30", "flow_test_30_1_x",
		"xflow_test_30_1", "flow_wstest_force_30_uitest",
		"flow_test_99999999999999999999_1", // no PID
	}
	own := []string{"flow_test_10_1", "flow_template_10_2"}
	cases := []struct {
		name  string
		sweep bool
		want  []string
	}{
		{"own host", true, append(slices.Clone(own), "flow_test_30_1", "flow_template_30_2")},
		{"server other hosts may share", false, own},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := leftoverDatabases(names, self, c.sweep, func(pid int) bool { return pid != dead })
			if !slices.Equal(got, c.want) {
				t.Errorf("leftoverDatabases = %q, want %q", got, c.want)
			}
		})
	}
}
