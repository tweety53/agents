package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writePlan(t *testing.T, dir, changesLeaf, change, body string) {
	t.Helper()
	planDir := filepath.Join(dir, changesLeaf, "changes", change)
	if err := os.MkdirAll(planDir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(filepath.Join(planDir, "tasks.md"), []byte(body), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
}

func TestTasksTickWritesFile(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	dir := t.TempDir()
	writePlan(t, dir, "spectre", "c", "- [ ] 1. First\n\n  - [ ] **Step 1: a**\n")

	var stdout, stderr bytes.Buffer
	code := run(context.Background(), routedDeps(), []string{"tasks", "tick", "-C", dir, "c", "1"}, env.get, nil, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("code = %d, stderr = %s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "ticked task 1 (1 steps)") {
		t.Errorf("stdout = %q", stdout.String())
	}
	got, err := os.ReadFile(filepath.Join(dir, "spectre", "changes", "c", "tasks.md"))
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if !strings.Contains(string(got), "- [x] 1. First") || !strings.Contains(string(got), "- [x] **Step 1: a**") {
		t.Errorf("file not ticked:\n%s", got)
	}
}

func TestTasksTickAlreadyTickedExitsNonZero(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	dir := t.TempDir()
	writePlan(t, dir, "spectre", "c", "- [x] 1. First\n")

	var stdout, stderr bytes.Buffer
	code := run(context.Background(), routedDeps(), []string{"tasks", "tick", "-C", dir, "c", "1"}, env.get, nil, &stdout, &stderr)
	if code == 0 {
		t.Fatalf("code = 0, want non-zero; stderr = %s", stderr.String())
	}
	if !strings.Contains(stderr.String(), "already ticked") {
		t.Errorf("stderr = %q", stderr.String())
	}
}

func TestTasksTickTaskNotFoundExitsNonZero(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	dir := t.TempDir()
	writePlan(t, dir, "spectre", "c", "- [ ] 1. First\n")

	var stdout, stderr bytes.Buffer
	code := run(context.Background(), routedDeps(), []string{"tasks", "tick", "-C", dir, "c", "9"}, env.get, nil, &stdout, &stderr)
	if code == 0 {
		t.Fatalf("code = 0, want non-zero; stderr = %s", stderr.String())
	}
}

func TestTasksTickInvalidIDExitsTwo(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	dir := t.TempDir()
	writePlan(t, dir, "spectre", "c", "- [ ] 1. First\n")

	var stdout, stderr bytes.Buffer
	code := run(context.Background(), routedDeps(), []string{"tasks", "tick", "-C", dir, "c", "1.1"}, env.get, nil, &stdout, &stderr)
	if code != 2 {
		t.Fatalf("code = %d, want 2; stderr = %s", code, stderr.String())
	}
}

func TestTasksTickMissingPlanExitsNonZero(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	dir := t.TempDir()

	var stdout, stderr bytes.Buffer
	code := run(context.Background(), routedDeps(), []string{"tasks", "tick", "-C", dir, "c", "1"}, env.get, nil, &stdout, &stderr)
	if code == 0 {
		t.Fatalf("code = 0, want non-zero; stderr = %s", stderr.String())
	}
}

func TestTasksTickBadArgCountExitsTwo(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	dir := t.TempDir()
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), routedDeps(), []string{"tasks", "tick", "-C", dir, "c"}, env.get, nil, &stdout, &stderr)
	if code != 2 {
		t.Fatalf("code = %d, want 2; stderr = %s", code, stderr.String())
	}
}

func TestPlanPathRejectsContainmentEscapes(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for _, change := range []string{"../escape", ".hidden", "-flag", "_underscore", ""} {
		if _, err := planPath(dir, change); err == nil {
			t.Errorf("planPath(%q) = nil error, want rejection", change)
		}
	}
}

func TestPlanPathAcceptsValidName(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	got, err := planPath(dir, "valid-name-123")
	if err != nil {
		t.Fatalf("planPath: %v", err)
	}
	want := filepath.Join(dir, ".flow", "changes", "valid-name-123", "tasks.md")
	if got != want {
		t.Errorf("planPath = %q, want %q", got, want)
	}
}

func TestTasksTickRejectsContainmentEscapesEndToEnd(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	dir := t.TempDir()
	for _, change := range []string{"../escape", ".hidden", "-flag", "_underscore"} {
		var stdout, stderr bytes.Buffer
		code := run(context.Background(), routedDeps(), []string{"tasks", "tick", "-C", dir, change, "1"}, env.get, nil, &stdout, &stderr)
		if code != 2 {
			t.Errorf("change %q: code = %d, want 2; stderr = %s", change, code, stderr.String())
		}
	}
}

func TestTasksTickHelpExitsZero(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), routedDeps(), []string{"tasks", "tick", "-h"}, env.get, nil, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("code = %d, want 0; stderr = %s", code, stderr.String())
	}
}

