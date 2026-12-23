// flow-guard run-verify-list — run a project's lint and test lists and print
// their `## Report` lines.
//
// Usage: flow-guard run-verify-list [-full] <worktree> lint|test|lint,test [<change>]
//
// Each list is one SECTION. The visual checks are run-visual's.
//
// THE WORKSPACE. In a project that declares `## workspace isolation` the guard
// exits 2 before any command unless WORKSPACE_ID is the id of <worktree>'s own
// change branch, so no run reaches the default database: export what
// `prepare-workspace <worktree>` prints first. A worktree on no change branch
// has no such id and is refused too.
//
// THE LIST is every non-blank, non-`#` line inside a ```bash fence of
// `flow-guard project-get <worktree> <list>`'s output, in order. A line holding a
// `<word>` placeholder is a template, not a command: the section is refused
// (exit 2) before any of its commands runs. Each command runs from <worktree>
// in a fresh `bash -c`, stdin /dev/null, its own process group, and the whole
// list always runs. A `test` list's commands run at once and report in list
// order. A `lint` list runs in order, except that consecutive commands each
// under a `# concurrent` line run at once, at most one per CPU.
//
// THE SECTIONS run at once, each to completion whatever another does. Each
// section's output is buffered and printed contiguously, in list order, and
// the run exits with the code of the earliest-listed failing section. A
// section whose list is not declared prints `- <list> — not declared` and does
// not fail the run; a run of one undeclared list exits 3 and prints nothing.
//
// THE FULL SUITE. `-full` puts FLOW_VERIFY_FULL=1 in every command's
// environment; a default run puts FLOW_VERIFY_FULL= there. It exits 2 before
// any command when a `lint` list is named.
//
// THE VERDICT. A run naming a `test` list, or with a failing section, ends
// with `VERDICT: PASS`, or `VERDICT: FAIL` and one `  failing: <what> — <class>`
// line per failure: a lint command as `lint`; a test command as `undecided`,
// which a `general` agent triages, or as `defect` when its output carries a
// data race; a refused section as `<list> list`.
// No command is re-run: a flaky test is fixed at its source.
//
// THE GREEN STAMP. A `lint` or `test` section exiting 0 on a tree clean before
// and after it writes HEAD to `git rev-parse --git-path flow-<list>-green`;
// `flow record request end -outcome landed` and `flow interactive land` refuse
// a commit the lint stamp does not hold. Outside -full, a section whose stamp
// names HEAD on a clean tree prints `- `<list>` — skipped, green at this HEAD`
// and runs no command.
//
// RECORDING. A run is no agent dispatch: flow-guard records it as its own
// guard run, and <change> names the change it is counted under
// (core.RecordChange), which run timings show as `lint & test`.
//
// OUTPUT, one block per command in list order: `- `<command>` — exit <n>`, then
// its output indented two spaces (past 20 lines the last 20, after `(truncated
// — last 20 of <N> lines)`), `data race — never environmental` when the output
// carries one, and on a non-zero exit `full output: <git-path
// flow-verify-failed>/<list>-<n>.log`, the earlier logs of that list removed
// first.
//
// Exit codes:
//
//	0  every section passed
//	1  a command exited non-zero
//	2  usage, the workspace not loaded, a template line, project-get exit 2, or -full refused
//	3  the one list named is not declared (project-get exit 1): the caller auto-detects

package visual

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"

	"github.com/tweety53/agents/stats/internal/guard/core"
)

func init() {
	core.Registry["run-verify-list"] = reported("run-verify-list", runVerifyList)
}

var (
	rvlFenceOpen = regexp.MustCompile("^```bash[[:space:]]*$")
	rvlConcur    = regexp.MustCompile(`^[[:space:]]*# concurrent[[:space:]]*$`)
	rvlTemplate  = regexp.MustCompile(`<[A-Za-z][A-Za-z0-9_-]*>`)
)

// rvlParse reads a verify list out of `project-get <worktree> <list>`'s
// output: every non-blank, non-`#` line inside a ```bash fence, in order, and
// whether a `# concurrent` line stood above it.
func rvlParse(body string) (cmds []string, concurrent []bool) {
	fenced, conc := false, false
	for _, line := range strings.Split(strings.TrimRight(body, "\n"), "\n") {
		switch {
		case rvlFenceOpen.MatchString(line):
			fenced = true
			continue
		case strings.HasPrefix(line, "```"):
			fenced = false
			continue
		}
		fields := strings.Fields(line)
		if !fenced || len(fields) == 0 {
			continue
		}
		if rvlConcur.MatchString(line) {
			conc = true
			continue
		}
		if strings.HasPrefix(fields[0], "#") {
			continue
		}
		cmds, concurrent = append(cmds, line), append(concurrent, conc)
		conc = false
	}
	return cmds, concurrent
}

// rvlSectionResult is one section's run: its exit code, buffered output and
// VERDICT lines.
type rvlSectionResult struct {
	rc             int
	stdout, stderr bytes.Buffer
	verdict        []string
}

