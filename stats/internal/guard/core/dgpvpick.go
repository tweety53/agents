package core

import "encoding/json"

// BundleRole is a pass-1 slot reviewer's role, whose base pairs review-decide picks from.
const BundleRole = "panel-reviewer"

type PlanDecision struct {
	Tasks  []DecisionTask  `json:"tasks"`
	Panel  []DecisionEntry `json:"panel"`
	Visual struct {
		Verify string `json:"verify"`
		Reason string `json:"reason"`
	} `json:"visual"`
	Overrides []json.RawMessage `json:"overrides"`
}

type DecisionEntry struct {
	Slots  []string `json:"slots,omitempty"`
	Pair   string   `json:"pair,omitempty"`
	Reason string   `json:"reason"`
}

// DecisionTask is one plan task: the earlier tasks it depends on and the paths it edits.
type DecisionTask struct {
	Id      string   `json:"id"`
	Depends []string `json:"depends"`
	Paths   []string `json:"paths"`
}