func TestTasksTickExtraPositionalArgExitsTwo(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	dir := t.TempDir()
	writePlan(t, dir, "spectre", "c", "- [ ] 1. First\n")

	var stdout, stderr bytes.Buffer
	code := run(context.Background(), routedDeps(), []string{"tasks", "tick", "-C", dir, "c", "1", "bogus-extra-arg"}, env.get, nil, &stdout, &stderr)
	if code != 2 {
		t.Fatalf("code = %d, want 2; stderr = %s", code, stderr.String())
	}
}

func TestPlanPathRejectsTrailingCharsAfterValidPrefix(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for _, change := range []string{"valid/x", "valid/../../etc/passwd"} {
		if _, err := planPath(dir, change); err == nil {
			t.Errorf("planPath(%q) = nil error, want rejection", change)
		}
	}
}

func TestTickTaskFlipsOwnCheckboxAndSteps(t *testing.T) {
	t.Parallel()
	plan := "# c\n\n- [ ] 1. First\n\n  - [ ] **Step 1: do a thing**\n\n  - [ ] **Step 2: do another**\n\n**Files:** `x`\n"
	out, steps, err := tickTask([]byte(plan), "1")
	if err != nil {
		t.Fatalf("tickTask: %v", err)
	}
	if steps != 2 {
		t.Fatalf("steps = %d, want 2", steps)
	}
	got := string(out)
	if !strings.Contains(got, "- [x] 1. First") {
		t.Errorf("task line not ticked:\n%s", got)
	}
	if strings.Contains(got, "- [ ] **Step") {
		t.Errorf("a step was left unticked:\n%s", got)
	}
	if !strings.Contains(got, "**Files:** `x`") {
		t.Errorf("field line was disturbed:\n%s", got)
	}
}

func TestTickTaskZeroSteps(t *testing.T) {
	t.Parallel()
	plan := "- [ ] 1. First\n\nno steps here.\n\n**Files:** `x`\n"
	out, steps, err := tickTask([]byte(plan), "1")
	if err != nil {
		t.Fatalf("tickTask: %v", err)
	}
	if steps != 0 {
		t.Fatalf("steps = %d, want 0", steps)
	}
	if !strings.Contains(string(out), "- [x] 1. First") {
		t.Errorf("task line not ticked:\n%s", string(out))
	}
}

func TestTickTaskStopsAtNextTaskLine(t *testing.T) {
	t.Parallel()
	plan := "- [ ] 1. First\n\n  - [ ] **Step 1: a**\n\n- [ ] 2. Second\n\n  - [ ] **Step 1: b**\n"
	out, steps, err := tickTask([]byte(plan), "1")
	if err != nil {
		t.Fatalf("tickTask: %v", err)
	}
	if steps != 1 {
		t.Fatalf("steps = %d, want 1 (task 2's step must not be touched)", steps)
	}
	got := string(out)
	if !strings.Contains(got, "- [x] 1. First") {
		t.Errorf("task 1 not ticked:\n%s", got)
	}
	if strings.Contains(got, "- [x] 2. Second") {
		t.Errorf("task 2 was ticked, must not be:\n%s", got)
	}
	if !strings.Contains(got, "- [ ] **Step 1: b**") {
		t.Errorf("task 2's step was flipped, must not be:\n%s", got)
	}
}