func runVerifyList(args []string, env core.Env, stdout, stderr io.Writer) int {
	usage := func() int {
		fmt.Fprintln(stderr, "usage: flow-guard run-verify-list [-full] <worktree> lint|test|lint,test [<change>]")
		core.Reason(env, "usage")
		return 2
	}
	full := len(args) > 0 && args[0] == "-full"
	if full {
		args = args[1:]
	}
	if len(args) < 2 || len(args) > 3 {
		return usage()
	}
	lists := strings.Split(args[1], ",")
	for _, l := range lists {
		if l != "lint" && l != "test" {
			return usage()
		}
	}
	if full && slices.Contains(lists, "lint") {
		fmt.Fprintln(stderr, "run-verify-list: -full takes the test list, never lint")
		core.Reason(env, "full-needs-test")
		return 2
	}
	wt := core.Abs(env, args[0])
	if !core.IsDir(wt) {
		return usage()
	}
	if len(args) == 3 {
		core.RecordChange(env, args[2])
	}
	outDir, ok := openRun(env, "run-verify-list", wt, stderr)
	if !ok {
		return 2
	}
	defer os.RemoveAll(outDir)

	results := make([]*rvlSectionResult, len(lists))
	var wg sync.WaitGroup
	for i, l := range lists {
		results[i] = &rvlSectionResult{}
		wg.Add(1)
		go func() {
			defer wg.Done()
			rvlSection(env, wt, l, full, filepath.Join(outDir, l), results[i])
		}()
	}
	wg.Wait()

	rc, failing, tested := 0, []string(nil), false
	for i, l := range lists {
		r := results[i]
		stdout.Write(r.stdout.Bytes())
		stderr.Write(r.stderr.Bytes())
		if r.rc == 3 {
			if len(lists) == 1 {
				return 3
			}
			fmt.Fprintf(stdout, "- %s — not declared\n", l)
			continue
		}
		if r.rc != 0 && rc == 0 {
			rc = r.rc
		}
		tested = tested || l == "test"
		failing = append(failing, r.verdict...)
		if r.rc != 0 && len(r.verdict) == 0 {
			failing = append(failing, fmt.Sprintf("%s list — exit %d", l, r.rc))
		}
	}
	switch {
	case rc != 0:
		fmt.Fprintln(stdout, "VERDICT: FAIL")
		for _, v := range failing {
			fmt.Fprintf(stdout, "  failing: %s\n", v)
		}
	case tested:
		fmt.Fprintln(stdout, "VERDICT: PASS")
	}
	return rc
}

// rvlSection runs one section, list, into res, its temporary files under tmp.
func rvlSection(env core.Env, wt, list string, full bool, tmp string, res *rvlSectionResult) {
	stdout, stderr := &res.stdout, &res.stderr
	var body bytes.Buffer
	switch core.Nested("project-get", []string{wt, list}, env, &body, stderr) {
	case 0:
	case 1:
		core.Reason(env, "no-list")
		res.rc = 3
		return
	default:
		core.Reason(env, "project-get-failed")
		res.rc = 2
		return
	}
	cmds, concurrent := rvlParse(body.String())
	for _, c := range cmds {
		if rvlTemplate.MatchString(c) {
			fmt.Fprintf(stderr, "run-verify-list: %s line is a template, not a command — move it out of the fence: %s\n", list, c)
			core.Reason(env, "line-is-a-template")
			res.rc = 2
			return
		}
	}

	greenSHA, greenFile, green := rvlGreen(env, wt, list)
	run := newListRun(env, wt, list, tmp, full, stdout)
	if !full && green {
		fmt.Fprintf(stdout, "- `%s` — skipped, green at this HEAD\n", list)
		cmds = nil
	}
	// batch runs the commands at list positions from..to at once, at most jobs
	// at a time, and reports them in order.
	batch := func(from, to, jobs int) {
		for k, job := range run.run(fmt.Sprint(from), wt, cmds[from:to], jobs) {
			i := from + k
			run.report(cmds[i], job, fmt.Sprint(i))
			if job.rc == 0 {
				continue
			}
			class := "lint"
			if list == "test" {
				class = "undecided"
				// A data race is never environmental: a defect.
				if out, _ := os.ReadFile(job.out); rvlRace(out) {
					class = "defect"
				}
			}
			res.rc = 1
			res.verdict = append(res.verdict, "`"+cmds[i]+"` — "+class)
		}
	}
	if list == "test" {
		batch(0, len(cmds), max(len(cmds), 1))
	} else {
		for from := 0; from < len(cmds); {
			to := from + 1
			for concurrent[from] && to < len(cmds) && concurrent[to] {
				to++
			}
			batch(from, to, runtime.NumCPU())
			from = to
		}
	}
	if greenSHA != "" && res.rc == 0 {
		if st, ok := core.GitOut(env, "-C", wt, "status", "--porcelain", "--untracked-files=all"); ok && st == "" {
			os.WriteFile(greenFile, []byte(greenSHA+"\n"), 0o666)
		}
	}
}

// rvlGreen is wt's HEAD and list's `flow-<list>-green` stamp path when the
// tree is clean (both empty otherwise), and whether that stamp names HEAD.
func rvlGreen(env core.Env, wt, list string) (head, stamp string, green bool) {
	git := func(args ...string) (string, bool) {
		return core.GitOut(env, append([]string{"-C", wt}, args...)...)
	}
	h, ok := git("rev-parse", "-q", "--verify", "HEAD")
	if !ok || h == "" {
		return "", "", false
	}
	if st, ok := git("status", "--porcelain", "--untracked-files=all"); !ok || st != "" {
		return "", "", false
	}
	g, ok := git("rev-parse", "--path-format=absolute", "--git-path", "flow-"+list+"-green")
	if !ok || g == "" {
		return "", "", false
	}
	b, _ := os.ReadFile(g)
	return h, g, strings.TrimSpace(string(b)) == h
}
