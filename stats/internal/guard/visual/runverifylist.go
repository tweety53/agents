// flow-guard run-verify-list — run a project's verify lists the way **Inline
// verify** (skills/flow/verify.md) prescribes, and print their `## Report` lines.
//
// Usage: flow-guard run-verify-list [-full] <worktree> <list>[,<list>...] [<change> [<canonical-worktree>]]
//
// Each <list> is lint, test or visual; each is one SECTION.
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
// THE VISUAL TAIL. A `test` section ends with the `## visual verification`
// `verify` row, run after its other commands, when the row is declared,
// `<worktree>/.flow/sdd/decision.json` does not record `visual.verify`
// `skipped`, and `git diff --name-only <base>..HEAD` touches a `ui paths` glob —
// <base> the commit `flow.kickoff` branched <worktree> from (`flow state get
// -C <canonical-worktree> <change>`'s worktrees map), else the merge base of
// HEAD and resolve-base-branch's base, printed as `- kickoff base: not
// recorded …`. A sibling worktree of the change whose diff touches the `ui
// paths` as `<its repository name>/<path>` runs the row too, its path and base
// filling `<frontend-root>` and `<merge-base>`. One whose diff cannot be
// answered (no base, git failing) runs the row as well. A `visual` section
// runs that row alone; skipped, it prints `- visual verify — not run: …`.
// The `specs` and `verify` rows run from <worktree>, or with a `regression
// checkout` cell from that checkout's worktree on <worktree>'s branch, PWD its
// path; a checkout holding none, or whose worktrees cannot be listed, runs no
// row and fails the section.
//
// ONCE PER CHANGE. The row's selection and stack are the change's, not the
// worktree's: every worktree of the change maps the same specs and runs them
// against the same stack. A row that exits 0 on mapped specs writes git file
// `flow-visual-green` of <canonical-worktree> (else <worktree>): a hash of the
// row as it ran and the HEAD of every worktree of the change and of the row
// directory, each tree clean, read before the row and unmoved after it. A later
// tail whose row and HEADs hash the same prints `- visual verify — skipped,
// green for this change at these HEADs` and runs no row; a dirty tree, an
// unreadable HEAD or any moved HEAD runs it. -full always runs it.
//
// THE SELECTION. The `specs` row runs first, its stdout filling the `verify`
// row's `<specs>`. A `specs` row that maps no spec runs no `verify` row. A
// `verify` cell with no `<specs>`, a `specs` row with no merge base, or a failing
// `specs` row fails the section: the whole suite runs only under -full. With no
// `specs` row the section runs no `verify` row and prints `- visual verify — not
// run: no `specs` row …`.
//
// THE FULL SUITE. `-full` runs the `verify` row whole (`<specs>` emptied, no
// `specs` row), and puts FLOW_VERIFY_FULL=1 in every command's environment; a
// default run puts FLOW_VERIFY_FULL= there. It exits 2 before any command
// when a `lint` list is named.
//
// THE VERDICT. A run naming a `test` list, or with a failing section, ends
// with `VERDICT: PASS`, or `VERDICT: FAIL` and one `  failing: <what> — <class>`
// line per failure: a lint command as `lint`; a test command as `undecided`,
// which a `general` agent triages, or as `defect` when its output carries a
// data race; a `visual` row as `visual`; a refused section as `<list> list`.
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
// <canonical-worktree> is where change's state record is read from.
//
// OUTPUT, one block per command in list order: `- `<command>` — exit <n>`, then
// its output indented two spaces (past 20 lines the last 20, after `(truncated
// — last 20 of <N> lines)`), `data race — never environmental` when the output
// carries one, and on a non-zero exit `full output: <git-path
// flow-verify-failed>/<list>-<n>.log`, the earlier logs of that list removed
// first. A `verify` row that ran is reported last in its section.
//
// Exit codes:
//
//	0  every section passed
//	1  a command exited non-zero, or the visual row could not run
//	2  usage, a template line, project-get exit 2, or -full refused
//	3  the one list named is not declared (project-get exit 1): the caller auto-detects

