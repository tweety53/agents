package land

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/tweety53/agents/stats/internal/guard/core"
	"github.com/tweety53/agents/stats/internal/guard/plans"
)

// Unfinished is the pre-land gate /flow's prepare runs per worktree: the
// reasons change name is not ready to land from worktree, none when it is,
// and an error when it cannot tell. Three invariants, nothing else:
//
//  1. The plan holds no unticked task: no `- [ ]` line at column 0 of the
//     change's tasks.md. A task line sits at column 0; a step's checkbox is
//     indented beneath it and gates nothing, and an anchored match also skips
//     a plan that quotes a checklist indented in an example. A plan that was
//     never written is unfinished, never clear.
//  2. The store holds no open Critical or Important finding for the change:
//     closed is `fixed` or `withdrawn <reason>` — a bare `withdrawn` is the
//     reasonless drop the finding contract forbids, so it stays open. A Minor
//     never counts.
//  3. The store holds, for each panel report under the worktree's .flow/sdd/,
//     at least as many findings for its round and slot as it declares
//     (UnrecordedPanelFindings).
//
// The plan is resolved by plans.PlanDir, so a satellite of a cross-repository
// change (a link.md under `## Part of`) is judged on its canonical plan; one
// whose canonical plan cannot be reached is an error, never a verdict over a
// plan nobody read. The findings read anchors at the plan's directory when the
// plan is not local: a change's records live under the project of the
// repository holding its plan, and an anchor at a second repository would read
// that project's empty list as clear. The findings are env.Findings when set,
// else `flow record findings`; a file that exists but cannot be read, and a
// findings answer that is not one array of objects with string statuses, are
// errors too — the gate never fails toward clear.
func Unfinished(env core.Env, worktree, name, canonical string) ([]string, error) {
	if !core.PlainChangeName(name) {
		return nil, fmt.Errorf("change name '%s' is not a plain change name", name)
	}
	if !core.IsDir(worktree) {
		return nil, fmt.Errorf("%s is not a directory", worktree)
	}
	var reasons []string
	var planErr bytes.Buffer
	planDir, rc := plans.PlanDir(core.QuietReasons(env), &planErr, worktree, name, canonical)
	switch {
	case rc == 3:
		return nil, fmt.Errorf("the state record resolves '%s' to more than one project's plan: %s", name, strings.TrimSpace(planErr.String()))
	case rc == 0:
		b, err := os.ReadFile(planDir + "/tasks.md")
		if err != nil {
			return nil, err
		}
		if n := bytes.Count(append([]byte("\n"), b...), []byte("\n- [ ]")); n > 0 {
			reasons = append(reasons, strconv.Itoa(n)+" unchecked plan item(s) in "+planDir+"/tasks.md")
		}
	default:
		dir := worktree + "/" + core.SpecRootLeaf(worktree, &planErr) + "/changes/" + name
		if b, err := os.ReadFile(dir + "/link.md"); err == nil && hasLine(string(b), "## Part of") {
			return nil, fmt.Errorf("'%s' is a satellite change and its canonical plan could not be resolved", name)
		}
		reasons = append(reasons, "no plan at "+dir+"/tasks.md")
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
	unrecorded, err := UnrecordedPanelFindings(worktree, findings)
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

func hasLine(s, line string) bool {
	for _, l := range strings.Split(s, "\n") {
		if l == line {
			return true
		}
	}
	return false
}
