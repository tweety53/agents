package records

import "slices"

// PanelSlot is one reviewer a panel decision may name.
type PanelSlot struct {
	ID    string
	Label string
	// Reviews is what the slot looks at.
	Reviews string
	// ReadWhen completes "has something to read when the change …".
	ReadWhen string
}

// CurrentSlots is the reviewers a panel decision may name, in the order the
// plan-check decider sees them.
var CurrentSlots = []PanelSlot{
	{
		ID:       "primary",
		Label:    "Primary",
		Reviews:  "plan alignment, correctness, failure handling, cost, security and engineering principles",
		ReadWhen: "always",
	},
	{
		ID:       "test-proof",
		Label:    "Test-proof",
		Reviews:  "would the tests notice if the change broke: mutates the changed code, checks each added or changed test",
		ReadWhen: "adds logic a test should catch breaking, or adds or changes a test",
	},
}

// CurrentPanelSlots is the ids of CurrentSlots.
var CurrentPanelSlots = currentSlotIDs()

func currentSlotIDs() []string {
	ids := make([]string, len(CurrentSlots))
	for i, s := range CurrentSlots {
		ids[i] = s.ID
	}
	return ids
}

// RetiredPanelSlots is the reviewers no decision may name any more. Their
// recorded dispatches and findings stay readable, so earlier runs still show
// on the dashboards.
var RetiredPanelSlots = []string{"principles", "test-sanity", "performance", "failure-modes", "security", "mutation"}

// PanelSlots is every review-panel slot a record may name, current then retired.
func PanelSlots() []string { return slices.Concat(CurrentPanelSlots, RetiredPanelSlots) }
