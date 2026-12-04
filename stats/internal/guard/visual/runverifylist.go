// flow-guard run-verify-list — run one of a project's verify lists the way **Inline
// verify** (skills/flow/verify.md) prescribes, and print its `## Report` lines.
//
// Usage: flow-guard run-verify-list [-full] <worktree> lint|test|visual [<change> <key> <session-token|-> <model> <effort> [<canonical-worktree>]]
//
// THE LIST is every non-blank, non-`#` line inside a ```bash fence of
// `flow-guard project-get <worktree> <list>`'s output, in order. A line holding a
// `<word>` placeholder is a template, not a command: the list is refused (exit
// 2) before anything runs. Each command runs from <worktree> in a fresh `bash
// -c`, stdin /dev/null, its own process group, and the whole list always runs.
// A `test` list's commands run at once and report in list order. A `lint` list
// runs in order, except that consecutive commands each under a `# concurrent`
// line run at once, at most one per CPU.
//
// THE VISUAL TAIL. A `test` list ends with the `## visual verification`
// `verify` row, run after every other command, when the row is declared,
// `<worktree>/.superpowers/sdd/decision.json` does not record `visual.verify`
// `skipped`, and `git diff --name-only <base>..HEAD` touches a `ui paths` glob —
// <base> the commit `flow.kickoff` branched <worktree> from (`flow state get`'s
// worktrees map), else the merge base of HEAD and resolve-base-branch's base,
// printed as `- kickoff base: not recorded …`. A sibling worktree of the change
// whose diff touches the `ui paths` as `<its repository name>/<path>` runs the
// row too, its path and base filling `<frontend-root>` and `<merge-base>`. A
// `visual` list runs that row alone; skipped, it prints `- visual verify — not
// run: …` and exits 0. A `regression checkout` cell runs the row from that
// checkout's worktree on <worktree>'s branch; with none — or a `git worktree
// list` that fails there — the row is not run and the list fails.
//
// THE SELECTION. A declared `specs` row runs first, its stdout filling `<specs>`.
// With no `specs` row, one that fails, prints nothing or has no merge base,
// `<specs>` is the smoke set (rvlSmokeSet); a failing row or a missing base
// still fails the list. A `verify` cell with no `<specs>` can only run whole and
// is not run: it fails.
//
// THE FULL SUITE. `-full` runs the `test` or `visual` list with the `verify` row
// whole (`<specs>` emptied, no `specs` row), and puts FLOW_VERIFY_FULL=1 in
// every command's environment; a default run puts FLOW_VERIFY_FULL= there. It
// exits 2 before any command unless FLOW_OPERATOR_FULL_SUITE=1 is set — only the
// operator sets it, an agent hands the operator the command — and with the
// `lint` list.
//
// THE VERDICT. A `test` list ends with `VERDICT: PASS`, or `VERDICT: FAIL` and
// one `  failing: <name> — defect|undecided` line per Go test (`--- FAIL:`) a
// failing command names — `defect` — or, naming none, the command itself as
// `undecided`, which a `general` agent triages, or as `defect` when its output
// carries a data race; a failing `specs` row, or a `verify` row that failed,
// was refused or could not be scoped, is `failing: `<row>` — visual`. No command is re-run: a flaky test is fixed at
// its source.
//
// THE LINT STAMP. A `lint` or `test` run exiting 0 on a tree clean before and
// after it writes HEAD to `git rev-parse --git-path flow-<list>-green`; `flow
// record request end -outcome landed` and `flow interactive land` refuse a
// commit the lint stamp does not hold.
//
// THE GREEN SKIP. Outside -full, a `lint` or `test` list whose stamp names
// HEAD on a clean tree prints `- `<list>` — skipped, green at this HEAD` and
// runs no command; a recorded run still begins and ends its row. A re-run
// would prove nothing new.
//
// THE HEAVY SLOT. A `test` or `visual` list first waits for one of flowd's
// heavy-run slots (core.HeavySlot) and runs nothing when none frees.
//
// RECORDING. Given the five trailing arguments the list records its own
// `verifier` dispatch row: `begin` (`-agent-id inline`, `-diff-base` the HEAD of
// <worktree>) before its first command — a refused begin exits 4 — and `end`
// after its last: `blocked -cause test-failure` when a command failed,
// `completed` otherwise (held until three seconds
// after the begin, the store's inline window). <canonical-worktree> is the `-C`
// of both calls. The key must fold (vgFixSuffix) to `verify` — only when the
// change has one worktree — or `verify-<worktree basename or repository name>`.
// Lint and test share the row: each list marks itself running and, when red,
// blocked, under the git dir; the last to finish ends the row, blocked while any
// mark says so. Before its begin the list ends `aborted` the open inline rows of
// its token and key group a killed run left.
//
// OUTPUT, one block per command in list order: `- `<command>` — exit <n>`, then
// its output indented two spaces (past 20 lines the last 20, after `(truncated
// — last 20 of <N> lines)`), `data race — never environmental` when the output
// carries one, and on a non-zero exit `full output: <git-path
// flow-verify-failed>/<list>-<n>.log`, the earlier logs of that list removed
// first. A `verify` row that ran is reported last.
//
// Exit codes:
//
//	0  every command exited 0
//	1  a command exited non-zero, or the visual row could not run
//	2  usage, a template line, project-get exit 2, a key
//	   that does not fold, no flow binary for the recording, or -full refused
//	3  the list is not declared (project-get exit 1): the caller auto-detects
//	4  the store refused the recording begin: no command ran
//	5  no heavy slot freed: no command ran

