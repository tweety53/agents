package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"

	"github.com/tweety53/agents/stats/internal/client"
	"github.com/tweety53/agents/stats/internal/guard/core"
	"github.com/tweety53/agents/stats/internal/guard/integrate"
	"github.com/tweety53/agents/stats/internal/guard/plans"
	"github.com/tweety53/agents/stats/internal/tasksmd"
)

// planPath returns <dir>/<spec-root>/changes/<change>/tasks.md
// (plans.ChangeDir), or an error when change fails core.PlainChangeName,
// so a value like "../escape" can never walk it outside
// <dir>/<spec-root>/changes/. It reads no other worktree of the change.
func planPath(dir, change string) (string, error) {
	if !core.PlainChangeName(change) {
		return "", fmt.Errorf("change name %q must start with a letter or digit and contain only letters, digits, '.', '_' and '-'", change)
	}
	return filepath.Join(plans.ChangeDir(filepath.Join(dir, ".flow", "changes"), change), "tasks.md"), nil
}

// openTaskPlan finds task id in the tasks.md of change, whose worktree
// worktree is.
func openTaskPlan(ctx context.Context, deps cmdDeps, getenv func(string) string, worktree, change, id string) (integrate.TaskPlan, error) {
	path, err := findTasksFile(ctx, deps, getenv, worktree, change)
	if err != nil {
		return integrate.TaskPlan{}, err
	}
	plan, err := os.ReadFile(path)
	if err != nil {
		return integrate.TaskPlan{}, err
	}
	tasks := tasksmd.Parse(plan)
	i := slices.IndexFunc(tasks, func(t tasksmd.Task) bool { return t.ID == id })
	if i < 0 {
		return integrate.TaskPlan{}, fmt.Errorf("%w: %s in %s", ErrTaskNotFound, id, path)
	}
	return integrate.TaskPlan{Ticked: tasks[i].Ticked, Tick: func() error {
		plan, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		out, _, err := tickTask(plan, id)
		if err != nil {
			return err
		}
		return os.WriteFile(path, out, 0o644)
	}}, nil
}

// findTasksFile is change's tasks.md: in worktree, else in the worktree of
// another repository that flowd records for the same change. A record that
// does not name worktree is another project's change of the same name.
func findTasksFile(ctx context.Context, deps cmdDeps, getenv func(string) string, worktree, change string) (string, error) {
	path, err := planPath(worktree, change)
	if err != nil {
		return "", err
	}
	if core.IsFile(path) {
		return path, nil
	}
	found, err := callRecord(ctx, deps, resolveRecordsAddr(getenv), defaultTimeout, func(ctx context.Context, cl *client.Client) ([]client.StateChange, error) {
		return cl.FindState(ctx, change)
	})
	if err != nil {
		return "", fmt.Errorf("%s holds no tasks.md of %s, and the change's other worktrees cannot be read: %w", worktree, change, err)
	}
	for _, record := range found {
		trees := core.ParseState(`{"worktrees":` + string(record.Worktrees) + `}`).Keys
		if !slices.Contains(trees, worktree) {
			continue
		}
		for _, wt := range trees {
			if path, err := planPath(wt, change); err == nil && core.IsFile(path) {
				return path, nil
			}
		}
	}
	return "", fmt.Errorf("no worktree of %s holds its tasks.md", change)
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
