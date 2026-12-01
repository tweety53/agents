// planparse.go holds the tasks.md parsing helpers several guards share.

package plans

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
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

// ParseTask is the task carrying taskID: its **Files:** paths, backticked, path shorthand expanded,
// none for `Files: none`; false when lines hold no such task.
func ParseTask(lines []string, taskID string) (Task, bool) {
	found := tcfSelectTask(lines, taskID)
	if found == nil {
		return Task{}, false
	}
	task := Task{id: taskID}
	if files := strings.Join(tcfBodyFields(found.lines)["Files"], " "); !tcfNoneOpenRE.MatchString(files) {
		task.Files = tcfPathShorthand(lines).expand(tcfBacktickTokens(files))
	}
	return task, true
}

// tcfBodyFields is parse_task_fields' field walk: each non-fenced field line
// opens a field, a blank or Squash-with line closes it, and every other line
// while one is open is a stripped continuation; a repeated field keeps its
// first occurrence, so a later prose line opening with a field never
// replaces the declaration. Joined with " ", a field's parts are the *_value strings
// parse_task_fields exposes (files_value, tests_value, collateral_value).
func tcfBodyFields(body []string) map[string][]string {
	fields := map[string][]string{}
	current, parts := "", []string(nil)
	commitField := func() {
		if _, seen := fields[current]; current != "" && !seen {
			fields[current] = parts
		}
	}
	tcfUnfenced(body, func(_ int, line string) bool {
		switch m := tcfFieldRE.FindStringSubmatch(line); {
		case tcfSquashFieldRE.MatchString(line):
			commitField()
			current, parts = "", nil
		case m != nil:
			commitField()
			current, parts = m[1], []string{m[2]}
		case core.TrimSpaceOrSep(line) == "":
			commitField()
			current, parts = "", nil
		case current != "":
			parts = append(parts, core.TrimSpaceOrSep(line))
		}
		return false
	})
	commitField()
	return fields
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

// tcfPathShorthand is path_shorthand.
func tcfPathShorthand(lines []string) tcfShorthand {
	sh := tcfShorthand{to: map[string]string{}}
	tasks := IterTasks(lines)
	if len(tasks) == 0 {
		return sh
	}
	var pending []string
	armed := false
	tcfUnfenced(lines[:tasks[0].taskLine-1], func(_ int, line string) bool {
		if core.TrimSpaceOrSep(line) == "" {
			pending, armed = nil, false
			return false
		}
		for i, segment := range strings.Split(line, "`") {
			var words []string
			if i%2 == 1 {
				if segment != "" {
					words = []string{segment}
				}
			} else {
				for _, w := range strings.FieldsFunc(segment, core.IsSpaceOrSep) {
					if w = strings.Trim(w, ".,;:()[]"); w != "" {
						words = append(words, w)
					}
				}
			}
			for _, tok := range words {
				switch {
				case tok == "abbreviates" || tok == "abbreviating":
					armed = true
				case strings.Contains(tok, "/"):
					if armed {
						for _, a := range pending {
							if _, ok := sh.to[a]; !ok {
								sh.to[a] = tok
								sh.keys = append(sh.keys, a)
							}
						}
					}
					pending = nil
				case i%2 == 1:
					pending = append(pending, tok)
				}
			}
		}
		return false
	})
	return sh
}

// tcfBacktickTokens is _extract_backtick_tokens.
func tcfBacktickTokens(value string) []string {
	var tokens []string
	for _, m := range tcfBacktickRE.FindAllStringSubmatch(value, -1) {
		tokens = append(tokens, m[1])
	}
	if tokens == nil {
		if s := core.TrimSpaceOrSep(value); s != "" {
			tokens = []string{s}
		}
	}
	return tokens
}

// tcfSelectSquashWith is select_squash_with: the first candidate whose value
// gates, else the first candidate with no partners; nil value for none.
// gated is the body offset of a gating line, -1 when none gates -- Python's
// `partners is not None`, which an empty partners slice cannot tell apart.
func tcfSelectSquashWith(body []string) (value *string, partners []string, gated int) {
	gated = -1
	tcfUnfenced(body, func(off int, line string) bool {
		m := tcfSquashFieldRE.FindStringSubmatch(line)
		if m == nil {
			return false
		}
		v := core.TrimSpaceOrSep(m[1])
		if g := tcfSquashValueRE.FindStringSubmatch(v); g != nil {
			value, partners, gated = &v, tcfDottedIDRE.FindAllString(g[1], -1), off
			return true
		}
		if value == nil {
			value = &v
		}
		return false
	})
	return value, partners, gated
}

var (
	tcfFieldRE = regexp.MustCompile(`^\*\*(Files|Tests|Regression|Baseline|Commit|Allowed-collateral|Build|After|Decision|Opener|Size):\*\*[` + tcfWS + `]*(.*)$`)
)

var (
	tcfSquashFieldRE = regexp.MustCompile(`^\*\*Squash-with:\*\*[` + tcfWS + `]*(.*)$`)
	tcfSquashValueRE = regexp.MustCompile(`^Task[` + tcfWS + `]+([0-9.,` + tcfWS + `]+)[` + tcfWS + `]*$`)
	tcfDottedIDRE    = regexp.MustCompile(`[0-9]+(?:\.[0-9]+)*`)
)

// AFTER_FIELD_RE is the field's presence on one physical line; AFTER_VALUE_RE
// the gate: a value is `Task <ids>` or the literal `none`, nothing else.
var (
	tcfAfterFieldRE = regexp.MustCompile(`^\*\*After:\*\*[` + tcfWS + `]*(.*)$`)
	tcfAfterValueRE = regexp.MustCompile(`^(?:Task[` + tcfWS + `]+[0-9.,` + tcfWS + `]+|none)[` + tcfWS + `]*$`)
)

// tcfAfterIDs is after_ids: the ids an After value names, empty for `none`,
// and false when the value does not gate -- a caller never falls back to
// extracting ids from a raw value. The serial default (an absent field means
// every plan-order earlier task) is applied where after-sets are resolved,
// never here.
func tcfAfterIDs(value string) ([]string, bool) {
	if !tcfAfterValueRE.MatchString(value) {
		return nil, false
	}
	if core.TrimSpaceOrSep(value) == "none" {
		return []string{}, true
	}
	return tcfDottedIDRE.FindAllString(value, -1), true
}

// tcfAfter is AfterField: offset is the 0-based body index of the line,
// value its stripped remainder, gates whether ids is what after_ids made of it.
type tcfAfter struct {
	offset int
	value  string
	ids    []string
	gates  bool
}

// tcfSelectAfter is select_after: the first non-fenced candidate whose value
// gates, else the first candidate with gates false; nil when the body carries
// none. Which line is the field is decided here and nowhere else, so a
// non-gating candidate ahead of the real field never shadows it.
func tcfSelectAfter(body []string) *tcfAfter {
	var ungated *tcfAfter
	var found *tcfAfter
	tcfUnfenced(body, func(off int, line string) bool {
		m := tcfAfterFieldRE.FindStringSubmatch(line)
		if m == nil {
			return false
		}
		v := core.TrimSpaceOrSep(m[1])
		if ids, ok := tcfAfterIDs(v); ok {
			found = &tcfAfter{off, v, ids, true}
			return true
		}
		if ungated == nil {
			ungated = &tcfAfter{offset: off, value: v}
		}
		return false
	})
	if found != nil {
		return found
	}
	return ungated
}

// pdbTask is plan-dispatch-bundles.py's Task: one task of a tasks.md, read
// for dispatch bundling. afterSet is the DECLARED ids when the task's
// **After:** value gates (afterDeclared; empty for `none` or `Task ,`) --
// with no field the serial default is applied where bundles are resolved,
// never here. afterMalformed holds the offending value when the field is
// present but does not gate. size is the stripped value of the task's first
// column-0, unfenced **Size:** line; sizeDeclared is false when it has none.
type pdbTask struct {
	id             string
	taskLine       int
	unchecked      bool
	filesPresent   bool
	files          []string
	partners       []string
	afterSet       []string
	afterDeclared  bool
	afterMalformed *string
	size           string
	sizeDeclared   bool
}

// pdbParseTasks is plan-dispatch-bundles.py's parse_tasks: every task of
// lines in document order (IterTasks' task and body grammar), its open
// state read off its own task line, its gated **Squash-with:** partners and
// **After:** field, its **Files:** bullet entries, and its first column-0,
// unfenced **Size:** value.
//
// The first line opening with `**Files:**` opens the field; its entries are
// every immediately following `- ` bullet that is not a checkbox (`- [ ]`,
// `- [x]`, `- [X]`), read until the first line that is not such a bullet. A
// fence line toggles fence state without ending the run, and a fenced line
// is never read. The Files line's own inline value is read as
// ParseTask reads it, through tcfBacktickTokens, `none` declaring no path. An **Allowed-collateral:** entry never joins.
func pdbParseTasks(lines []string) []pdbTask {
	var tasks []pdbTask
	for _, b := range IterTasks(lines) {
		t := pdbTask{id: b.Id, taskLine: b.taskLine, unchecked: tcfTaskLineRE.FindStringSubmatch(lines[b.taskLine-1])[1] == " "}
		if _, partners, gated := tcfSelectSquashWith(b.lines); gated >= 0 {
			t.partners = partners
		}
		if a := tcfSelectAfter(b.lines); a != nil {
			if a.gates {
				t.afterSet, t.afterDeclared = a.ids, true
			} else {
				v := a.value
				t.afterMalformed = &v
			}
		}
		inFence, inFiles := false, false
		for _, line := range b.lines {
			if tcfFenceRE.MatchString(line) {
				inFence = !inFence
				continue
			}
			if inFence {
				continue
			}
			if inFiles {
				if entry, ok := pdbBullet(line); ok {
					t.files = append(t.files, pdbExtractPaths(entry)...)
					continue
				}
				inFiles = false
			}
			if v, ok := strings.CutPrefix(line, "**Size:**"); ok && !t.sizeDeclared {
				t.size, t.sizeDeclared = core.TrimSpaceOrSep(v), true
			}
			if inline, ok := strings.CutPrefix(line, "**Files:**"); ok {
				t.filesPresent, inFiles = true, true
				if !tcfNoneOpenRE.MatchString(inline) {
					t.files = append(t.files, tcfBacktickTokens(inline)...)
				}
			}
		}
		tasks = append(tasks, t)
	}
	return tasks
}

// pdbBullet is BULLET_RE, `^- (?!\[[ xX]\])\s*(.*)$`: a Files entry line --
// never a checkbox, so neither a step nor the next task's own line is read
// as a path -- and its text after the dash and any whitespace.
func pdbBullet(line string) (string, bool) {
	rest, ok := strings.CutPrefix(line, "- ")
	if !ok || len(rest) >= 3 && rest[0] == '[' && strings.IndexByte(" xX", rest[1]) >= 0 && rest[2] == ']' {
		return "", false
	}
	return strings.TrimLeftFunc(rest, core.IsSpaceOrSep), true
}

var (
	pdbEntryPrefixRE = regexp.MustCompile(`^(?:Create|Modify|Delete):[` + tcfWS + `]*`)
	pdbBacktickRE    = regexp.MustCompile("`([^`]+)`")
)

// pdbExtractPaths is _extract_paths: one entry's every backtick-quoted path
// after a Create:/Modify:/Delete: prefix, or its remaining text when it
// quotes none. Paths compare as this literal text, never resolved.
func pdbExtractPaths(entry string) []string {
	stripped := core.TrimSpaceOrSep(pdbEntryPrefixRE.ReplaceAllLiteralString(core.TrimSpaceOrSep(entry), ""))
	var paths []string
	for _, m := range pdbBacktickRE.FindAllStringSubmatch(stripped, -1) {
		paths = append(paths, core.TrimSpaceOrSep(m[1]))
	}
	if paths == nil {
		return []string{stripped}
	}
	return paths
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

type TaskBody struct {
	Id       string
	taskLine int // 1-based line of the task line; the body starts right after it
	lines    []string
}

// IterTasks is iter_tasks.
func IterTasks(lines []string) []TaskBody {
	var tasks []TaskBody
	open, openID, inFence := -1, "", false
	closeAt := func(end int) {
		if open >= 0 {
			tasks = append(tasks, TaskBody{openID, open + 1, lines[open+1 : end]})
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
			closeAt(i)
			open, openID = i, m[2]
			continue
		}
		if tcfBoundaryRE.MatchString(line) {
			closeAt(i)
			open = -1
		}
	}
	closeAt(len(lines))
	return tasks
}

// tcfSelectTask is select_task: the first task carrying taskID, or nil.
func tcfSelectTask(lines []string, taskID string) *TaskBody {
	for _, t := range IterTasks(lines) {
		if t.Id == taskID {
			return &t
		}
	}
	return nil
}

var (
	tcfBacktickRE = regexp.MustCompile("`([^`]+)`")
	tcfNoneOpenRE = regexp.MustCompile(`(?i)^[` + tcfWS + `*_]*none\b`)
)

// Task is TaskFields; a nil pointer is Python's None.
type Task struct {
	id    string
	Files []string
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

// tcfShorthand is path_shorthand's answer, keys in insertion order.
type tcfShorthand struct {
	keys []string
	to   map[string]string
}

// expand is _expand_shorthand: longest abbreviation first.
func (sh tcfShorthand) expand(tokens []string) []string {
	if len(sh.keys) == 0 {
		return tokens
	}
	byLength := slices.Clone(sh.keys)
	sort.SliceStable(byLength, func(a, b int) bool {
		return utf8.RuneCountInString(byLength[a]) > utf8.RuneCountInString(byLength[b])
	})
	out := make([]string, 0, len(tokens))
	for _, tok := range tokens {
		for _, a := range byLength {
			if strings.HasPrefix(tok, a+"/") {
				tok = sh.to[a] + tok[len(a):]
				break
			}
		}
		out = append(out, tok)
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
