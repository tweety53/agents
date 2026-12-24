package land

import (
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/tweety53/agents/stats/internal/guard/core"
	"github.com/tweety53/agents/stats/internal/guard/plans"
	"github.com/tweety53/agents/stats/internal/tasksmd"
)

// Unfinished is the pre-land gate: why change name is not ready to land from
// worktree (none when it is), or an error when it cannot tell, never clear.
//
//  1. No `- [ ]` line at column 0 of tasks.md, outside fences; a box without a
//     number counts, and a plan never written is unfinished.
//  2. No open Critical or Important finding: closed is `fixed` or
//     `withdrawn <reason>`, so a bare `withdrawn` stays open.
//  3. Each panel report's declared findings are recorded in the store.
//
// The plan resolves by plans.PlanDir (a second repository uses the canonical
// worktree's), and findings anchor at the plan's repository when it is not local,
// else that project's empty list would read as clear. Findings come from
// env.Findings, else `flow record findings`; unreadable or malformed is an error.
func Unfinished(env core.Env, worktree, name, canonical string) ([]string, error) {
	if !core.PlainChangeName(name) {
		return nil, fmt.Errorf("change name '%s' is not a plain change name", name)
	}
	if !core.IsDir(worktree) {
		return nil, fmt.Errorf("%s is not a directory", worktree)
	}
	var reasons []string
	planDir, ok := plans.PlanDir(worktree, name, canonical)
	if ok {
		b, err := os.ReadFile(planDir + "/tasks.md")
		if err != nil {
			return nil, err
		}
		n := 0
		for _, line := range tasksmd.Unfenced(b) {
			if strings.HasPrefix(line, "- [ ]") {
				n++
			}
		}
		if n > 0 {
			reasons = append(reasons, strconv.Itoa(n)+" unchecked plan item(s) in "+planDir+"/tasks.md")
		}
	} else {
		reasons = append(reasons, "no plan at "+core.ChangeRoot(worktree, name)+"/tasks.md")
	}

	anchor := worktree
	if planDir != "" && planDir != worktree && !strings.HasPrefix(planDir, worktree+"/") {
		anchor = planDir
	}
	var findings []byte
	if env.Findings != nil {
		var err error
		if findings, err = env.Findings(name); err != nil {
			return nil, fmt.Errorf("cannot read findings for '%s': %w", name, err)
		}
	} else {
		out, errOut, rc := core.Flow(env, false, "record", "findings", "-change", name, "-C", anchor)
		if rc != 0 {
			return nil, fmt.Errorf("cannot read findings for '%s': %s", name, strings.TrimSpace(string(errOut)))
		}
		findings = out
	}
	open, err := openFindings(findings)
	if err != nil {
		return nil, err
	}
	if open > 0 {
		reasons = append(reasons, strconv.Itoa(open)+" open Critical or Important finding(s)")
	}
	unrecorded, err := UnrecordedPanelFindings(worktree, name, findings)
	if err != nil {
		return nil, err
	}
	return append(reasons, unrecorded...), nil
}

// openFindings counts the open Critical and Important findings of one JSON
// array of objects, each carrying a string status.
func openFindings(b []byte) (int, error) {
	var all []map[string]json.RawMessage
	if json.Unmarshal(b, &all) != nil || all == nil {
		return 0, fmt.Errorf("the findings are not one JSON array: %.80s", b)
	}
	n := 0
	for _, f := range all {
		var status, severity string
		if f == nil || !core.IsJSONString(f["status"]) || json.Unmarshal(f["status"], &status) != nil {
			return 0, fmt.Errorf("a finding carries no string status: %.80s", b)
		}
		_ = json.Unmarshal(f["severity"], &severity)
		if sev := strings.ToLower(severity); sev != "critical" && sev != "important" {
			continue
		}
		if rest, withdrawn := strings.CutPrefix(status, "withdrawn"); status != "fixed" && (!withdrawn || strings.TrimSpace(rest) == "") {
			n++
		}
	}
	return n, nil
}
