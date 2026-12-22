package records

import "slices"

// CurrentPanelSlots is the reviewers a panel decision may name, in the order
// of the table skills/flow/fragments/review-catalog.md shows the plan-check decider.
var CurrentPanelSlots = []string{"primary", "test-proof"}

// RetiredPanelSlots is the reviewers no decision may name any more. Their
// recorded dispatches and findings stay readable, so earlier runs still show
// on the dashboards.
var RetiredPanelSlots = []string{"principles", "test-sanity", "performance", "failure-modes", "security", "mutation"}

// PanelSlots is every review-panel slot a record may name, current then retired.
func PanelSlots() []string { return slices.Concat(CurrentPanelSlots, RetiredPanelSlots) }
