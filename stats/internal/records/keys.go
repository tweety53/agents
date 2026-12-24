package records

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// KeyShape is one form a role's dispatch key may take.
type KeyShape struct {
	Kind string
	// Form is the key as refusal texts show it.
	Form string
	// Stage is the stage such a dispatch usually runs in, for refusal texts only.
	Stage string
	re    *regexp.Regexp
}

// num is a positive integer the store's int columns can hold.
const num = `[1-9][0-9]{0,8}`

// roundNum is a review round: 0 is a change's first panel.
const roundNum = `(?:0|` + num + `)`

// keyShape compiles pattern, whose named groups are fields of ParsedKey.
func keyShape(kind, form, stage, pattern string) KeyShape {
	pattern = strings.NewReplacer("<num>", num, "<roundnum>", roundNum, "<slots>", strings.Join(CurrentPanelSlots, "|")).Replace(pattern)
	return KeyShape{Kind: kind, Form: form, Stage: stage, re: regexp.MustCompile(`^` + pattern + `$`)}
}

var panelShape = keyShape("panel", "panel-<round>-<slot>", "flow.review", `panel-(?P<round><roundnum>)-(?P<slot><slots>)`)

// KeyShapes is every key a dispatch may use, by role. A role absent from it
// gets no dispatch row.
var KeyShapes = map[string][]KeyShape{
	"implementer": {keyShape("task", "task-<id>", "flow.implement", `task-(?P<task><num>)`)},
	"fixer": {
		keyShape("recommit", "recommit-<id>-<n>", "flow.implement", `recommit-(?P<task><num>)-(?P<round><num>)`),
		keyShape("test-fix", "test-fix-<n>", "flow.implement", `test-fix-(?P<round><num>)`),
		keyShape("fix", "fix-<n>", "flow.implement", `fix-(?P<round><num>)`),
		keyShape("minor-fix", "minor-fix-<round>", "flow.review", `minor-fix-(?P<round><roundnum>)`),
		keyShape("panel-fix", "panel-fix-<round>[-<n>]", "flow.review", `panel-fix-(?P<round><roundnum>)(?:-(?P<part><num>))?`),
	},
	"panel-reviewer": {
		panelShape,
		keyShape("fix-review", "fix-review-<n>", "flow.review", `fix-review-(?P<round><num>)`),
	},
	"panel-rerun":      {panelShape},
	"visual-verifier":  {keyShape("visual-verify", "visual-verify-<n>[-<batch>of<total>]", "flow.verify", `visual-verify-(?P<round><num>)(?:-(?P<part><num>of<num>))?`)},
	"explorer":         {keyShape("explore", "explore-<n>", "flow.plan", `explore-(?P<round><num>)`)},
	"designer":         {keyShape("designer", "designer-<n>", "flow.plan", `designer-(?P<round><num>)`)},
	"general":          {keyShape("triage", "triage-<n>", "flow.verify", `triage-(?P<round><num>)`)},
	"qa-tester":        {keyShape("qa", "qa-<n>", "flow.verify", `qa-(?P<round><num>)`)},
	"graph-checker":    {keyShape("graph-check", "graph-check-<n>", "flow.verify", `graph-check-(?P<round><num>)`)},
	"operator-asked":   {keyShape("operator", "operator-<n>", "flow.implement", `operator-(?P<round><num>)`)},
	"self-review-pass": {keyShape("self-review", "self-review-<change>-pass", "flow.self-review", `self-review-\S+-pass`)},
}

// ParsedKey is what a dispatch key says. Round is nil and the strings are
// empty where its shape has no such part.
type ParsedKey struct {
	Kind   string
	Round  *int
	TaskID string
	Slot   string
	Part   string
	// Stage is the shape's usual stage.
	Stage string
}

// ParseKey reads key as one of role's KeyShapes. It runs once, when a row is
// begun; readers use the row's typed columns.
func ParseKey(role, key string) (ParsedKey, error) {
	shapes := KeyShapes[role]
	if len(shapes) == 0 {
		return ParsedKey{}, fmt.Errorf("role %q has no dispatch keys", role)
	}
	forms := make([]string, len(shapes))
	for i, s := range shapes {
		forms[i] = s.Form
		m := s.re.FindStringSubmatch(key)
		if m == nil {
			continue
		}
		out := ParsedKey{Kind: s.Kind, Stage: s.Stage}
		for g, name := range s.re.SubexpNames() {
			switch name {
			case "round":
				n, err := strconv.Atoi(m[g])
				if err != nil {
					return ParsedKey{}, fmt.Errorf("key %q: %w", key, err)
				}
				out.Round = &n
			case "task":
				out.TaskID = m[g]
			case "slot":
				out.Slot = m[g]
			case "part":
				out.Part = m[g]
			}
		}
		return out, nil
	}
	return ParsedKey{}, fmt.Errorf("key %q is not a key of role %q: use %s", key, role, strings.Join(forms, ", "))
}