func TestTickTaskStopsAtNextHeading(t *testing.T) {
	t.Parallel()
	plan := "- [ ] 1. First\n\n  - [ ] **Step 1: a**\n\n## Part 2\n\n- [ ] 2. Second\n\n  - [ ] **Step 1: b**\n"
	_, steps, err := tickTask([]byte(plan), "1")
	if err != nil {
		t.Fatalf("tickTask: %v", err)
	}
	if steps != 1 {
		t.Fatalf("steps = %d, want 1 (must stop at the ## heading)", steps)
	}
}

func TestTickTaskAlreadyTickedRefuses(t *testing.T) {
	t.Parallel()
	plan := "- [x] 1. First\n\n  - [ ] **Step 1: a**\n"
	_, _, err := tickTask([]byte(plan), "1")
	if !errors.Is(err, ErrTaskAlreadyTicked) {
		t.Fatalf("err = %v, want ErrTaskAlreadyTicked", err)
	}
}

func TestTickTaskNotFound(t *testing.T) {
	t.Parallel()
	plan := "- [ ] 1. First\n"
	_, _, err := tickTask([]byte(plan), "2")
	if !errors.Is(err, ErrTaskNotFound) {
		t.Fatalf("err = %v, want ErrTaskNotFound", err)
	}
}

func TestTickTaskInvalidID(t *testing.T) {
	t.Parallel()
	plan := "- [ ] 1. First\n"
	for _, id := range []string{"1.1", "one", "-1", "", "1 "} {
		if _, _, err := tickTask([]byte(plan), id); !errors.Is(err, ErrTaskIDInvalid) {
			t.Errorf("id %q: err = %v, want ErrTaskIDInvalid", id, err)
		}
	}
}

func TestFenceTruncatesBody(t *testing.T) {
	t.Parallel()
	plan := "- [ ] 1. First\n\n  - [ ] **Step 1: real a**\n\n```\n- [ ] 99. fake, inside a fence\n```\n\n  - [ ] **Step 2: real b, should be ticked**\n"
	out, steps, _ := tickTask([]byte(plan), "1")
	if steps != 2 {
		t.Fatalf("steps = %d, want 2 (fenced fake task line truncated the body): %s", steps, out)
	}
}

func TestTickTaskStopsAtBareHeadingWithNoFollowingTask(t *testing.T) {
	t.Parallel()
	plan := "- [ ] 1. First\n\n  - [ ] **Step 1: a**\n\n## Part 2\n\nsome prose, no more tasks\n"
	_, steps, err := tickTask([]byte(plan), "1")
	if err != nil {
		t.Fatalf("tickTask: %v", err)
	}
	if steps != 1 {
		t.Fatalf("steps = %d, want 1 (must stop at the heading even with no following task line)", steps)
	}
}

func TestTickTaskStopsAtHeadingWithNothingAfterTheHashes(t *testing.T) {
	t.Parallel()
	// "##" with nothing following it (no space, no text) is a heading
	// BODY_BOUNDARY_RE closes on too -- the old headingPattern required a
	// literal trailing space and would have missed this line entirely.
	// No task line follows either, so a missed boundary here can only be
	// caught by a step-checkbox-shaped line past the heading being
	// wrongly ticked -- with a following task line present, the task
	// line alone would still correctly bound the scan and mask the bug.
	plan := "- [ ] 1. First\n\n  - [ ] **Step 1: a**\n\n##\n\n  - [ ] should not count, past a heading\n"
	_, steps, err := tickTask([]byte(plan), "1")
	if err != nil {
		t.Fatalf("tickTask: %v", err)
	}
	if steps != 1 {
		t.Fatalf("steps = %d, want 1 (must stop at a bare \"##\" heading)", steps)
	}
}

func TestTickTaskRequiresSpaceAfterDot(t *testing.T) {
	t.Parallel()
	plan := "- [ ] 1.NoSpace\n"
	_, _, err := tickTask([]byte(plan), "1")
	if !errors.Is(err, ErrTaskNotFound) {
		t.Fatalf("err = %v, want ErrTaskNotFound (missing space after the dot means no task line matches)", err)
	}
}

