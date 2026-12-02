package integrate

import "testing"

// An empty --pr-url value never reaches landPR: parse refuses `<worktree>=`,
// so `none` is the only way to answer "no PR".
func TestPRURLArgRefusesAnEmptyValue(t *testing.T) {
	for _, s := range []string{"/w=", "=", "/w"} {
		if icPairArg(s) {
			t.Errorf("icPairArg(%q) = true, want false", s)
		}
	}
	for _, s := range []string{"/w=none", "/w==", "/w=https://forge.invalid/1"} {
		if !icPairArg(s) {
			t.Errorf("icPairArg(%q) = false, want true", s)
		}
		c := &ic{wt: []string{"/w"}, repo: []string{"/r"}, prArgs: []string{s}}
		if v, ok := c.prArg(0); !ok || v == "" {
			t.Errorf("prArg for %q = %q, %v; want a non-empty value", s, v, ok)
		}
	}
}
