// Command flow's tasks.go implements `flow tasks tick`: flipping one task's
// own checkbox and every step checkbox in its body from "[ ]" to "[x]", per
// skills/flow-contracts/build-green.md's Placement rule. It does not talk to
// flowd: it is a filesystem edit inside a change's own worktree, so -C names
// that worktree's root directly.
package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"

	"github.com/tweety53/agents/stats/internal/guard/core"
	"github.com/tweety53/agents/stats/internal/guard/plans"
)

const tasksUsage = `usage: flow tasks tick [-C dir] <change> <task-id>

tasks tick flips one task's own checkbox and every step checkbox in its
body from "[ ]" to "[x]" in <dir>/<spec-root>/changes/<change>/tasks.md,
where <spec-root> is "spectre" when <dir>/spectre/changes exists,
"openspec" when only <dir>/openspec/changes does, and "spectre"
otherwise. It refuses (exit 1) rather than silently no-opping when the
task is already ticked, or when no task with that id exists in the
plan. <task-id> must be a bare non-negative integer (exit 2 otherwise).
`

func runTasks(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, tasksUsage)
		return 2
	}
	switch args[0] {
	case "tick":
		return runTasksTick(ctx, args[1:], stdout, stderr)
	default:
		fmt.Fprintf(stderr, "flow: unknown tasks command %q\n", args[0])
		fmt.Fprint(stderr, tasksUsage)
		return 2
	}
}

// planPath returns <dir>/<spec-root>/changes/<change>/tasks.md
// (plans.ChangeDir), or an error when change fails core.PlainChangeName,
// so a value like "../escape" can never walk it outside
// <dir>/<spec-root>/changes/. It resolves only the
// change's own directory -- no link.md/peer indirection the way
// stats/internal/guard/plans/changeplan.go's PlanPath offers guards checking
// a different worktree's plan from outside it: flow tasks tick only
// ever runs inside the worktree that owns the plan it is ticking
// (design.md's tasks-tick-no-peer-indirection).
func planPath(dir, change string) (string, error) {
	if !core.PlainChangeName(change) {
		return "", fmt.Errorf("change name %q must start with a letter or digit and contain only letters, digits, '.', '_' and '-'", change)
	}
	return filepath.Join(plans.ChangeDir(filepath.Join(dir, core.SpecRootLeaf(dir, io.Discard), "changes"), change), "tasks.md"), nil
}

func runTasksTick(_ context.Context, args []string, stdout, stderr io.Writer) int {
	fset := flag.NewFlagSet("flow tasks tick", flag.ContinueOnError)
	fset.SetOutput(stderr)
	dir := fset.String("C", "", "resolve the plan as if run from this directory (default: cwd)")
	pos, err := parseInterspersed(fset, args)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		fmt.Fprint(stderr, tasksUsage)
		return 2
	}
	if len(pos) != 2 {
		fmt.Fprintln(stderr, "flow: expected exactly two arguments, the change name and the task id")
		fmt.Fprint(stderr, tasksUsage)
		return 2
	}
	change, taskID := pos[0], pos[1]

	resolvedDir := *dir
	if resolvedDir == "" {
		wd, err := os.Getwd()
		if err != nil {
			fmt.Fprintf(stderr, "flow: resolve working directory: %v\n", err)
			return 1
		}
		resolvedDir = wd
	}

	path, err := planPath(resolvedDir, change)
	if err != nil {
		fmt.Fprintf(stderr, "flow: %v\n", err)
		return 2
	}

	plan, err := os.ReadFile(path)
	if err != nil {
		fmt.Fprintf(stderr, "flow: read %s: %v\n", path, err)
		return 1
	}

	out, steps, err := tickTask(plan, taskID)
	if err != nil {
		if errors.Is(err, ErrTaskIDInvalid) {
			fmt.Fprintf(stderr, "flow: %v\n", err)
			return 2
		}
		fmt.Fprintf(stderr, "flow: %v\n", err)
		return 1
	}

	if err := os.WriteFile(path, out, 0o644); err != nil {
		fmt.Fprintf(stderr, "flow: write %s: %v\n", path, err)
		return 1
	}

	fmt.Fprintf(stdout, "ticked task %s (%d steps)\n", taskID, steps)
	return 0
}

// ErrTaskIDInvalid is returned when the caller's task id is not a bare
// non-negative integer -- build-green.md's Placement rule: a task's own
// id is a flat integer, never dotted, never signed.
var ErrTaskIDInvalid = errors.New("task id must be a bare non-negative integer")

// ErrTaskNotFound is returned when no column-0 task line in the plan
// carries the requested id.
var ErrTaskNotFound = errors.New("task not found")

// ErrTaskAlreadyTicked is returned when the target task's own checkbox
// is already "[x]" -- refused rather than a silent no-op, so a
// double-tick is visible (the ticket's own stated requirement).
var ErrTaskAlreadyTicked = errors.New("task is already ticked")

var taskIDPattern = regexp.MustCompile(`^[0-9]+$`)

