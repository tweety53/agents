package plans

import (
	"bufio"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/tweety53/agents/stats/internal/guard/core"
)

// flow-guard build-slot-prompt <skill-dir> <abs-worktree> <round> <id>
// -diff <path> [-artifacts <p,…>] [-standards <p,…>] [-global-constraints <path|none>]
// [-worktrees <p,…>] [-repo <name> | -unread <repo,…>] [-fix-report <p,…>] [-panel <slot,…>] [-copies <p,…> [-tests <p,…>]] — assembles one panel
// dispatch's brief (skills/flow/review-panel.md, **One dispatch per slot**) so the
// parent never reads a reviewer template. It writes
// <abs-worktree>/.superpowers/sdd/slot-prompt-<round>-<id>[-<repo>].md:
// the worker-brief read line, a PANEL SLOTS line naming every slot the round
// runs (-panel), a WORKTREES line (-worktrees), a SECTION line (-repo), fragments/fix-round-scope.md with
// <fix report> filled (-fix-report), then the id's `## PASS <id>` section — the
// fenced body of <skill-dir>/<id>-reviewer-prompt.md, dedented, its
// placeholders filled ([PRINCIPLES_PATH] resolved beside the templates, [DIFF_IS_DATA] and
// [READ_ONLY_REVIEW] the text of fragments/diff-is-data.md and fragments/read-only-review.md) —
// and its REPORT FILE line. Prints the written path. Every fragment is a file under
// <skill-dir>/fragments/, delivered as written.
//
// -unread names the sections a round's report left unread: the role's
// same-round re-dispatch, one SECTION line per section, its brief and report
// file named with an -unread suffix in place of -<repo>.
//
// mutation has no template: its PASS section is the diff
// line, a MUTATION COPIES line (-copies, required: the throwaway copies it
// mutates and tests in), fragments/mutation-testing-brief.md, and
// fragments/mutation-entry-context.md with each -tests path listed beneath it under a
// "Read by path." line (never inlined).
//
// Every prompt carries a `**Diff groups:** <path>` line, and the diff's groups file
// <diff minus .diff>.groups.md (the diff-groups guard's output) must sit beside it: without it, exit 2.
// It then carries a `**Diff index**` block: per diff file, the line ranges of its section, each
// readable in one Read (bspDiffIndex); an unreadable diff exits 2.
//
// Exit 0 written; 2 usage, two `+`-joined ids (a dispatch reviews one slot), an id with no
// template, mutation without -copies, -unread with -repo, or a placeholder a template carries that
// no flag filled.
func init() { core.Registry["build-slot-prompt"] = buildSlotPrompt }

var bspPlaceholder = regexp.MustCompile(`\[(DIFF_PATH|ARTIFACT_PATHS|PRINCIPLES_PATH|STANDARDS_PATHS|GLOBAL_CONSTRAINTS|DIFF_IS_DATA|READ_ONLY_REVIEW)\]`)

// bspFragments are the placeholders filled with a fragment file's text, never a flag's list.
var bspFragments = map[string]string{"DIFF_IS_DATA": "diff-is-data.md", "READ_ONLY_REVIEW": "read-only-review.md"}