package visual

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/tweety53/agents/stats/internal/guard/core"
	"github.com/tweety53/agents/stats/internal/guard/gitops"
)

// A refusal (exit 2) also prints a report-shaped `— exit 2` line on
// stdout: its reason is on stderr, and a reader of stdout alone, counting `— exit [1-9]`
// lines, would otherwise read the empty report as a list with no failures.
func init() {
	core.Registry["run-verify-list"] = func(args []string, env core.Env, stdout, stderr io.Writer) int {
		rc := RunVerifyList(args, env, stdout, stderr)
		if rc == 2 {
			fmt.Fprintln(stdout, "- `run-verify-list` — exit 2 (stderr says why)")
		}
		return rc
	}
}

var (
	rvlFenceOpen = regexp.MustCompile("^```bash[[:space:]]*$")
	rvlConcur    = regexp.MustCompile(`^[[:space:]]*# concurrent[[:space:]]*$`)
	rvlTemplate  = regexp.MustCompile(`<[A-Za-z][A-Za-z0-9_-]*>`)
)

// rvlKickoffBases is the worktrees map of `flow state get -C <canon>
// <change>`: each worktree's absolute path, in record order, and the commit
// `flow.kickoff` branched it from. With no record -- /flow-interactive keeps
// none, flow is not on PATH or fails -- it is canon's named siblings
// (rvlNamedSiblings).
func rvlKickoffBases(env core.Env, change, canon string) (worktrees []string, bases map[string]string) {
	worktrees, bases = rvlRecordedBases(env, change, canon)
	if len(worktrees) == 0 {
		return rvlNamedSiblings(env, canon)
	}
	return worktrees, bases
}

// rvlNamedSiblings is canon and each worktree of the same name in another
// `*-worktrees` directory beside canon's -- /flow-interactive's
// `<repo>-worktrees/<name>-r<n>`, one per repository a request touches --
// each sibling's base the merge base of its HEAD and its remote base branch.
// None when canon has no such sibling.
func rvlNamedSiblings(env core.Env, canon string) (worktrees []string, bases map[string]string) {
	bases = map[string]string{}
	parent := filepath.Dir(canon)
	if !strings.HasSuffix(parent, "-worktrees") {
		return nil, bases
	}
	matches, _ := filepath.Glob(filepath.Join(filepath.Dir(parent), "*-worktrees", filepath.Base(canon)))
	for _, m := range matches {
		if filepath.Dir(m) == parent || !core.IsDir(m) {
			continue
		}
		// A sibling whose base does not resolve is kept with no base: its
		// diff cannot be answered, which is never read as "no UI change".
		mb := ""
		var base bytes.Buffer
		if core.Registry["resolve-base-branch"]([]string{m}, core.QuietReasons(env), &base, io.Discard) == 0 {
			if out, ok := core.GitOut(env, "-C", m, "merge-base", "HEAD", gitops.ResolveRemoteBase(env, m, strings.TrimSpace(base.String()))); ok {
				mb = strings.TrimSpace(out)
			}
		}
		worktrees, bases[m] = append(worktrees, m), mb
	}
	if len(worktrees) == 0 {
		return nil, bases
	}
	return append([]string{canon}, worktrees...), bases
}

// rvlRecordedBases is rvlKickoffBases from the state record alone, each
// worktree also keyed by its symlink-resolved path.
func rvlRecordedBases(env core.Env, change, canon string) (worktrees []string, bases map[string]string) {
	bases = map[string]string{}
	flow, ok := core.LookPath(env, "flow")
	if !ok || change == "" {
		return nil, bases
	}
	r := vvRun(env, core.Call{Name: flow, Args: []string{"state", "get", "-C", canon, change}, Dir: env.Dir, Env: core.ChildEnv(env)})
	if r.Code != 0 {
		return nil, bases
	}
	st := core.ParseState(string(r.Stdout))
	for i, k := range st.Keys {
		// A worktree recorded with no base (`-`) is kept with none: its diff
		// cannot be answered, which is never read as "no UI change".
		v := st.Values[i]
		if v == "-" {
			v = ""
		}
		worktrees, bases[k] = append(worktrees, k), v
		if r, err := filepath.EvalSymlinks(k); err == nil && bases[r] == "" {
			bases[r] = v
		}
	}
	return worktrees, bases
}

