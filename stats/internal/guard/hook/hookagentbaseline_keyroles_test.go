package hook

import "testing"

// A prompt with no `Role:` line is checked as the role of the one dispatch site its `Key:` line's
// shape names.
func TestEabPromptRoleReadsASingleRoleKeyShape(t *testing.T) {
	t.Parallel()
	for key, want := range map[string]string{
		"designer-2": "designer", "plan-3": "planner", "base-conflict-1": "minor-fix",
	} {
		if got := eabPromptRole("Key: " + key + "\n"); got != want {
			t.Errorf("Key: %s: role %q, want %q", key, got, want)
		}
	}
}