func buildSlotPrompt(args []string, env core.Env, stdout, stderr io.Writer) int {
	usage := func(msg string) int {
		core.Reason(env, "usage")
		fmt.Fprintln(stderr, "build-slot-prompt: "+msg)
		fmt.Fprintln(stderr, "usage: flow-guard build-slot-prompt <skill-dir> <abs-worktree> <round> <id> -diff <path> [-artifacts <p,…>] [-standards <p,…>] [-global-constraints <path|none>] [-worktrees <p,…>] [-repo <name> | -unread <repo,…>] [-fix-report <p,…>] [-panel <slot,…>] [-copies <p,…> [-tests <p,…>]]")
		return 2
	}
	if len(args) < 4 {
		return usage("missing positional arguments")
	}
	skillDir, wt, id := args[0], args[1], args[3]
	round, err := strconv.Atoi(args[2])
	if err != nil {
		return usage("round is not a number")
	}
	if strings.Contains(id, "+") {
		return usage("a dispatch reviews one slot: " + id + " joins several")
	}
	fs := flag.NewFlagSet("build-slot-prompt", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fill := map[string]*string{
		"DIFF_PATH":          fs.String("diff", "", ""),
		"ARTIFACT_PATHS":     fs.String("artifacts", "", ""),
		"STANDARDS_PATHS":    fs.String("standards", "", ""),
		"GLOBAL_CONSTRAINTS": fs.String("global-constraints", "", ""),
	}
	worktrees := fs.String("worktrees", "", "")
	repo := fs.String("repo", "", "")
	fixReport := fs.String("fix-report", "", "")
	panel := fs.String("panel", "", "")
	unread := fs.String("unread", "", "")
	copies := fs.String("copies", "", "")
	tests := fs.String("tests", "", "")
	if err := fs.Parse(args[4:]); err != nil || fs.NArg() != 0 {
		return usage("bad flags")
	}
	set := map[string]bool{"PRINCIPLES_PATH": true}
	names := map[string]string{"diff": "DIFF_PATH", "artifacts": "ARTIFACT_PATHS", "standards": "STANDARDS_PATHS", "global-constraints": "GLOBAL_CONSTRAINTS"}
	fs.Visit(func(f *flag.Flag) { set[names[f.Name]] = true })
	prin := filepath.Join(skillDir, "engineering-principles.md")
	fill["PRINCIPLES_PATH"] = &prin
	list := func(s string) string { return strings.ReplaceAll(s, ",", ", ") }

	suffix := ""
	switch {
	case *repo != "" && *unread != "":
		return usage("-unread and -repo are exclusive")
	case *repo != "":
		suffix = "-" + *repo
	case *unread != "":
		suffix = "-unread"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Read %s in full first — its **Every dispatch** and **Review mode** paragraphs bind you\n\n", filepath.Join(skillDir, "worker-brief.md"))
	groups := bspGroupsPath(*fill["DIFF_PATH"])
	if !core.IsFile(groups) {
		core.Reason(env, "diff-groups-missing")
		fmt.Fprintln(stderr, "build-slot-prompt: "+groups+" is missing — run flow-guard diff-groups <abs-worktree> <diff-file> first")
		return 2
	}
	fmt.Fprintf(&b, "**Diff groups:** %s\n\n", groups)
	index, err := bspDiffIndex(*fill["DIFF_PATH"])
	if err != nil {
		core.Reason(env, "diff-unreadable")
		fmt.Fprintln(stderr, "build-slot-prompt: "+err.Error())
		return 2
	}
	fmt.Fprintf(&b, "**Diff index** (diff line ranges per file, each one Read unless marked Grep it: offset = first, limit = last - first + 1):\n%s\n", index)
	if *panel != "" {
		fmt.Fprintf(&b, "PANEL SLOTS: %s\n\n", list(*panel))
	}
	if *worktrees != "" {
		fmt.Fprintf(&b, "WORKTREES: %s\n\n", list(*worktrees))
	}
	for _, sec := range strings.Split(*repo+*unread, ",") {
		if sec != "" {
			fmt.Fprintf(&b, "SECTION: %s\n\n", sec)
		}
	}
	if *fixReport != "" {
		quote, err := bspFragment(skillDir, "fix-round-scope.md")
		if err != nil {
			return usage(err.Error())
		}
		b.WriteString(strings.ReplaceAll(quote, "<fix report>", list(*fixReport)) + "\n")
	}
	sdd := filepath.Join(wt, ".superpowers/sdd")
	var body string
	if id == "mutation" {
		if *copies == "" {
			return usage("mutation needs -copies")
		}
		if body, err = bspMutationBody(skillDir, *fill["DIFF_PATH"], list(*copies), *tests); err != nil {
			return usage(err.Error())
		}
	} else {
		src, err := os.ReadFile(filepath.Join(skillDir, id+"-reviewer-prompt.md"))
		if err != nil {
			return usage(fmt.Sprintf("%s has no reviewer template", id))
		}
		body = bspFencedBody(string(src))
	}
	var missing string
	body = bspPlaceholder.ReplaceAllStringFunc(body, func(m string) string {
		k := m[1 : len(m)-1]
		if f, ok := bspFragments[k]; ok {
			text, ferr := bspFragment(skillDir, f)
			if ferr != nil {
				missing = m
				return m
			}
			return strings.TrimSuffix(text, "\n")
		}
		if !set[k] {
			missing = m
			return m
		}
		return list(*fill[k])
	})
	if missing != "" {
		return usage(fmt.Sprintf("%s's template carries %s and no flag fills it", id, missing))
	}
	fmt.Fprintf(&b, "## PASS %s\n\n%s\nREPORT FILE: %s\n\n", id, body,
		filepath.Join(sdd, fmt.Sprintf("panel-report-%d-%s%s.md", round, id, suffix)))
	dst := filepath.Join(sdd, fmt.Sprintf("slot-prompt-%d-%s%s.md", round, id, suffix))
	if err := os.MkdirAll(sdd, 0o755); err != nil {
		return usage(err.Error())
	}
	if err := os.WriteFile(dst, []byte(b.String()), 0o644); err != nil {
		return usage(err.Error())
	}
	fmt.Fprintln(stdout, dst)
	return 0
}

// bspFencedBody is the first ``` fence's body, its common indentation removed.
func bspFencedBody(src string) string {
	var body []string
	in := false
	for _, l := range strings.Split(src, "\n") {
		if strings.HasPrefix(l, "```") {
			if in {
				break
			}
			in = true
			continue
		}
		if in {
			body = append(body, l)
		}
	}
	indent := -1
	for _, l := range body {
		if strings.TrimSpace(l) == "" {
			continue
		}
		if n := len(l) - len(strings.TrimLeft(l, " ")); indent < 0 || n < indent {
			indent = n
		}
	}
	var out strings.Builder
	for _, l := range body {
		if len(l) >= indent && indent > 0 {
			l = l[indent:]
		}
		out.WriteString(strings.TrimRight(l, " ") + "\n")
	}
	return out.String()
}

// bspFragment is the text of <skill-dir>/fragments/<name>, a prompt fragment delivered as written.
func bspFragment(skillDir, name string) (string, error) {
	b, err := os.ReadFile(filepath.Join(skillDir, "fragments", name))
	if err != nil || len(b) == 0 {
		return "", fmt.Errorf("no fragment fragments/%s", name)
	}
	return string(b), nil
}

// bspGroupsPath is the groups file the diff-groups guard writes beside a diff.
func bspGroupsPath(diff string) string {
	return strings.TrimSuffix(diff, ".diff") + ".groups.md"
}

// bspMutationBody is the mutation slot's PASS body (see the header).
func bspMutationBody(skillDir, diff, copies, tests string) (string, error) {
	brief, err := bspFragment(skillDir, "mutation-testing-brief.md")
	if err != nil {
		return "", err
	}
	entry, err := bspFragment(skillDir, "mutation-entry-context.md")
	if err != nil {
		return "", err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "**Diff file:** %s\n\nMUTATION COPIES: %s\n\n%s\n\n%s", diff, copies, strings.TrimSpace(brief), entry)
	for _, p := range strings.Split(tests, ",") {
		if p != "" {
			fmt.Fprintf(&b, "\n### %s\n\nRead by path.\n", p)
		}
	}
	return b.String(), nil
}

// One Read call's safe budget: well under its 25k-token cap by bytes, under its 2000-line default.
const (
	bspIndexMaxBytes = 40000
	bspIndexMaxLines = 1000
)

// bspDiffIndex lists, per file of the diff, the 1-based line ranges of its section (its
// `diff --git` line to the line before the next file or `# worktree:` header), each range within
// bspIndexMax*. A file is named by its absolute path — the worktree its `# worktree:` header
// names joined with its diff path, as diff-groups names it — so two repositories' files never
// share a name. A single line over the byte budget is a range of its own, marked to be Grepped.
func bspDiffIndex(diff string) (string, error) {
	f, err := os.Open(diff)
	if err != nil {
		return "", err
	}
	defer f.Close()
	var b strings.Builder
	wt, name, start, size, n := "", "", 0, 0, 0
	var ranges []string
	cut := func(end int) {
		if name != "" && end >= start {
			r := fmt.Sprintf("%d-%d", start, end)
			if end == start && size > bspIndexMaxBytes {
				r += " (one line over one Read: Grep it)"
			}
			ranges = append(ranges, r)
		}
		start, size = end+1, 0
	}
	flush := func() {
		cut(n)
		if name != "" {
			fmt.Fprintf(&b, "- %s: %s\n", name, strings.Join(ranges, ", "))
		}
		name, ranges = "", nil
	}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<26)
	for sc.Scan() {
		l := sc.Text()
		switch {
		case strings.HasPrefix(l, "# worktree: "):
			flush()
			wt = strings.TrimPrefix(l, "# worktree: ")
			if i := strings.Index(wt, " — "); i >= 0 {
				wt = wt[:i]
			}
		case strings.HasPrefix(l, "diff --git "):
			flush()
			name, start, size = l, n+1, 0
			if i := strings.LastIndex(l, " b/"); i >= 0 {
				name = filepath.Join(wt, l[i+3:])
			}
		case name != "" && size > 0 && (size+len(l)+1 > bspIndexMaxBytes || n+1-start >= bspIndexMaxLines):
			cut(n)
		}
		n++
		size += len(l) + 1
	}
	if err := sc.Err(); err != nil {
		return "", err
	}
	flush()
	return b.String(), nil
}