func TestFenceSuppressesStepTicking(t *testing.T) {
	t.Parallel()
	plan := "- [ ] 1. First\n\n  - [ ] **Step 1: real**\n\n```\n  - [ ] fake step inside fence\n```\n"
	out, steps, err := tickTask([]byte(plan), "1")
	if err != nil {
		t.Fatalf("tickTask: %v", err)
	}
	if steps != 1 {
		t.Fatalf("steps = %d, want 1 (the fenced fake step must not be ticked)", steps)
	}
	if strings.Contains(string(out), "[x] fake step") {
		t.Errorf("fenced fake step was ticked, must not be:\n%s", out)
	}
}

func TestFourSpaceIndentIsNotAFence(t *testing.T) {
	t.Parallel()
	// A "```" indented by four or more spaces is CommonMark's own
	// fence-indent boundary -- an indented code block, not a fence -- so
	// it must not toggle fence state. If it wrongly did, step 2 (which
	// sits between two such lines) would be wrongly suppressed as if
	// inside a fence.
	plan := "- [ ] 1. First\n\n  - [ ] **Step 1: a**\n\n    ```\n\n  - [ ] **Step 2: b**\n\n    ```\n"
	out, steps, err := tickTask([]byte(plan), "1")
	if err != nil {
		t.Fatalf("tickTask: %v", err)
	}
	if steps != 2 {
		t.Fatalf("steps = %d, want 2 (4-space indented \"```\" is not a fence, must not suppress step 2)", steps)
	}
	if strings.Contains(string(out), "- [ ] **Step 2") {
		t.Errorf("step 2 was not ticked:\n%s", out)
	}
}

func TestLevelOneHeadingDoesNotCloseBody(t *testing.T) {
	t.Parallel()
	plan := "- [ ] 1. First\n\n  - [ ] **Step 1: a**\n\n# Not a boundary\n\n  - [ ] **Step 2: b**\n"
	_, steps, err := tickTask([]byte(plan), "1")
	if err != nil {
		t.Fatalf("tickTask: %v", err)
	}
	if steps != 2 {
		t.Fatalf("steps = %d, want 2 (a level-1 heading must not close the task's body)", steps)
	}
}

func TestTickTaskLeavesRestByteIdentical(t *testing.T) {
	t.Parallel()
	plan := "# Title\n\nprose before.\n\n- [ ] 1. First\n\n  - [ ] **Step 1: a**\n\n- [ ] 2. Second\n\nprose after.\n"
	out, _, err := tickTask([]byte(plan), "1")
	if err != nil {
		t.Fatalf("tickTask: %v", err)
	}
	want := "# Title\n\nprose before.\n\n- [x] 1. First\n\n  - [x] **Step 1: a**\n\n- [ ] 2. Second\n\nprose after.\n"
	if string(out) != want {
		t.Fatalf("out =\n%s\nwant\n%s", out, want)
	}
}

func TestStepCheckboxRequiresExactlyTwoSpaceIndent(t *testing.T) {
	t.Parallel()
	plan := "- [ ] 1. First\n\n - [ ] wrong indent, not a step\n\n  - [ ] **Step 1: real**\n"
	out, steps, err := tickTask([]byte(plan), "1")
	if err != nil {
		t.Fatalf("tickTask: %v", err)
	}
	if steps != 1 {
		t.Fatalf("steps = %d, want 1 (the 1-space-indented line must not count as a step)", steps)
	}
	if strings.Contains(string(out), "[x] wrong indent") {
		t.Errorf("wrongly-indented line was ticked, must not be:\n%s", out)
	}
}

func TestStepCheckboxIgnoresAlreadyTickedSteps(t *testing.T) {
	t.Parallel()
	plan := "- [ ] 1. First\n\n  - [x] **Step 1: already done**\n\n  - [ ] **Step 2: new**\n"
	out, steps, err := tickTask([]byte(plan), "1")
	if err != nil {
		t.Fatalf("tickTask: %v", err)
	}
	if steps != 1 {
		t.Fatalf("steps = %d, want 1 (the already-ticked step must not be recounted)", steps)
	}
	if !strings.Contains(string(out), "- [x] **Step 1: already done**") {
		t.Errorf("already-ticked step line was disturbed:\n%s", out)
	}
}
