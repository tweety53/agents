package modelpolicy

import "testing"

func TestDoes(t *testing.T) {
	if Does("fixer") == "" {
		t.Error("fixer has no Does line")
	}
	if got := Does("no-such-role"); got != "" {
		t.Errorf("Does(no-such-role) = %q, want empty", got)
	}
}

func TestRolesAreUniqueAndComplete(t *testing.T) {
	seen := map[string]bool{}
	for _, e := range Roles {
		if e.Group == "" || e.Does == "" || seen[e.Role] {
			t.Errorf("bad or duplicate row %+v", e)
		}
		seen[e.Role] = true
	}
}
