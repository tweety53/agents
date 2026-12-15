package records

import (
	"encoding/json"
	"github.com/tweety53/agents/stats/internal/harvest"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
)

type keyFixture struct {
	Key      string `json:"key"`
	Role     string `json:"role"`
	Opener   string `json:"opener"`
	Category string `json:"category"`
}

func TestCategoryTableClassesEveryFixtureKey(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("testdata/dispatch-keys.json")
	if err != nil {
		t.Fatal(err)
	}
	var rows []keyFixture
	if err := json.Unmarshal(raw, &rows); err != nil {
		t.Fatal(err)
	}
	if len(rows) == 0 {
		t.Fatal("empty fixture")
	}
	for _, r := range rows {
		id, label := Category(r.Key, r.Role, r.Opener)
		if id != r.Category {
			t.Errorf("Category(%q, %q, %q) = %q, want %q", r.Key, r.Role, r.Opener, id, r.Category)
		}
		if label == "" {
			t.Errorf("Category(%q): empty label", r.Key)
		}
	}
}

func TestCategoryReadsTheFirstTaskOpener(t *testing.T) {
	t.Parallel()
	openers := map[string]string{"13": "verify-gymie", "14": "visual-verify-fix-1-rest-gymie"}
	key := "task-13+14-implementer"
	if got := TaskIDs(key); !slices.Equal(got, []string{"13", "14"}) {
		t.Fatalf("TaskIDs(%q) = %q, want [13 14]", key, got)
	}
	if got := FirstTaskID(key); got != "13" {
		t.Fatalf("FirstTaskID(%q) = %q, want 13", key, got)
	}
	if id, _ := Category(key, "implementer", openers[FirstTaskID(key)]); id != "in-run-fix-verify" {
		t.Fatalf("Category = %q, want in-run-fix-verify (task 13's opener)", id)
	}
	if got := TaskIDs("task-6"); !slices.Equal(got, []string{"6"}) {
		t.Fatalf("TaskIDs(task-6) = %q, want [6]", got)
	}
	if got := FirstTaskID("panel-1-merger"); got != "" {
		t.Fatalf("FirstTaskID(panel-1-merger) = %q, want empty", got)
	}
}

func TestTaskOpenersReadsEachTasksOpener(t *testing.T) {
	t.Parallel()
	const plan = "# p\n\n" +
		"- [ ] 1. One\n\n**Files:** `a.go`\n**Commit:** one\n**Opener:** verify-gymie\n\n" +
		"- [ ] 2. Two\n  - [ ] **Step 1: x**\n\n```markdown\n**Opener:** fenced-not-read\n```\n\n**Files:** `b.go`\n\n" +
		"- [x] 3. Three\n  - [x] **Step 1: y**\n\n**Opener:** `visual-verify-fix-1-rest-gymie`\n**Files:** `c.go`\n"
	got := TaskOpeners([]byte(plan))
	want := map[string]string{"1": "verify-gymie", "3": "visual-verify-fix-1-rest-gymie"}
	if !maps.Equal(got, want) {
		t.Fatalf("TaskOpeners = %v, want %v", got, want)
	}
}

// TestApportionedWireKeySurvivesTheWriteReadRoundTrip guards the "apportioned" json key shared by harvest.MetricsPatch (writer) and dispatchMetrics (reader): a tag renamed on either side would otherwise silently stop the figure qualifying.
func TestApportionedWireKeySurvivesTheWriteReadRoundTrip(t *testing.T) {
	patch, err := json.Marshal(harvest.MetricsPatch{
		Tokens: harvest.TokenDelta{
			Sidechain: harvest.Bucket{Input: 3},
		},
		Apportioned: &harvest.ApportionedDelta{Records: 3},
	})
	if err != nil {
		t.Fatalf("marshal MetricsPatch: %v", err)
	}
	if want := `"apportioned":{"records":3}`; !strings.Contains(string(patch), want) {
		t.Fatalf("writer's patch = %s, want it to carry %s verbatim -- the write-side key moved", patch, want)
	}

	var bag dispatchMetrics
	if err := json.Unmarshal(patch, &bag); err != nil {
		t.Fatalf("unmarshal into dispatchMetrics: %v", err)
	}
	if bag.Tokens == nil || bag.Tokens.Sidechain.Input != 3 {
		t.Fatalf("tokens sidechain input = %v, want 3 -- the read side lost the figures", bag.Tokens)
	}
	if bag.Apportioned == nil || bag.Apportioned.Records != 3 {
		t.Fatalf("apportioned = %+v, want records 3 -- the read side lost the concurrency-attribution key", bag.Apportioned)
	}
}