// rvlVisualVerify is THE VISUAL TAIL's `verify` row for wt, cells its
// project.md's cells, and -- when the
// section declares a `specs` row with a base -- that row with
// `<frontend-root>` and `<merge-base>` filled. ok false when the row does not
// run. full runs the row whenever it is declared, `<specs>` emptied and no
// `specs` row.
func rvlVisualVerify(env core.Env, wt string, cells map[string]string, full bool, change, canon string, stdout io.Writer) (cmd, specs string, ok bool) {
	if canon == "" {
		canon = wt
	}
	if cells["verify"] == "" {
		return "", "", false
	}
	if full {
		return strings.ReplaceAll(cells["verify"], "<specs>", ""), "", true
	}
	var d struct {
		Visual struct {
			Verify string `json:"verify"`
		} `json:"visual"`
	}
	if raw, err := os.ReadFile(filepath.Join(core.SDDDir(wt), "decision.json")); err == nil && json.Unmarshal(raw, &d) == nil && d.Visual.Verify == "skipped" {
		return "", "", false
	}
	worktrees, bases := rvlKickoffBases(env, change, canon)
	// A base that does not resolve runs the row: running more is the safe side.
	mb, _ := rvlOwnBase(env, wt, bases, stdout)
	own := rvlUIDiff(env, wt, wt, mb) != 1
	bases[wt] = mb
	siblings := slices.DeleteFunc(worktrees, func(w string) bool { return w == wt })
	answers := map[string]int{}
	for _, s := range siblings {
		if answers[s] = rvlUIDiff(env, wt, s, bases[s]); answers[s] == 2 {
			own = true
		}
	}
	root, base := siblingFrontend(wt, siblings, bases, func(s string) bool { return answers[s] == 0 })
	if !own && root == wt {
		return "", "", false
	}
	if s := cells["specs"]; s != "" && base != "" {
		specs = strings.NewReplacer("<frontend-root>", root, "<merge-base>", base).Replace(s)
	}
	return cells["verify"], specs, true
}

// rvlRowDir is the directory THE VISUAL TAIL's rows run from: wt, or with a
// `regression checkout` cell (absolute, or relative to wt) that checkout's
// worktree on wt's branch, since its main checkout holds a build that is not
// the change's. refuse, when set, is why that checkout cannot host the rows.
func rvlRowDir(env core.Env, wt string, cells map[string]string) (dir, refuse string) {
	c := cells["regression checkout"]
	if c == "" {
		return wt, ""
	}
	if dir = c; !filepath.IsAbs(c) {
		dir = filepath.Join(wt, c)
	}
	r := vvRun(env, core.GitCall(env, nil, "-C", dir, "worktree", "list", "--porcelain"))
	if err := core.ResultErr(r); err != nil {
		return "", fmt.Sprintf("`regression checkout` %s: cannot list its worktrees (%v); fix it, then re-run", dir, err)
	}
	branch, _ := core.GitOut(env, "-C", wt, "branch", "--show-current")
	if w := worktreeOn(string(r.Stdout), strings.TrimSpace(branch)); branch != "" && w != "" {
		return w, ""
	}
	return "", fmt.Sprintf("`regression checkout` %s holds no worktree on this branch; create it, and start the stack the `verify` row needs from it, then re-run", dir)
}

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

