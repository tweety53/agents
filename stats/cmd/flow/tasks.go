// Command flow's tasks.go implements `flow tasks tick`: flipping one task's
// own checkbox and every step checkbox in its body from "[ ]" to "[x]", the
// plan read through stats/internal/tasksmd. It does not talk to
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
	"github.com/tweety53/agents/stats/internal/tasksmd"
)

const tasksUsage = `usage: flow tasks tick [-C dir] <change> <task-id>

tasks tick flips one task's own checkbox and every step checkbox in its
body from "[ ]" to "[x]" in <dir>/.flow/changes/<change>/tasks.md. It refuses (exit 1) rather than silently no-opping when the
task is already ticked, or when no task with that id exists in the
plan. <task-id> must be a bare non-negative integer (exit 2 otherwise).
`

func runTasks(ctx context.Context, deps cmdDeps, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, tasksUsage)
		return 2
	}
	switch args[0] {
	case "tick":
		return runTasksTick(ctx, deps, args[1:], stdout, stderr)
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
// change's own directory, without plans.PlanDir's canonical-worktree
// fallback: flow tasks tick only ever runs inside the worktree that owns
// the plan it is ticking.
func planPath(dir, change string) (string, error) {
	if !core.PlainChangeName(change) {
		return "", fmt.Errorf("change name %q must start with a letter or digit and contain only letters, digits, '.', '_' and '-'", change)
	}
	return filepath.Join(plans.ChangeDir(filepath.Join(dir, ".flow", "changes"), change), "tasks.md"), nil
}

func runTasksTick(_ context.Context, deps cmdDeps, args []string, stdout, stderr io.Writer) int {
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

	resolvedDir, err := deps.workDir(*dir)
	if err != nil {
		fmt.Fprintf(stderr, "flow: %v\n", err)
		return 1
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
// non-negative integer: a task's own id is a flat integer, never dotted,
// never signed.
var ErrTaskIDInvalid = errors.New("task id must be a bare non-negative integer")

// ErrTaskNotFound is returned when no column-0 task line in the plan
// carries the requested id.
var ErrTaskNotFound = errors.New("task not found")

// ErrTaskAlreadyTicked is returned when the target task's own checkbox
// is already "[x]" -- refused rather than a silent no-op, so a
// double-tick is visible (the ticket's own stated requirement).
var ErrTaskAlreadyTicked = errors.New("task is already ticked")

var taskIDPattern = regexp.MustCompile(`^[0-9]+$`)

// headingPattern matches a level-2 or level-3 Markdown heading, which
// closes a task's body exactly as a following task line does: a space OR end-of-line after the "#"s, so a
// bare "##"/"###" with nothing following it still closes a body.
var headingPattern = regexp.MustCompile(`^#{2,3}($|\s)`)

// stepCheckboxPattern matches an unticked step line: two columns of
// indent, then a checkbox: a step is indented two columns beneath its
// task. It intentionally does not require the "**Step N: ...**" text that
// follows -- a step is its indent and checkbox, not that label.
var stepCheckboxPattern = regexp.MustCompile(`^  - \[ \] `)

// tickTask flips task <taskID>'s own checkbox and every unticked step
// checkbox in its body, in plan (a whole tasks.md file's bytes), and
// returns the rewritten plan plus how many step checkboxes were
// flipped. Every line outside the task's own body -- including every
// other task -- is returned byte-identical.
//
// A task's body runs from its own task line to the next task line, the
// next level-2/3 heading, or the end of the file. A task line, heading or
// step checkbox inside a fenced example opens no task, closes no body and is
// never ticked: it is documentation, not structure.
func tickTask(plan []byte, taskID string) ([]byte, int, error) {
	if !taskIDPattern.MatchString(taskID) {
		return nil, 0, fmt.Errorf("%w: %q", ErrTaskIDInvalid, taskID)
	}

	lines := bytes.Split(plan, []byte("\n"))
	steps, inBody := 0, false
	for i, line := range tasksmd.Unfenced(plan) {
		task, isTask := tasksmd.ParseLine(i, line)
		if !inBody {
			if !isTask || task.ID != taskID {
				continue
			}
			if task.Ticked {
				return nil, 0, fmt.Errorf("%w: %s", ErrTaskAlreadyTicked, taskID)
			}
			inBody = true
			lines[i] = append([]byte("- [x] "), lines[i][len("- [ ] "):]...)
			continue
		}
		if isTask || headingPattern.MatchString(line) {
			break
		}
		if stepCheckboxPattern.MatchString(line) {
			lines[i] = append([]byte("  - [x] "), lines[i][len("  - [ ] "):]...)
			steps++
		}
	}
	if !inBody {
		return nil, 0, fmt.Errorf("%w: %s", ErrTaskNotFound, taskID)
	}
	return bytes.Join(lines, []byte("\n")), steps, nil
}
