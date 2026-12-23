// Package tasksmd is the one reader of a change's tasks.md.
package tasksmd

import (
	"iter"
	"regexp"
	"strings"
)

// Task is one task line, `- [ ] 12. Title` at column 0. Line is its 0-based
// index among the plan's "\n"-separated lines.
type Task struct {
	ID, Title string
	Ticked    bool
	Line      int
}

var (
	taskRE  = regexp.MustCompile(`^- \[([ xX])\] ([0-9]+)\. (.*)$`)
	fenceRE = regexp.MustCompile("^ {0,3}(?:(`{3,})([^`]*)|(~{3,})(.*))$")
)

// Parse is every task of plan, in order.
func Parse(plan []byte) []Task {
	var tasks []Task
	for i, line := range Unfenced(plan) {
		if t, ok := ParseLine(i, line); ok {
			tasks = append(tasks, t)
		}
	}
	return tasks
}

// ParseLine reads line i of a plan, as Unfenced yields it, as a task line.
func ParseLine(i int, line string) (Task, bool) {
	m := taskRE.FindStringSubmatch(line)
	if m == nil {
		return Task{}, false
	}
	return Task{ID: m[2], Title: m[3], Ticked: m[1] != " ", Line: i}, true
}

// Unfenced is every line of plan outside a fenced code block, with its index
// and without its line ending. A fence closes on a bare run of its own
// character at least as long as the one that opened it.
func Unfenced(plan []byte) iter.Seq2[int, string] {
	return func(yield func(int, string) bool) {
		fence := ""
		for i, line := range strings.Split(string(plan), "\n") {
			line = strings.TrimSuffix(line, "\r")
			if m := fenceRE.FindStringSubmatch(line); m != nil {
				run, info := m[1]+m[3], m[2]+m[4]
				if fence == "" {
					fence = run
				} else if strings.HasPrefix(run, fence) && strings.TrimSpace(info) == "" {
					fence = ""
				}
				continue
			}
			if fence == "" && !yield(i, line) {
				return
			}
		}
	}
}