func RunVerifyList(args []string, env core.Env, stdout, stderr io.Writer) int {
	// A closed reader (`| head`) must not kill the run before its last
	// command and stamp: writes return EPIPE instead. Notify, not Ignore: an ignored
	// SIGPIPE is inherited by every list command.
	sigpipe := make(chan os.Signal, 1)
	signal.Notify(sigpipe, syscall.SIGPIPE)
	defer signal.Stop(sigpipe)
	abs := func(p string) string {
		if env.Dir != "" && !filepath.IsAbs(p) {
			return filepath.Join(env.Dir, p)
		}
		return p
	}
	const usage = "usage: flow-guard run-verify-list [-full] <worktree> <list>[,<list>...] [<change> [<canonical-worktree>]]"
	full := len(args) > 0 && args[0] == "-full"
	if full {
		args = args[1:]
	}
	if len(args) < 2 || len(args) > 4 {
		fmt.Fprintln(stderr, usage)
		core.Reason(env, "usage")
		return 2
	}
	lists := strings.Split(args[1], ",")
	for _, l := range lists {
		if l != "lint" && l != "test" && l != "visual" {
			fmt.Fprintln(stderr, usage)
			core.Reason(env, "usage")
			return 2
		}
		if full && l == "lint" {
			fmt.Fprintln(stderr, "run-verify-list: -full takes the test or visual list, never lint")
			core.Reason(env, "full-needs-test-or-visual")
			return 2
		}
	}
	wt := abs(args[0])
	if fi, err := os.Stat(wt); err != nil || !fi.IsDir() {
		fmt.Fprintln(stderr, usage)
		core.Reason(env, "usage")
		return 2
	}
	// change and canon name the state record the kickoff base is read from;
	// change is also the change the run is recorded under.
	change, canon := "", ""
	if len(args) >= 3 {
		change = args[2]
		core.RecordChange(env, change)
	}
	if len(args) == 4 {
		canon = abs(args[3])
		if fi, err := os.Stat(canon); err != nil || !fi.IsDir() {
			fmt.Fprintf(stderr, "run-verify-list: <canonical-worktree> %s is no directory\n%s\n", args[3], usage)
			core.Reason(env, "usage")
			return 2
		}
	}
	if change == "" {
		branch, _ := core.GitOut(env, "-C", wt, "branch", "--show-current")
		if c, ok := core.TrimChangeBranch(branch); ok {
			change = c
		} else {
			change = branch
		}
	}
	childEnv := core.ChildEnv(env)
	branch, _ := core.GitOut(env, "-C", wt, "symbolic-ref", "--quiet", "--short", "HEAD")
	if _, isChange := gitops.ChangeName(strings.TrimSpace(branch)); isChange || strings.TrimSpace(branch) == "" {
		prep := vvSibling(env, childEnv, stderr, "prepare-workspace", wt)
		if prep.Code != 0 {
			fmt.Fprintf(stderr, "run-verify-list: flow-guard prepare-workspace failed on %s — no command ran:\n%s", args[0], prep.Stdout)
			core.Reason(env, "prepare-workspace-failed")
			return 2
		}
		for _, kv := range core.ReadLines(string(prep.Stdout)) {
			if k, _, ok := strings.Cut(kv, "="); ok && core.Exportable.MatchString(kv) && env.Getenv(k) == "" {
				childEnv = append(childEnv, kv)
			}
		}
	}
	tmp := env.Getenv("TMPDIR")
	if tmp == "" {
		tmp = "/tmp"
	}
	outDir, err := os.MkdirTemp(tmp, "run-verify-list.")
	if err != nil {
		fmt.Fprintf(stderr, "run-verify-list: cannot create a temporary directory: %v\n", err)
		core.Reason(env, "cannot-create-a-temporary-directory")
		return 2
	}
	defer os.RemoveAll(outDir)

	s := rvlSection{env: env, childEnv: childEnv, wt: wt, full: full, change: change, canon: canon}
	results := make([]*rvlSectionResult, len(lists))
	var wg sync.WaitGroup
	for i, l := range lists {
		results[i] = &rvlSectionResult{}
		dir := filepath.Join(outDir, l)
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := os.Mkdir(dir, 0o777); err != nil {
				fmt.Fprintf(&results[i].stderr, "run-verify-list: cannot create a temporary directory: %v\n", err)
				results[i].rc = 2
				return
			}
			s.run(l, dir, results[i])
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

// rvlSection is what every section of one run shares.
type rvlSection struct {
	env      core.Env
	childEnv []string
	wt       string
	full     bool
	change   string
	canon    string
}

// run runs one section, list, into res, its temporary files under outDir.
func (s rvlSection) run(list, outDir string, res *rvlSectionResult) {
	env, wt, stdout, stderr := s.env, s.wt, &res.stdout, &res.stderr
	// A visual list runs the `verify` row alone: no list to read.
	var body []byte
	if list != "visual" {
		get := vvSibling(env, s.childEnv, stderr, "project-get", wt, list)
		body = get.Stdout
		switch get.Code {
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
	}
	cmds, concurrent := rvlParse(string(body))
	for _, c := range cmds {
		if rvlTemplate.MatchString(c) {
			fmt.Fprintf(stderr, "run-verify-list: %s line is a template, not a command — move it out of the fence: %s\n", list, c)
			core.Reason(env, "line-is-a-template")
			res.rc = 2
			return
		}
	}

	gitOut := func(args ...string) (string, bool) {
		return core.GitOut(env, append([]string{"-C", wt}, args...)...)
	}
	clean := func() bool {
		st, ok := gitOut("status", "--porcelain", "--untracked-files=all")
		return ok && st == ""
	}
	greenSHA, greenFile, green := "", "", false
	if list == "lint" || list == "test" {
		greenSHA, greenFile, green = rvlGreen(env, wt, list)
	}
	keep, _ := gitOut("rev-parse", "--path-format=absolute", "--git-path", "flow-verify-failed")
	if keep != "" {
		os.MkdirAll(keep, 0o777)
		old, _ := filepath.Glob(filepath.Join(keep, list+"-*.log"))
		for _, f := range old {
			os.Remove(f)
		}
	}

	fail := func(line string) {
		res.rc = 1
		res.verdict = append(res.verdict, line)
	}
	// report prints one command's block; name is its kept log's basename.
	report := func(shown string, rc int, file, name string) {
		if rc != 0 {
			res.rc = 1
		}
		fmt.Fprintf(stdout, "- `%s` — exit %d\n", shown, rc)
		out, _ := os.ReadFile(file)
		var lines []string
		if len(out) > 0 {
			lines = strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
		}
		if n := len(lines); n > 20 {
			fmt.Fprintf(stdout, "  (truncated — last 20 of %d lines)\n", n)
			lines = lines[n-20:]
		}
		for _, l := range lines {
			fmt.Fprintf(stdout, "  %s\n", l)
		}
		if rvlRace(out) {
			fmt.Fprintln(stdout, "  data race — never environmental")
		}
		if rc != 0 && keep != "" {
			log := filepath.Join(keep, name+".log")
			os.WriteFile(log, out, 0o666)
			fmt.Fprintf(stdout, "  full output: %s\n", log)
		}
	}
	// Each command runs from the worktree, PWD its logical path.
	cmdEnv := append(s.childEnv[:len(s.childEnv):len(s.childEnv)], "PWD="+wt)
	if s.full {
		cmdEnv = append(cmdEnv, "FLOW_VERIFY_FULL=1")
	} else {
		cmdEnv = append(cmdEnv, "FLOW_VERIFY_FULL=")
	}
	bash := func(cmd string) []string { return []string{"bash", "-c", cmd} }
	// runAll runs cmds at once, at most jobs at a time, each in its own
	// directory of outDir.
	runAll := func(tag string, cs []string, jobs int) []rgtJob {
		argvs := make([][]string, len(cs))
		for k, c := range cs {
			argvs[k] = bash(c)
		}
		dir := filepath.Join(outDir, tag)
		os.MkdirAll(dir, 0o777)
		return rgtRun(context.Background(), argvs, jobs, dir, wt, cmdEnv)
	}

	if !s.full && green {
		fmt.Fprintf(stdout, "- `%s` — skipped, green at this HEAD\n", list)
		cmds = nil
	}
	if list == "test" {
		for i, r := range runAll("test", cmds, max(len(cmds), 1)) {
			report(cmds[i], r.rc, r.out, list+"-"+fmt.Sprint(i))
			if r.rc != 0 {
				// A data race is never environmental: a defect.
				out, _ := os.ReadFile(r.out)
				class := "undecided"
				if rvlRace(out) {
					class = "defect"
				}
				fail("`" + cmds[i] + "` — " + class)
			}
		}
	} else {
		// group holds the list positions of the `lint` commands waiting to run
		// together; flush runs them at once, at most one per CPU.
		var group []int
		flush := func() {
			if len(group) == 0 {
				return
			}
			cs := make([]string, len(group))
			for k, i := range group {
				cs[k] = cmds[i]
			}
			for k, r := range runAll(fmt.Sprint("lint-", group[0]), cs, min(len(cs), runtime.NumCPU())) {
				report(cs[k], r.rc, r.out, list+"-"+fmt.Sprint(group[k]))
				if r.rc != 0 {
					fail("`" + cs[k] + "` — lint")
				}
			}
			group = nil
		}
		for i := range cmds {
			if concurrent[i] {
				group = append(group, i)
				continue
			}
			flush()
			group = []int{i}
			flush()
		}
		flush()
	}
	if list != "lint" {
		// runOne runs one command from dir, PWD its logical path.
		runOne := func(tag, dir, cmd string) rgtJob {
			oneEnv := slices.DeleteFunc(slices.Clone(cmdEnv), func(kv string) bool { return strings.HasPrefix(kv, "PWD=") })
			tmp := filepath.Join(outDir, tag)
			os.MkdirAll(tmp, 0o777)
			return rgtRun(context.Background(), [][]string{bash(cmd)}, 1, tmp, dir, append(oneEnv, "PWD="+dir))[0]
		}
		s.visualTail(list, report, fail, runOne, outDir, stdout)
	}
	if greenSHA != "" && res.rc == 0 && clean() {
		os.WriteFile(greenFile, []byte(greenSHA+"\n"), 0o666)
	}
}

// visualTail runs THE VISUAL TAIL of a test or visual section.
func (s rvlSection) visualTail(list string, report func(shown string, rc int, file, name string), fail func(string), runOne func(tag, dir, cmd string) rgtJob, outDir string, stdout io.Writer) {
	var cells map[string]string
	if b, err := os.ReadFile(filepath.Join(s.wt, ".flow", "project.md")); err == nil {
		cells = core.Cells(string(b))
	}
	rawVerify := cells["verify"]
	cmd, specs, ok := rvlVisualVerify(s.env, s.wt, cells, s.full, s.change, s.canon, stdout)
	var dir, refuse string
	if ok {
		dir, refuse = rvlRowDir(s.env, s.wt, cells)
	}
	switch {
	case !ok:
		if list == "visual" {
			fmt.Fprintln(stdout, "- visual verify — not run: no `verify` row, `visual.verify` skipped, or no `ui paths` change")
		}
		return
	case refuse != "":
		fail("`" + rawVerify + "` — visual")
		fmt.Fprintf(stdout, "- visual verify — not run: %s\n", refuse)
		return
	case s.full:
	case !strings.Contains(rawVerify, "<specs>"):
		fail("`" + rawVerify + "` — visual")
		fmt.Fprintf(stdout, "- visual verify — not run: the `verify` cell has no <specs> placeholder, so it can only run whole, and the whole suite runs only when the operator asks: %s\n", rawVerify)
		return
	case cells["specs"] == "":
		fmt.Fprintln(stdout, "- visual verify — not run: no `specs` row; the whole suite runs only when the operator asks")
		return
	case specs == "":
		fail("`" + rawVerify + "` — visual")
		fmt.Fprintln(stdout, "- visual verify — not run: no merge base to scope the `specs` row to; the whole suite runs only when the operator asks")
		return
	default:
		r := runOne("specs", dir, rvlStdoutOnly(specs, outDir))
		out, _ := os.ReadFile(r.out)
		tokens := strings.Fields(string(out))
		switch {
		case r.rc != 0:
			if b, err := os.ReadFile(filepath.Join(outDir, "specs.stderr")); err == nil {
				if f, err := os.OpenFile(r.out, os.O_APPEND|os.O_WRONLY, 0o644); err == nil {
					_, _ = f.Write(b)
					_ = f.Close()
				}
			}
			report(specs, r.rc, r.out, list+"-specs")
			fail("`" + specs + "` — visual")
			return
		case len(tokens) == 0:
			fmt.Fprintf(stdout, "- `%s` — exit 0, mapped no spec\n", specs)
			return
		}
		cmd = strings.ReplaceAll(rawVerify, "<specs>", strings.Join(tokens, " "))
	}
	key, stamp := "", ""
	if !s.full {
		key, stamp = s.changeKey(dir, cmd), s.visualStamp()
		if b, err := os.ReadFile(stamp); key != "" && stamp != "" && err == nil && strings.TrimSpace(string(b)) == key {
			fmt.Fprintln(stdout, "- visual verify — skipped, green for this change at these HEADs")
			return
		}
	}
	r := runOne("visual", dir, cmd)
	report(cmd, r.rc, r.out, list+"-visual")
	if r.rc != 0 {
		fail("`" + cmd + "` — visual")
		return
	}
	if key != "" && stamp != "" && s.changeKey(dir, cmd) == key {
		os.WriteFile(stamp, []byte(key+"\n"), 0o666)
	}
}

// changeKey hashes the visual row as it runs from dir and the HEAD of every
// worktree of the change, of s.wt and of dir; "" when a HEAD cannot be read or
// a tree is not clean (untracked files included).
func (s rvlSection) changeKey(dir, cmd string) string {
	canon := s.canon
	if canon == "" {
		canon = s.wt
	}
	worktrees, _ := rvlKickoffBases(s.env, s.change, canon)
	seen := map[string]string{}
	for _, w := range append([]string{s.wt, dir}, worktrees...) {
		r := w
		if e, err := filepath.EvalSymlinks(w); err == nil {
			r = e
		}
		if _, ok := seen[r]; !ok {
			seen[r] = w
		}
	}
	var b strings.Builder
	b.WriteString(cmd + "\n")
	for _, r := range slices.Sorted(maps.Keys(seen)) {
		h, ok := core.GitOut(s.env, "-C", seen[r], "rev-parse", "-q", "--verify", "HEAD")
		if !ok || strings.TrimSpace(h) == "" {
			return ""
		}
		if st, ok := core.GitOut(s.env, "-C", seen[r], "status", "--porcelain", "--untracked-files=all"); !ok || st != "" {
			return ""
		}
		fmt.Fprintf(&b, "%s %s\n", r, strings.TrimSpace(h))
	}
	sum := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(sum[:])
}

// visualStamp is git file `flow-visual-green` of the canonical worktree, the
// one every worktree of the change names; "" when git cannot say.
func (s rvlSection) visualStamp() string {
	canon := s.canon
	if canon == "" {
		canon = s.wt
	}
	g, ok := core.GitOut(s.env, "-C", canon, "rev-parse", "--path-format=absolute", "--git-path", "flow-visual-green")
	if !ok {
		return ""
	}
	return strings.TrimSpace(g)
}

// rgtJob is one command's run: its exit code and the file its merged
// stdout+stderr was captured into.
type rgtJob struct {
	rc  int
	out string
}

// rvlRace reports whether a command's output carries a data race.
func rvlRace(out []byte) bool {
	return bytes.Contains(out, []byte("WARNING: DATA RACE")) || bytes.Contains(out, []byte("race detected during execution of test"))
}

// rgtCmd is the list command rgtExec runs; the alias lets tests name the
// type without importing os/exec.
type rgtCmd = exec.Cmd

// rgtExec runs one list command to its exit code: the process boundary
// rgtRun's units replace, since a list command is a process group the guard
// stops on a signal, not a run-to-completion env.Exec call.
var rgtExec = func(cmd *rgtCmd) int { return core.ExitCode(cmd.Run()) }

// rgtRun runs each argv in dir, at most jobs at a time, starting them in list
// order, stdin /dev/null, each in its own process group; results are indexed
// by list position. stdout and stderr share one capture file, so a background
// process a command leaves holding its output never delays the run. When the
// guard is told to stop (SIGTERM, SIGINT, SIGHUP) it stops every group still
// running before it dies of that signal itself: a `kill` of the guard
// otherwise orphans its `verify` row's Playwright run.
func rgtRun(ctx context.Context, argvs [][]string, jobs int, tmpDir, dir string, childEnv []string) []rgtJob {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
	got := make(chan os.Signal, 1)
	go func() {
		select {
		case s := <-stop:
			cancel()
			got <- s
		case <-ctx.Done():
			got <- nil
		}
	}()
	results := make([]rgtJob, len(argvs))
	sem := make(chan struct{}, jobs)
	var wg sync.WaitGroup
	for i, argv := range argvs {
		sem <- struct{}{}
		wg.Add(1)
		go func() {
			defer func() { <-sem; wg.Done() }()
			r := &results[i]
			r.out = filepath.Join(tmpDir, strconv.Itoa(i)+".out")
			f, err := os.Create(r.out)
			if err != nil {
				r.rc = 126
				return
			}
			defer f.Close()
			cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
			cmd.Dir, cmd.Env, cmd.Stdout, cmd.Stderr = dir, childEnv, f, f
			cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
			cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM) }
			cmd.WaitDelay = 10 * time.Second
			r.rc = rgtExec(cmd)
		}()
	}
	wg.Wait()
	cancel()
	signal.Stop(stop)
	s := <-got
	if s == nil {
		select {
		case s = <-stop: // arrived as the last command ended
		default:
		}
	}
	if s != nil {
		_ = syscall.Kill(os.Getpid(), s.(syscall.Signal)) // the default action, now Stop restored it
		time.Sleep(time.Minute)
	}
	return results
}

// rvlStdoutOnly wraps a `specs` command so its stderr -- notes naming the
// files that select nothing -- goes to a file beside the run's output, never
// into the spec list it prints on stdout.
func rvlStdoutOnly(specs, outDir string) string {
	q := "'" + strings.ReplaceAll(filepath.Join(outDir, "specs.stderr"), "'", `'\''`) + "'"
	return "{ " + specs + "\n} 2>" + q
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

// rvlOwnBase is wt's base: its kickoff base in bases (keyed by its
// symlink-resolved path), else the merge base of HEAD and its remote base
// branch, printed as `- kickoff base: not recorded …` on stdout.
func rvlOwnBase(env core.Env, wt string, bases map[string]string, stdout io.Writer) (string, error) {
	r := wt
	if e, err := filepath.EvalSymlinks(wt); err == nil {
		r = e
	}
	if mb := bases[r]; mb != "" {
		return mb, nil
	}
	if mb := bases[wt]; mb != "" {
		return mb, nil
	}
	var base bytes.Buffer
	if core.Registry["resolve-base-branch"]([]string{wt}, core.QuietReasons(env), &base, io.Discard) != 0 {
		return "", fmt.Errorf("no base branch")
	}
	ref := gitops.ResolveRemoteBase(env, wt, strings.TrimSpace(base.String()))
	fmt.Fprintf(stdout, "- kickoff base: not recorded for %s — selecting from merge-base HEAD %s\n", wt, ref)
	m, ok := core.GitOut(env, "-C", wt, "merge-base", "HEAD", ref)
	if !ok {
		return "", fmt.Errorf("no merge base")
	}
	return strings.TrimSpace(m), nil
}

// rvlUIDiff answers whether w's diff from base touches canon's `ui paths`:
// 0 yes, 1 no, 2 cannot answer (no base, git failed, or the trigger could
// not answer). A worktree other than canon has its paths matched as
// `<its repository name>/<path>`, its main checkout's basename.
func rvlUIDiff(env core.Env, canon, w, base string) int {
	if base == "" {
		return 2
	}
	names, ok := core.GitOut(env, "-c", "core.quotePath=false", "-C", w, "diff", "-z", "--no-renames", "--name-only", base+"..HEAD")
	if !ok {
		return 2
	}
	prefix := ""
	if w != canon {
		common, ok := core.GitOut(env, "-C", w, "rev-parse", "--path-format=absolute", "--git-common-dir")
		if !ok {
			return 2
		}
		prefix = filepath.Base(filepath.Dir(strings.TrimSpace(common))) + "/"
	}
	var paths []string
	for _, p := range strings.Split(names, "\x00") {
		if p != "" {
			paths = append(paths, prefix+p)
		}
	}
	return visualTrigger(core.QuietReasons(env), canon, func() ([]string, error) { return paths, nil }, io.Discard, io.Discard)
}
