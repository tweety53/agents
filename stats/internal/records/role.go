package records

import (
	"regexp"
	"sort"
	"strings"
)

// A dispatch row's stored role is a role of flowd's roles table (the allowed
// pairs, skills/flow-contracts/model-policy.md); the write side refuses any
// other. Class folds a role to the coarse class the consumers that only need
// "a reviewer" or "an implementer" test.

// roleClass maps a roles-table role to its coarse class; a role absent from
// it is its own class. The store's SQL tests a class through ClassRoles.
var roleClass = map[string]string{
	"panel-reviewer": "reviewer", "panel-rerun": "reviewer", "self-review-pass": "reviewer",
	"fixer":          "panel-fix",
	"operator-asked": "implementer",
	"designer":       "planner",
}

// Class is role's coarse class: reviewer, implementer, panel-fix,
// planner, or the role itself where it has none.
func Class(role string) string {
	if c, ok := roleClass[role]; ok {
		return c
	}
	return role
}

// ClassRoles returns, sorted, every role whose Class is class: the roles
// roleClass folds to it, plus class itself when roleClass does not fold it
// elsewhere.
func ClassRoles(class string) []string {
	var out []string
	if _, folded := roleClass[class]; !folded {
		out = append(out, class)
	}
	for role, c := range roleClass {
		if c == class {
			out = append(out, role)
		}
	}
	sort.Strings(out)
	return out
}

var (
	slotPrefix    = regexp.MustCompile(`^(agents|gymie)-`)
	slotAgentID   = regexp.MustCompile(` [0-9a-f]{17}$`)
	slotSeparator = regexp.MustCompile(`[^a-z0-9+]+`)
)

// slotAliases folds the spellings a slot takes in agent descriptions to the
// canonical slot.
var slotAliases = map[string]string{
	"codereviewlow": "code-review-low", "codereview": "code-review-low",
	"primary-primary":     "primary",
	"visual-verification": "visual-verify", "visualverify": "visual-verify",
	"panelfix": "panel-fix",
}

// CanonicalSlot normalises a raw dispatch or finding slot: it strips a repo
// prefix and a trailing agent id, lowercases, collapses every run of other
// characters to one hyphen, trims hyphens, and folds known aliases.
func CanonicalSlot(raw string) string {
	s := slotAgentID.ReplaceAllString(slotPrefix.ReplaceAllString(raw, ""), "")
	s = strings.Trim(slotSeparator.ReplaceAllString(strings.ToLower(s), "-"), "-")
	if c, ok := slotAliases[s]; ok {
		return c
	}
	return s
}
