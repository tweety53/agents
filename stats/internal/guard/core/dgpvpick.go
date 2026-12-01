package core

import "encoding/json"

// BundleRole is a pass-1 slot reviewer's role, whose base pairs review-decide picks from.
const BundleRole = "panel-reviewer"

type PlanDecision struct {
	Groups []DecisionEntry `json:"groups"`
	Panel  []DecisionEntry `json:"panel"`
	Visual struct {
		Verify string `json:"verify"`
		Reason string `json:"reason"`
	} `json:"visual"`
	Overrides []json.RawMessage `json:"overrides"`
}

type DecisionEntry struct {
	Tasks  []string `json:"tasks,omitempty"`
	Slots  []string `json:"slots,omitempty"`
	Pair   string   `json:"pair,omitempty"`
	Reason string   `json:"reason"`
}
