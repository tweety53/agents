package records

import (
	"cmp"
	"fmt"
	"strings"
)

// Label words what a dispatch does from its typed columns. A row they do not
// describe shows its key, else its role.
func Label(d Dispatch) string {
	label := work(d)
	if d.Attempt > 1 {
		label += fmt.Sprintf(", attempt %d", d.Attempt)
	}
	return label
}

func work(d Dispatch) string {
	raw := cmp.Or(d.Key, d.Role)
	// Old rows of several tasks carry their ids in Part.
	tasks := taskWords(cmp.Or(d.TaskID, d.Part))
	part := ""
	if d.Part != "" {
		part = " · " + d.Part
	}
	switch d.Kind {
	case "task":
		switch reviewer := Class(d.Role) == "reviewer"; {
		case tasks == "":
			return raw
		case reviewer:
			return "Reviewing " + tasks + numbered(" after fix", d.Round)
		case d.Round != nil:
			return "Fixing review findings on " + tasks + numbered(", round", d.Round)
		}
		return "Implementing " + tasks
	case "recommit":
		if tasks == "" {
			return raw
		}
		return "Re-committing " + tasks + numbered(", attempt", d.Round)
	case "test-fix":
		if d.Part == "full-suite" { // old rows only
			return "Fixing the full test suite" + numbered(", round", d.Round)
		}
		return "Fixing test failures" + numbered(", round", d.Round)
	case "fix":
		return "Fixing defect" + numbered(", round", d.Round) + part
	case "minor-fix":
		return "Fixing minor review findings" + numbered(", round", d.Round)
	case "panel-fix":
		return "Fixing code review findings" + numbered(", round", d.Round) + part
	case "panel":
		slots := ""
		if d.Slot != "" {
			slots = ": " + strings.NewReplacer("+", ", ", "-", " ").Replace(d.Slot)
		}
		return "Code review" + numbered(" round", d.Round) + slots + part
	case "fix-review":
		return "Reviewing fix" + numbered(" round", d.Round)
	case "visual-verify":
		return "Checking the UI" + numbered(", round", d.Round) + part
	case "explore":
		return "Exploring the code"
	case "designer":
		return "Designing" + numbered(", round", d.Round)
	case "triage":
		return "Triaging a failing check" + numbered(", round", d.Round)
	case "qa":
		return "Running QA checklist" + numbered(", round", d.Round)
	case "graph-check":
		return "Checking the test graph"
	case "self-review":
		// Old self-reviews also dispatched planners and fixers.
		if Class(d.Role) == "reviewer" {
			return "Self-review: review pass"
		}
	}
	return raw
}

// numbered is "<words> <n>", or empty without a number.
func numbered(words string, n *int) string {
	if n == nil {
		return ""
	}
	return fmt.Sprintf("%s %d", words, *n)
}

// taskWords is "task <id>", "tasks <id>, <id>" for `+`-joined ids, or empty for none.
func taskWords(ids string) string {
	switch {
	case ids == "":
		return ""
	case strings.Contains(ids, "+"):
		return "tasks " + strings.ReplaceAll(ids, "+", ", ")
	}
	return "task " + ids
}