package visual

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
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
	"github.com/tweety53/agents/stats/internal/records"
)

// A refusal before any command ran (exit 2) also prints a report-shaped `— exit 2` line on
// stdout: its reason is on stderr, and a reader of stdout alone, counting `— exit [1-9]`
// lines, would otherwise read the empty report as a list with no failures.
func init() {
	core.Registry["run-verify-list"] = func(args []string, env core.Env, stdout, stderr io.Writer) int {
		rc := RunVerifyList(args, env, stdout, stderr)
		if rc == 2 {
			fmt.Fprintln(stdout, "- `run-verify-list` — exit 2, no command ran (stderr says why)")
		}
		return rc
	}
}

var (
	rvlFenceOpen = regexp.MustCompile("^```bash[[:space:]]*$")
	rvlConcur    = regexp.MustCompile(`^[[:space:]]*# concurrent[[:space:]]*$`)
	rvlTemplate  = regexp.MustCompile(`<[A-Za-z][A-Za-z0-9_-]*>`)
)

const (
	// rvlOperatorFull is the variable only the operator sets: -full is
	// refused without it.
	rvlOperatorFull = core.OperatorFullSuiteVar
	// rvlSmokeSet fills `<specs>` when no selection can: Playwright's own
	// filter for the tests tagged `@smoke`.
	rvlSmokeSet = "--grep @smoke"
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
	git := core.EnvGit(env)
	matches, _ := filepath.Glob(filepath.Join(filepath.Dir(parent), "*-worktrees", filepath.Base(canon)))
	for _, m := range matches {
		if filepath.Dir(m) == parent || !core.IsDir(m) {
			continue
		}
		var base bytes.Buffer
		if core.Registry["resolve-base-branch"]([]string{m}, core.QuietReasons(env), &base, io.Discard) != 0 {
			continue
		}
		mb, ok := core.Capture(git("-C", m, "merge-base", "HEAD", gitops.ResolveRemoteBase(git, m, strings.TrimSpace(base.String()))))
		if !ok {
			continue
		}
		worktrees, bases[m] = append(worktrees, m), strings.TrimSpace(mb)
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
	get := exec.Command(flow, "state", "get", "-C", canon, change)
	get.Dir, get.Env = env.Dir, core.ChildEnv(env)
	out, err := get.Output()
	if err != nil {
		return nil, bases
	}
	st := core.ParseState(string(out))
	for i, k := range st.Keys {
		if st.Values[i] != "-" {
			worktrees, bases[k] = append(worktrees, k), st.Values[i]
			if r, err := filepath.EvalSymlinks(k); err == nil && bases[r] == "" {
				bases[r] = st.Values[i]
			}
		}
	}
	return worktrees, bases
}

// rvlVisualVerify is THE VISUAL TAIL's `verify` row for wt, the directory it
// runs from, and -- when the section declares a `specs` row -- that row with
// `<frontend-root>` and `<merge-base>` filled. ok false when the row does not
// run. ok true with cmd "" is a `specs` row with no merge base. refuse, when
// set, is why the `regression checkout` cannot host the row. full runs the row
// whenever it is declared, `<specs>` emptied and no `specs` row.
func rvlVisualVerify(env core.Env, wt string, full bool, change, canon string, stdout io.Writer) (cmd, specs, dir, refuse string, ok bool) {
	if canon == "" {
		canon = wt
	}
	b, err := os.ReadFile(filepath.Join(wt, ".flow", "project.md"))
	if err != nil {
		return "", "", "", "", false
	}
	cells := core.Cells(string(b))
	if cells["verify"] == "" {
		return "", "", "", "", false
	}
	git := core.EnvGit(env)
	// checkout is the change's worktree of the `regression checkout` on wt's
	// branch: the main checkout holds a build that is not the change's.
	checkout := func() (dir, refuse string) {
		c := cells["regression checkout"]
		if c == "" {
			return wt, ""
		}
		if dir = c; !filepath.IsAbs(c) {
			dir = filepath.Join(wt, c)
		}
		list, err := git("-C", dir, "worktree", "list", "--porcelain").Output()
		if err != nil {
			return "", fmt.Sprintf("`regression checkout` %s: cannot list its worktrees (%v); fix it, then re-run", dir, err)
		}
		branch, _ := core.Capture(git("-C", wt, "branch", "--show-current"))
		if w := worktreeOn(string(list), branch); branch != "" && w != "" {
			return w, ""
		}
		return "", fmt.Sprintf("`regression checkout` %s holds no worktree on this branch; create it, and start the stack the `verify` row needs from it, then re-run", dir)
	}
	if full {
		dir, refuse = checkout()
		return strings.ReplaceAll(cells["verify"], "<specs>", ""), "", dir, refuse, true
	}
	var d struct {
		Visual struct {
			Verify string `json:"verify"`
		} `json:"visual"`
	}
	if raw, err := os.ReadFile(core.SDDReadPath(wt, "decision.json")); err == nil && json.Unmarshal(raw, &d) == nil && d.Visual.Verify == "skipped" {
		return "", "", "", "", false
	}
	worktrees, bases := rvlKickoffBases(env, change, canon)
	mb := ""
	changed := func() ([]string, error) {
		r := wt
		if e, err := filepath.EvalSymlinks(wt); err == nil {
			r = e
		}
		if mb = bases[r]; mb == "" {
			var base bytes.Buffer
			if core.Registry["resolve-base-branch"]([]string{wt}, core.QuietReasons(env), &base, io.Discard) != 0 {
				return nil, fmt.Errorf("no base branch")
			}
			ref := gitops.ResolveRemoteBase(git, wt, strings.TrimSpace(base.String()))
			fmt.Fprintf(stdout, "- kickoff base: not recorded for %s — selecting from merge-base HEAD %s\n", wt, ref)
			m, ok := core.Capture(git("-C", wt, "merge-base", "HEAD", ref))
			if !ok {
				return nil, fmt.Errorf("no merge base")
			}
			mb = strings.TrimSpace(m)
		}
		names, ok := core.Capture(git("-C", wt, "diff", "--no-renames", "--name-only", mb+"..HEAD"))
		if !ok {
			return nil, fmt.Errorf("no diff")
		}
		return strings.Split(names, "\n"), nil
	}
	// A base that does not resolve runs the row: running more is the safe side.
	own := visualTrigger(core.QuietReasons(env), wt, changed, io.Discard, io.Discard) != 1
	bases[wt] = mb
	siblings := slices.DeleteFunc(worktrees, func(w string) bool { return w == wt })
	root, base := siblingFrontend(wt, siblings, bases, func(s string) bool {
		names, ok := core.Capture(git("-C", s, "diff", "--no-renames", "--name-only", bases[s]+"..HEAD"))
		common, ok2 := core.Capture(git("-C", s, "rev-parse", "--path-format=absolute", "--git-common-dir"))
		if !ok || !ok2 {
			return false
		}
		e := core.QuietReasons(env)
		e.Stdin = strings.NewReader(names + "\n")
		return core.Registry["check-visual-trigger"]([]string{"--repo", filepath.Base(filepath.Dir(common)), wt}, e, io.Discard, io.Discard) == 0
	})
	if !own && root == wt {
		return "", "", "", "", false
	}
	dir, refuse = checkout()
	if s := cells["specs"]; s != "" {
		if base == "" {
			return "", "", dir, refuse, true
		}
		return cells["verify"], strings.NewReplacer("<frontend-root>", root, "<merge-base>", base).Replace(s), dir, refuse, true
	}
	return cells["verify"], "", dir, refuse, true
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

func RunVerifyList(args []string, env core.Env, stdout, stderr io.Writer) int {
	// A closed reader (`| head`) must not kill the list before its row's
	// `end`: writes return EPIPE instead. Notify, not Ignore: an ignored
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
	const usage = "usage: flow-guard run-verify-list [-full] <worktree> lint|test|visual [<change> <key> <session-token|-> <model> <effort> [<canonical-worktree>]]"
	full := len(args) > 0 && args[0] == "-full"
	if full {
		args = args[1:]
		if len(args) < 2 || (args[1] != "test" && args[1] != "visual") {
			if len(args) >= 2 && args[1] == "lint" {
				fmt.Fprintln(stderr, "run-verify-list: -full takes the test or visual list, never lint")
			} else {
				fmt.Fprintln(stderr, usage)
			}
			core.Reason(env, "full-needs-test-or-visual")
			return 2
		}
		if !core.OperatorFullSuite(env.Getenv) {
			fmt.Fprintf(stderr, "run-verify-list: -full runs the whole suite, which only the operator starts — no command ran. The operator runs it with %s=1 set; an agent never sets that variable, it hands the operator the command instead\n", rvlOperatorFull)
			core.Reason(env, "full-needs-the-operator")
			return 2
		}
	}
	if len(args) >= 2 && strings.Contains(args[1], ",") {
		lists := strings.Split(args[1], ",")
		type res struct {
			rc  int
			out bytes.Buffer
			err bytes.Buffer
		}
		results := make([]res, len(lists))
		var wg sync.WaitGroup
		for i, l := range lists {
			subArgs := make([]string, len(args))
			copy(subArgs, args)
			subArgs[1] = l
			if full {
				subArgs = append([]string{"-full"}, subArgs...)
			}
			wg.Add(1)
			go func(idx int, a []string) {
				defer wg.Done()
				results[idx].rc = RunVerifyList(a, env, &results[idx].out, &results[idx].err)
			}(i, subArgs)
		}
		wg.Wait()
		rc := 0
		for i := range results {
			_, _ = stdout.Write(results[i].out.Bytes())
			_, _ = stderr.Write(results[i].err.Bytes())
			if results[i].rc != 0 && rc == 0 {
				rc = results[i].rc
			}
		}
		return rc
	}
	if (len(args) != 2 && len(args) != 7 && len(args) != 8) || (args[1] != "lint" && args[1] != "test" && args[1] != "visual") {
		fmt.Fprintln(stderr, usage)
		core.Reason(env, "usage")
		return 2
	}
	if fi, err := os.Stat(abs(args[0])); err != nil || !fi.IsDir() {
		fmt.Fprintln(stderr, usage)
		core.Reason(env, "usage")
		return 2
	}
	// THE HEAVY SLOT: before the row's begin, so a refused run records none.
	if args[1] != "lint" {
		release, ok := core.HeavySlot(env, "run-verify-list", "run-verify-list "+args[1]+" "+abs(args[0]), stderr)
		if !ok {
			core.Reason(env, "no-heavy-slot")
			return 5
		}
		defer release()
	}
	// change and canon name the state record the kickoff base is read from.
	change, canon := "", ""
	record := func(string, ...string) bool { return true }
	abortSuperseded := func() {}
	blockedMark := ""
	if len(args) >= 7 {
		flow, ok := core.LookPath(env, "flow")
		if !ok {
			fmt.Fprintln(stderr, "run-verify-list: no flow binary on PATH")
			core.Reason(env, "no-flow-binary-on-path")
			return 2
		}
		wt, verified := args[0], args[0]
		change = args[2]
		if len(args) == 8 {
			wt = args[7]
			canon = abs(wt)
		}
		key, token, model, effort := args[3], args[4], args[5], args[6]
		if token == "-" { // the calling session's own token, the one a hand `flow record dispatch end` infers
			token = core.EnvToken(env)
		}
		if !verifyKeyOK(env, abs(args[0]), key, change, abs(wt)) {
			fmt.Fprintf(stderr, "run-verify-list: key %q does not fold to verify-<repository name>, or to bare verify when the change has one worktree (skills/flow/verify.md, **Recording.**): a change spanning several worktrees requires the -<repository name> suffix — no command ran\n", key)
			core.Reason(env, "key-does-not-fold")
			return 2
		}
		blockedMark = "flow-verify-blocked-" + key + "-" + token
		record = func(verb string, flags ...string) bool {
			argv := []string{"record", "dispatch", verb, "-C", wt, "-change", change}
			if verb == "begin" {
				argv = append(argv, "-role", "verifier", "-model", model, "-effort", effort, "-agent-id", "inline")
				// The verified worktree's HEAD, which the row is judged by; a
				// worktree git cannot resolve records none.
				if head, ok := core.Capture(core.EnvGit(env)("-C", abs(verified), "rev-parse", "HEAD")); ok && head != "" {
					flags = append(flags, "-diff-base", head)
				}
			}
			argv = append(argv, "-key", key, "-session-token", token)
			argv = append(argv, flags...)
			rc, out := core.RunCombined(env, "", flow, argv...)
			if rc == 0 {
				return true
			}
			if verb == "begin" {
				fmt.Fprintf(stderr, "run-verify-list: flow record dispatch begin refused — no command ran: %s\n", strings.TrimSpace(out))
			} else {
				fmt.Fprintf(stderr, "run-verify-list: flow record dispatch %s failed: %s\n", verb, strings.TrimSpace(out))
			}
			return false
		}
		// The open inline row of this token and key group a killed run left
		// is ended aborted before this begin.
		abortSuperseded = func() {
			raw, err := core.RecordRead(env, env.Dispatches, "dispatches", change, wt)
			var rows []struct {
				Key          string `json:"key"`
				Role         string `json:"role"`
				AgentID      string `json:"agentId"`
				SessionToken string `json:"sessionToken"`
				Outcome      string `json:"outcome"`
			}
			if err != nil || json.Unmarshal(raw, &rows) != nil {
				return
			}
			group := vgFixSuffix.ReplaceAllString(key, "verify$2")
			for _, r := range rows {
				if records.Class(r.Role) != "verifier" || r.AgentID != "inline" || r.SessionToken != token || r.Outcome != "" ||
					r.Key == key || vgFixSuffix.ReplaceAllString(r.Key, "verify$2") != group {
					continue
				}
				if rc, out := core.RunCombined(env, "", flow, "record", "dispatch", "end", "-C", wt, "-change", change, "-key", r.Key, "-session-token", token, "-outcome", "aborted"); rc != 0 {
					fmt.Fprintf(stderr, "run-verify-list: flow record dispatch end of superseded row %s failed: %s\n", r.Key, strings.TrimSpace(out))
				}
			}
		}
		args = args[:2]
	}
	wt, list := args[0], args[1]
	childEnv := core.ChildEnv(env)
	branch, _ := core.Capture(core.EnvGit(env)("-C", abs(wt), "symbolic-ref", "--quiet", "--short", "HEAD"))
	if _, change := gitops.ChangeName(strings.TrimSpace(branch)); change || strings.TrimSpace(branch) == "" {
		prep := core.RunSibling(env, "prepare-workspace", abs(wt))
		prep.Env, prep.Stderr = childEnv, stderr
		prepOut, prepErr := prep.Output()
		if prepErr != nil {
			fmt.Fprintf(stderr, "run-verify-list: flow-guard prepare-workspace failed on %s — no command ran:\n%s", wt, prepOut)
			core.Reason(env, "prepare-workspace-failed")
			return 2
		}
		for _, kv := range core.ReadLines(string(prepOut)) {
			if k, _, ok := strings.Cut(kv, "="); ok && core.Exportable.MatchString(kv) && env.Getenv(k) == "" {
				childEnv = append(childEnv, kv)
			}
		}
	}
	rawVerify := ""
	if b, err := os.ReadFile(filepath.Join(abs(wt), ".flow", "project.md")); err == nil {
		rawVerify = core.Cells(string(b))["verify"]
	}

	// A visual list runs the `verify` row alone: no list to read.
	var body []byte
	if list != "visual" {
		get := core.RunSibling(env, "project-get", wt, list)
		get.Env, get.Stderr = childEnv, stderr
		var err error
		body, err = get.Output()
		switch core.ExitCode(err) {
		case 0:
		case 1:
			core.Reason(env, "no-list")
			return 3
		default:
			core.Reason(env, "project-get-failed")
			return 2
		}
	}
	cmds, concurrent := rvlParse(string(body))
	for _, c := range cmds {
		if rvlTemplate.MatchString(c) {
			fmt.Fprintf(stderr, "run-verify-list: %s line is a template, not a command — move it out of the fence: %s\n", list, c)
			core.Reason(env, "line-is-a-template")
			return 2
		}
	}

	gitOut := func(args ...string) (string, bool) {
		return core.Capture(core.EnvGit(env)(append([]string{"-C", wt}, args...)...))
	}
	clean := func() bool {
		st, ok := gitOut("status", "--porcelain", "--untracked-files=all")
		return ok && st == ""
	}
	lintSHA, lintFile := "", ""
	if list == "lint" || list == "test" {
		if h, ok := gitOut("rev-parse", "-q", "--verify", "HEAD"); ok && clean() {
			if g, ok := gitOut("rev-parse", "--path-format=absolute", "--git-path", "flow-"+list+"-green"); ok {
				lintSHA, lintFile = h, g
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
	keep, _ := gitOut("rev-parse", "--path-format=absolute", "--git-path", "flow-verify-failed")
	if keep != "" {
		os.MkdirAll(keep, 0o777)
		old, _ := filepath.Glob(filepath.Join(keep, list+"-*.log"))
		for _, f := range old {
			os.Remove(f)
		}
	}

	failed := 0
	lastLog := "" // the last failing command's kept log
	// report prints one command's block; name is its kept log's basename.
	report := func(shown string, rc int, file, name string) {
		if rc != 0 {
			failed = 1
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
			lastLog = log
			fmt.Fprintf(stdout, "  full output: %s\n", log)
		}
	}
	// Each command runs from the worktree, PWD its logical path.
	cmdEnv := append(childEnv[:len(childEnv):len(childEnv)], "PWD="+abs(wt))
	if full {
		cmdEnv = append(cmdEnv, "FLOW_VERIFY_FULL=1")
	} else {
		// A default run is the smoke set whatever its caller exported.
		cmdEnv = append(cmdEnv, "FLOW_VERIFY_FULL=")
	}
	bash := func(cmd string) []string { return []string{"bash", "-c", cmd} }
	// runIn runs one command from dir in the foreground.
	runIn := func(dir, cmd string) rgtJob {
		return rgtRun(context.Background(), [][]string{bash(cmd)}, 1, outDir, dir, cmdEnv)[0]
	}
	// group holds the list positions of the `lint` commands waiting to run
	// together; flush runs them at once, at most one per CPU.
	var group []int
	flush := func() {
		if len(group) == 0 {
			return
		}
		argvs := make([][]string, len(group))
		for k, i := range group {
			argvs[k] = bash(cmds[i])
		}
		dir := filepath.Join(outDir, fmt.Sprint("lint-", group[0]))
		os.MkdirAll(dir, 0o777)
		for k, r := range rgtRun(context.Background(), argvs, min(len(argvs), runtime.NumCPU()), dir, abs(wt), cmdEnv) {
			report(cmds[group[k]], r.rc, r.out, list+"-"+fmt.Sprint(group[k]))
		}
		group = nil
	}

	abortSuperseded()
	if !record("begin") {
		core.Reason(env, "record-failed")
		return 4
	}
	// Taken once the begin is recorded, never before: the store stamps the
	// begin when it receives it, so a clock read earlier pads short.
	beganAt := time.Now()
	// This list's running mark, written once its begin is accepted and
	// removed at its end, so a sibling list ending green leaves the row to
	// the last one running.
	running := ""
	if blockedMark != "" {
		if p, ok := gitOut("rev-parse", "--path-format=absolute", "--git-path", "flow-verify-running-"+strings.TrimPrefix(blockedMark, "flow-verify-blocked-")); ok {
			running = p
			os.WriteFile(running+"-"+list, nil, 0o666)
		}
	}
	// THE GREEN SKIP: after the begin, so a recorded row still ends by the
	// usual rules, with no command run.
	if !full && (list == "lint" || list == "test") && rvlGreen(env, abs(wt), list) {
		fmt.Fprintf(stdout, "- `%s` — skipped, green at this HEAD\n", list)
		cmds = nil
	}
	var verdict []string // each failing test command's VERDICT line
	if list == "test" {
		argvs := make([][]string, len(cmds))
		for i, c := range cmds {
			argvs[i] = bash(c)
		}
		for i, r := range rgtRun(context.Background(), argvs, max(len(argvs), 1), outDir, abs(wt), cmdEnv) {
			report(cmds[i], r.rc, r.out, list+"-"+fmt.Sprint(i))
			if r.rc == 0 {
				continue
			}
			out, _ := os.ReadFile(r.out)
			names, class := rvlFailingTests(out), "defect"
			if len(names) == 0 {
				// A data race is never environmental: a defect even unnamed.
				if names = []string{"`" + cmds[i] + "`"}; !rvlRace(out) {
					class = "undecided"
				}
			}
			for _, n := range names {
				verdict = append(verdict, n+" — "+class)
			}
		}
	} else {
		for i, c := range cmds {
			if concurrent[i] {
				group = append(group, i)
				continue
			}
			flush()
			r := runIn(abs(wt), c)
			report(c, r.rc, r.out, list+"-"+fmt.Sprint(i))
		}
		flush()
	}
	if list != "lint" {
		if change == "" {
			branch, _ := gitOut("branch", "--show-current")
			if c, ok := core.TrimChangeBranch(branch); ok {
				change = c
			} else {
				change = branch
			}
		}
		cmd, specs, dir, refuse, ok := rvlVisualVerify(env, abs(wt), full, change, canon, stdout)
		switch {
		case !ok:
			if list == "visual" {
				fmt.Fprintln(stdout, "- visual verify — not run: no `verify` row, `visual.verify` skipped, or no `ui paths` change")
			}
		case refuse != "":
			failed = 1
			verdict = append(verdict, "`"+rawVerify+"` — visual")
			fmt.Fprintf(stdout, "- visual verify — not run: %s\n", refuse)
		case !full && !strings.Contains(rawVerify, "<specs>"):
			failed = 1
			verdict = append(verdict, "`"+rawVerify+"` — visual")
			fmt.Fprintf(stdout, "- visual verify — not run: the `verify` cell has no <specs> placeholder, so it can only run whole, and the whole suite runs only when the operator asks: %s\n", rawVerify)
		default:
			// Outside -full the row never runs with `<specs>` empty.
			var tokens []string
			smokeWhy := ""
			switch {
			case full:
			case cmd == "":
				failed = 1
				verdict = append(verdict, "`"+rawVerify+"` — visual")
				fmt.Fprintln(stdout, "- `specs` — not run, no merge base to scope the visual verify to; the whole suite runs only when the operator asks")
				smokeWhy = "the `specs` row has no merge base to scope to"
			case specs == "":
				smokeWhy = "no `specs` row is declared"
			default:
				r := runIn(dir, rvlStdoutOnly(specs, outDir))
				out, _ := os.ReadFile(r.out)
				switch tokens = strings.Fields(string(out)); {
				case r.rc != 0:
					if b, err := os.ReadFile(filepath.Join(outDir, "specs.stderr")); err == nil {
						if f, err := os.OpenFile(r.out, os.O_APPEND|os.O_WRONLY, 0o644); err == nil {
							_, _ = f.Write(b)
							_ = f.Close()
						}
					}
					report(specs, r.rc, r.out, list+"-specs")
					verdict = append(verdict, "`"+specs+"` — visual")
					smokeWhy = "the `specs` row failed"
				case len(tokens) == 0:
					fmt.Fprintf(stdout, "- `%s` — exit 0, mapped no spec\n", specs)
					smokeWhy = "the `specs` row mapped no spec"
				}
			}
			if smokeWhy != "" {
				tokens = strings.Fields(rvlSmokeSet)
				fmt.Fprintf(stderr, "run-verify-list: the visual verify runs the smoke set alone (`%s`) — %s; the whole suite runs only when the operator asks\n", rvlSmokeSet, smokeWhy)
			}
			cmd = strings.ReplaceAll(rawVerify, "<specs>", strings.Join(tokens, " "))
			r := runIn(dir, cmd)
			report(cmd, r.rc, r.out, list+"-visual")
			if r.rc != 0 {
				verdict = append(verdict, "`"+cmd+"` — visual")
			}
		}
	}
	if list == "test" {
		if failed == 0 {
			fmt.Fprintln(stdout, "VERDICT: PASS")
		} else {
			fmt.Fprintln(stdout, "VERDICT: FAIL")
			for _, v := range verdict {
				fmt.Fprintf(stdout, "  failing: %s\n", v)
			}
		}
	}
	if lintSHA != "" && failed == 0 && clean() {
		os.WriteFile(lintFile, []byte(lintSHA+"\n"), 0o666)
	}
	// Lint and test share one dispatch key and run at once: each list marks
	// its own failure, clears its own mark when green, and ends blocked while
	// any mark stands. The ends run under one lock, held through the record,
	// so the list ending last sees the other's mark. A list that would end the
	// row completed while a sibling's running mark stands records no end.
	anyBlocked, siblingRunning := false, false
	if blockedMark != "" {
		if mark, ok := gitOut("rev-parse", "--path-format=absolute", "--git-path", blockedMark); ok {
			if lock, err := os.OpenFile(mark+".lock", os.O_CREATE|os.O_RDWR, 0o666); err == nil {
				defer lock.Close()
				syscall.Flock(int(lock.Fd()), syscall.LOCK_EX)
			}
			if failed != 0 {
				os.WriteFile(mark+"-"+list, nil, 0o666)
			} else {
				os.Remove(mark + "-" + list)
			}
			for _, l := range []string{"lint", "test", "visual"} {
				if _, err := os.Stat(mark + "-" + l); err == nil {
					anyBlocked = true
				}
			}
			if running != "" {
				os.Remove(running + "-" + list)
				for _, l := range []string{"lint", "test", "visual"} {
					if _, err := os.Stat(running + "-" + l); err == nil {
						siblingRunning = true
					}
				}
			}
		}
	}
	switch {
	case failed != 0 || anyBlocked:
		if lastLog != "" {
			record("end", "-outcome", "blocked", "-cause", "test-failure", "-cause-detail", lastLog)
		} else {
			record("end", "-outcome", "blocked", "-cause", "test-failure")
		}
	case siblingRunning:
		// A sibling list still runs: it ends the row.
	default:
		// The store refuses a completed inline row closing sooner than its
		// inline window as an unmeasured begin-and-end pair.
		if blockedMark != "" {
			sleep := env.Sleep
			if sleep == nil {
				sleep = time.Sleep
			}
			sleep(3100*time.Millisecond - time.Since(beganAt))
		}
		record("end", "-outcome", "completed")
	}
	return failed
}

// verifyKeyOK: key folds, by vgFixSuffix, to `verify` or `verify-<s>`, <s>
// wt's basename or its repository's name (the directory holding its git
// common dir); a git failure admits only the basename. Bare `verify` is
// refused when change's state record, read from canon, holds more than one
// worktree; change "" skips that read.
func verifyKeyOK(env core.Env, wt, key, change, canon string) bool {
	g := vgFixSuffix.ReplaceAllString(key, "verify$2")
	if g == "verify" {
		worktrees, _ := rvlKickoffBases(env, change, canon)
		return len(worktrees) <= 1
	}
	if g == "verify-"+filepath.Base(wt) {
		return true
	}
	out, ok := core.Capture(core.EnvGit(env)("-C", wt, "rev-parse", "--path-format=absolute", "--git-common-dir"))
	return ok && g == "verify-"+filepath.Base(filepath.Dir(out))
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

var rvlFailLine = regexp.MustCompile(`(?m)^\s*--- FAIL: (\S+)`)

// rvlFailingTests is every Go test a command's output names as failed, in
// order, each once.
func rvlFailingTests(out []byte) []string {
	var names []string
	for _, m := range rvlFailLine.FindAllSubmatch(out, -1) {
		if n := string(m[1]); !slices.Contains(names, n) {
			names = append(names, n)
		}
	}
	return names
}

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
			r.rc = core.ExitCode(cmd.Run())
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

// rvlGreen reports whether list's `flow-<list>-green` stamp in wt names the
// worktree's current HEAD on a clean tree.
func rvlGreen(env core.Env, wt, list string) bool {
	git := func(args ...string) (string, bool) {
		return core.Capture(core.EnvGit(env)(append([]string{"-C", wt}, args...)...))
	}
	h, ok := git("rev-parse", "-q", "--verify", "HEAD")
	if !ok || h == "" {
		return false
	}
	if st, ok := git("status", "--porcelain", "--untracked-files=all"); !ok || st != "" {
		return false
	}
	g, ok := git("rev-parse", "--path-format=absolute", "--git-path", "flow-"+list+"-green")
	if !ok || g == "" {
		return false
	}
	b, _ := os.ReadFile(g)
	return strings.TrimSpace(string(b)) == h
}
