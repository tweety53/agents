package guard

import "testing"

func TestGuardInfoNamesAreRegistered(t *testing.T) {
	for name := range Info {
		if _, ok := Registry[name]; !ok {
			t.Errorf("Info names %q, not in Registry", name)
		}
	}
}

func TestEveryGroupedGuardHasInfo(t *testing.T) {
	if len(Groups) != 5 {
		t.Fatalf("groups = %d, want 5", len(Groups))
	}
	for _, g := range Groups {
		if g.Title == "" || g.Note == "" {
			t.Errorf("group %q has note %q", g.Title, g.Note)
		}
		for _, name := range g.Guards {
			if _, ok := Info[name]; !ok {
				t.Errorf("group %q guard %q has no Info", g.Title, name)
			}
		}
	}
}
