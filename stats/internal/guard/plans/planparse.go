// planparse.go holds the tasks.md parsing helpers several guards share.

package plans

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/tweety53/agents/stats/internal/guard/core"
)

// Lines is open(encoding="utf-8").read().splitlines(): strict UTF-8
// (a decode failure is an uncaught exception), universal newlines, then
// every line boundary str.splitlines() knows.
func Lines(b []byte) ([]string, error) {
	s, err := tcfText(b)
	if err != nil {
		return nil, err
	}
	return tcfSplitLines(s), nil
}

// tcfUnfenced calls fn for every body line outside a fence, with its offset;
// fn returning true stops the walk.
func tcfUnfenced(body []string, fn func(offset int, line string) bool) {
	inFence := false
	for i, line := range body {
		if tcfFenceRE.MatchString(line) {
			inFence = !inFence
			continue
		}
		if !inFence && fn(i, line) {
			return
		}
	}
}

// tcfReadPlan reads a tasks.md, relative paths against env.Dir, into Lines.
func tcfReadPlan(env core.Env, path string) ([]string, error) {
	b, err := os.ReadFile(psAbs(env, path))
	if err != nil {
		return nil, err
	}
	return Lines(b)
}

// psAbs is p resolved against env.Dir; empty and absolute paths unchanged.
func psAbs(env core.Env, p string) string {
	if p == "" || filepath.IsAbs(p) {
		return p
	}
	return filepath.Join(env.Dir, p)
}

// tcfWS is the regexp class of core.IsSpaceOrSep's characters.
const tcfWS = `\t\n\v\f\r \x{1c}-\x{1f}\x{85}\p{Z}`

var (
	tcfFenceRE    = regexp.MustCompile("^ {0,3}(`{3,}|~{3,})")
	tcfTaskLineRE = regexp.MustCompile(`^- \[([ x])\] ([0-9]+)\. `)
	tcfBoundaryRE = regexp.MustCompile(`^#{2,3}(?:[` + tcfWS + `]|$)`)
)

// TaskBody is one task of a tasks.md.
type TaskBody struct {
	Id       string
	taskLine int // 1-based line of the task line
}

// IterTasks is iter_tasks.
func IterTasks(lines []string) []TaskBody {
	var tasks []TaskBody
	open, openID, inFence := -1, "", false
	closeAt := func() {
		if open >= 0 {
			tasks = append(tasks, TaskBody{openID, open + 1})
		}
	}
	for i, line := range lines {
		if tcfFenceRE.MatchString(line) {
			inFence = !inFence
			continue
		}
		if inFence {
			continue
		}
		if m := tcfTaskLineRE.FindStringSubmatch(line); m != nil {
			closeAt()
			open, openID = i, m[2]
			continue
		}
		if tcfBoundaryRE.MatchString(line) {
			closeAt()
			open = -1
		}
	}
	closeAt()
	return tasks
}

// tcfText is b as text: strict UTF-8, then \r\n and \r read as \n.
func tcfText(b []byte) (string, error) {
	if !utf8.Valid(b) {
		return "", errors.New("not valid UTF-8")
	}
	return strings.ReplaceAll(strings.ReplaceAll(string(b), "\r\n", "\n"), "\r", "\n"), nil
}

// tcfSplitLines is str.splitlines().
func tcfSplitLines(s string) []string {
	var out []string
	start := 0
	for i, r := range s {
		switch r {
		case '\n', '\r', '\v', '\f', 0x1c, 0x1d, 0x1e, 0x85, 0x2028, 0x2029:
			if r == '\n' && i > 0 && s[i-1] == '\r' {
				start = i + 1
				continue
			}
			out = append(out, s[start:i])
			start = i + utf8.RuneLen(r)
		}
	}
	if start < len(s) {
		out = append(out, s[start:])
	}
	return out
}

// AppRoots is every absolute, backticked `Repo root` cell of an `## apps`
// table body.
func AppRoots(apps string) []string {
	var roots []string
	for _, line := range strings.Split(apps, "\n") {
		cells := strings.Split(line, "|")
		if len(cells) < 4 {
			continue
		}
		cell := strings.Trim(strings.TrimSpace(cells[2]), "`")
		if strings.HasPrefix(cell, "/") {
			roots = append(roots, cell)
		}
	}
	return roots
}