// taskLinePattern matches a column-0 task checkbox line: "- [ ] 12. Title"
// or "- [x] 12. Title". Group 1 is the mark (" " or "x"), group 2 is the
// flat integer id.
var taskLinePattern = regexp.MustCompile(`^- \[( |x)\] ([0-9]+)\. `)

// headingPattern matches a level-2 or level-3 Markdown heading, which
// closes a task's body per build-green.md's Placement rule exactly as a
// following task line does. Mirrors stats/internal/guard/plans/planparse.go's
// body-boundary rule exactly: a space OR end-of-line after the "#"s, so a
// bare "##"/"###" with nothing following it still closes a body.
var headingPattern = regexp.MustCompile(`^#{2,3}($|\s)`)

// fencePattern matches a fenced code block delimiter: three or more
// backticks or tildes, with up to three leading spaces of indent.
// Mirrors stats/internal/guard/plans/planparse.go's fence rule exactly.
var fencePattern = regexp.MustCompile("^ {0,3}(`{3,}|~{3,})")

// stepCheckboxPattern matches an unticked step line: two columns of
// indent, then a checkbox, per build-green.md's "a step is indented two
// columns beneath its task" rule. It intentionally does not require the
// "**Step N: ...**" text that follows -- build-green.md defines a step
// by its indent and checkbox, not by that label.
var stepCheckboxPattern = regexp.MustCompile(`^  - \[ \] `)

// tickTask flips task <taskID>'s own checkbox and every unticked step
// checkbox in its body, in plan (a whole tasks.md file's bytes), and
// returns the rewritten plan plus how many step checkboxes were
// flipped. Every line outside the task's own body -- including every
// other task -- is returned byte-identical.
//
// A task's body runs from its own task line to the next task line, the
// next level-2/3 heading, or the end of the file -- build-green.md's
// Placement rule. Fence state is
// tracked across the whole scan (mirroring stats/internal/guard/plans/planparse.go's
// task iteration), so a task line, heading or step checkbox shown inside a
// fenced example opens no task, closes no body and is never ticked --
// it is documentation, not structure.
func tickTask(plan []byte, taskID string) ([]byte, int, error) {
	if !taskIDPattern.MatchString(taskID) {
		return nil, 0, fmt.Errorf("%w: %q", ErrTaskIDInvalid, taskID)
	}

	lines := bytes.Split(plan, []byte("\n"))
	start, end, alreadyTicked, err := taskBody(lines, taskID)
	if err != nil {
		return nil, 0, err
	}
	if alreadyTicked {
		return nil, 0, fmt.Errorf("%w: %s", ErrTaskAlreadyTicked, taskID)
	}

	lines[start] = append([]byte("- [x] "), lines[start][len("- [ ] "):]...)

	steps := 0
	inFence := false
	for i := start + 1; i < end; i++ {
		line := lines[i]
		if fencePattern.Match(line) {
			inFence = !inFence
			continue
		}
		if inFence {
			continue
		}
		if stepCheckboxPattern.Match(line) {
			lines[i] = append([]byte("  - [x] "), line[len("  - [ ] "):]...)
			steps++
		}
	}

	return bytes.Join(lines, []byte("\n")), steps, nil
}

// taskBody finds taskID's column-0 task line in lines, outside fences, and
// returns its index, the index its body ends before (the next task line or
// heading, or len(lines)), and whether its own checkbox is ticked.
func taskBody(lines [][]byte, taskID string) (start, end int, ticked bool, err error) {
	start = -1
	inFence := false
	for i, line := range lines {
		if fencePattern.Match(line) {
			inFence = !inFence
			continue
		}
		if inFence {
			continue
		}
		if m := taskLinePattern.FindSubmatch(line); m != nil && string(m[2]) == taskID {
			start, ticked = i, string(m[1]) == "x"
			break
		}
	}
	if start == -1 {
		return 0, 0, false, fmt.Errorf("%w: %s", ErrTaskNotFound, taskID)
	}
	end = len(lines)
	inFence = false
	for i := start + 1; i < len(lines); i++ {
		line := lines[i]
		if fencePattern.Match(line) {
			inFence = !inFence
			continue
		}
		if !inFence && (taskLinePattern.Match(line) || headingPattern.Match(line)) {
			end = i
			break
		}
	}
	return start, end, ticked, nil
}

// countPlanLines returns the number of plan lines pattern matches outside
// fenced blocks -- taskLinePattern for the task count, correctionPattern
// for the plan-correction count. Fence state is tracked across the whole
// scan exactly as tickTask tracks it, so a line shown inside a fenced
// example is documentation, not structure -- the same rule planparse.go's
// task iteration applies to the same file.
func countPlanLines(plan []byte, pattern *regexp.Regexp) int {
	count := 0
	inFence := false
	for _, line := range bytes.Split(plan, []byte("\n")) {
		if fencePattern.Match(line) {
			inFence = !inFence
			continue
		}
		if inFence {
			continue
		}
		if pattern.Match(line) {
			count++
		}
	}
	return count
}
