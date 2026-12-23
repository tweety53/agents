package visual

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/tweety53/agents/stats/internal/guard/core"
	"github.com/tweety53/agents/stats/internal/guard/gitops"
)

// flow-guard visual-verdict — whether a visual verifier passed the committed
// state of every worktree of the change it covers. It only reads: the verdict
// is the verifiers' reports, so no caller can record a PASS of its own.
//
// Usage:
//
//	flow-guard visual-verdict [-change <name>] <worktree> [check]
//
// <worktree> is the change's canonical worktree; without -change the change is
// the one its flow/<name> branch names, any other branch a usage error. When
// its project declares no `## visual verification` section, it alone is
// covered, always. Otherwise
// every worktree of the `flow state` record for <change>, or <worktree>
// alone when there is no record, is covered when its diff from its base touches the
// canonical `ui paths` (a sibling's paths as `<its repository name>/<path>`)
// or that cannot be answered: an unanswered question is never a pass.
//
// The reports are <worktree>/.flow/changes/<change>/
// verify-report-visual-verify-<k>.md, or -<k>-<batch>of<n>.md for a round
// split in n batches. Each names, under `## Verdict`, `- status: PASS|FAIL|INCOMPLETE`, one `- head: <sha>` per
// worktree it verified, and `- clears: <key>` per earlier report it settles.
// A covered worktree passes when
//   - every report not PASS is cleared by one of a later round, so none stands
//     in the highest <k>, and a PASS on part of the work hides no FAIL;
//   - every round has all its batches;
//   - each report of the highest <k> names a head from which the worktree's HEAD differs in no
//     `ui paths` file.
//
// Exit codes:
//
//	0  every covered worktree passes, or none is covered
//	1  the reports are MISSING or UNREADABLE, one not PASS is uncleared, a round
//	   lacks a batch, or the latest is STALE for a covered worktree
//	2  usage error, git error, or a `flow state` record that cannot be read
func init() { core.Registry["visual-verdict"] = visualVerdict }

var (
	vvReportName = regexp.MustCompile(`^verify-report-(visual-verify-(\d+)(?:-(.+))?)\.md$`)
	vvBatch      = regexp.MustCompile(`^(?:.*\D)?(\d+)of(\d+)$`)
	vvStatus     = regexp.MustCompile(`(?m)^- status:[ \t]*(\S+)[ \t]*$`)
	vvHead       = regexp.MustCompile(`(?m)^- head:[ \t]*([0-9a-f]{40})[ \t]*$`)
	vvClears     = regexp.MustCompile(`(?m)^- clears:[ \t]*(\S+)[ \t]*$`)
)

// verifierReport is one report: its key's round and batch (1 of 1 when the key
// has no suffix, 0 of 0 when its suffix names no batch), and its `## Verdict`.
type verifierReport struct {
	name, key        string
	round, batch, of int
	status           string
	heads, clears    []string
}

func visualVerdict(args []string, env core.Env, stdout, stderr io.Writer) int {
	usage := func(why string) int {
		core.Reason(env, "usage")
		fmt.Fprintf(stderr, "usage: flow-guard visual-verdict [-change <name>] <worktree> [check]%s\n", why)
		return 2
	}
	change := ""
	if len(args) > 0 && args[0] == "-change" {
		if len(args) < 2 || !core.PlainChangeName(args[1]) {
			return usage(" — -change needs a change name")
		}
		change, args = args[1], args[2:]
	}
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return usage("")
	}
	if len(args) > 2 || len(args) == 2 && args[1] != "check" {
		return usage(" — the verdict is read from the visual verifier's reports, never recorded by hand")
	}
	wt := core.CleanAbs(env, args[0])
	if change == "" {
		branch, _ := core.Trimmed(core.Git(env, 0)("-C", wt, "symbolic-ref", "--quiet", "--short", "HEAD"))
		name, ok := core.TrimChangeBranch(branch)
		if !ok || !core.PlainChangeName(name) {
			return usage(fmt.Sprintf(" — %s is not on a flow/<name> branch, so -change is needed", wt))
		}
		change = name
	}
	changeRoot := core.ChangeRoot(wt, change)

	covered, err := verdictWorktrees(env, change, wt, stdout)
	if err != nil {
		core.Reason(env, "flow-state-get-failed")
		fmt.Fprintf(stderr, "visual-verdict: cannot read the worktrees of %s: %v — make `flow state get` answer, then re-run\n", change, err)
		return 2
	}
	if len(covered) == 0 {
		fmt.Fprintf(stdout, "VISUAL-VERDICT: PASS — no change worktree's diff touches `ui paths`\n")
		return 0
	}
	heads := make([]string, len(covered))
	for i, w := range covered {
		out, ok := core.GitOut(env, "-C", w, "rev-parse", "HEAD")
		if !ok {
			core.Reason(env, "git-failed")
			fmt.Fprintf(stderr, "visual-verdict: cannot resolve HEAD in %s — a change worktree that is gone or not a git worktree; restore it, or drop it from the change's `flow state` worktrees record, then re-run\n", w)
			return 2
		}
		heads[i] = strings.TrimSpace(out)
	}

	reports, err := verifierReports(changeRoot)
	if err != nil {
		core.Reason(env, "verdict-unreadable")
		fmt.Fprintf(stderr, "VISUAL-VERDICT: UNREADABLE — %v\n", err)
		return 1
	}
	if len(reports) == 0 {
		core.Reason(env, "verdict-missing")
		fmt.Fprintf(stderr, "VISUAL-VERDICT: MISSING — no visual verifier report in %s\n", changeRoot)
		return 1
	}
	latest := 0
	rounds := map[int][]verifierReport{}
	batches := map[[2]int]bool{}  // the round and batch of each report
	clearedIn := map[string]int{} // key -> the last round that clears it
	for _, r := range reports {
		latest = max(latest, r.round)
		rounds[r.round] = append(rounds[r.round], r)
		batches[[2]int{r.round, r.batch}] = true
		for _, key := range r.clears {
			clearedIn[key] = max(clearedIn[key], r.round)
		}
	}
	rc := 0
	refuse := func(reason, format string, a ...any) {
		if rc == 0 {
			core.Reason(env, reason)
		}
		rc = 1
		fmt.Fprintf(stderr, "VISUAL-VERDICT: "+format+"\n", a...)
	}
	for _, r := range reports {
		if r.status != "PASS" && clearedIn[r.key] <= r.round {
			refuse("visual-fail", "%s — %s, cleared by no later report", cmp.Or(r.status, "NO STATUS"), r.name)
		}
	}
	for _, r := range reports {
		// An uncounted batch of an earlier round predates `of<n>` keys.
		if r.of == 0 && r.round < latest {
			continue
		}
		whole := r.of == len(rounds[r.round])
		for b := 1; whole && b <= r.of; b++ {
			whole = batches[[2]int{r.round, b}]
		}
		if !whole {
			refuse("verdict-missing", "INCOMPLETE ROUND — %s: round %d must hold one visual-verify-<k> report, or visual-verify-<k>-<batch>of<n> for all n; run a missing batch under its own key", r.name, r.round)
		}
	}
	if rc != 0 {
		return rc
	}
	round := rounds[latest]
	for i, w := range covered {
		stale := slices.IndexFunc(round, func(r verifierReport) bool {
			return !slices.ContainsFunc(r.heads, func(h string) bool {
				return h == heads[i] || rvlUIDiff(env, wt, w, h) == 1
			})
		})
		if stale >= 0 {
			refuse("verdict-stale", "STALE — %s names no `- head:` matching the `ui paths` of %s at HEAD %s", round[stale].name, w, heads[i])
			continue
		}
		fmt.Fprintf(stdout, "VISUAL-VERDICT: PASS %s %s\n", heads[i], w)
	}
	return rc
}

// verifierReports is every visual verifier report in dir. One whose name gives
// no round is an error: skipping it could hide a FAIL.
func verifierReports(dir string) ([]verifierReport, error) {
	entries, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	var reports []verifierReport
	for _, e := range entries {
		name := e.Name()
		if !strings.HasPrefix(name, "verify-report-") {
			continue
		}
		m := vvReportName.FindStringSubmatch(name)
		if m == nil {
			return nil, fmt.Errorf("%s names no round: want verify-report-visual-verify-<k>.md", filepath.Join(dir, name))
		}
		r := verifierReport{name: name, key: m[1], batch: 1, of: 1}
		if r.round, err = strconv.Atoi(m[2]); err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		if m[3] != "" {
			r.batch, r.of = 0, 0
			if b := vvBatch.FindStringSubmatch(m[3]); b != nil {
				// An overflow leaves a batch no round holds.
				r.batch, _ = strconv.Atoi(b[1])
				r.of, _ = strconv.Atoi(b[2])
			}
		}
		raw, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return nil, err
		}
		_, verdict, _ := strings.Cut("\n"+string(raw), "\n## Verdict")
		verdict, _, _ = strings.Cut(verdict, "\n## ")
		if m := vvStatus.FindStringSubmatch(verdict); m != nil {
			r.status = m[1]
		}
		for _, m := range vvHead.FindAllStringSubmatch(verdict, -1) {
			r.heads = append(r.heads, m[1])
		}
		for _, m := range vvClears.FindAllStringSubmatch(verdict, -1) {
			r.clears = append(r.clears, m[1])
		}
		reports = append(reports, r)
	}
	return reports, nil
}

// verdictWorktrees is the worktrees the verdict covers (see the usage
// comment): canon alone when its project declares no visual section.
func verdictWorktrees(env core.Env, change, canon string, stdout io.Writer) ([]string, error) {
	var probe bytes.Buffer
	none := func() ([]string, error) { return nil, nil }
	if visualTrigger(core.QuietReasons(env), canon, none, io.Discard, &probe) == 2 && strings.Contains(probe.String(), vtNotConfigured) {
		return []string{canon}, nil
	}
	worktrees, bases, err := recordedBases(env, change, canon)
	if err != nil {
		return nil, err
	}
	var out []string
	if mb := ownBase(env, canon, bases, stdout); rvlUIDiff(env, canon, canon, mb) != 1 {
		out = append(out, canon)
	}
	rc := canon
	if r, err := filepath.EvalSymlinks(canon); err == nil {
		rc = r
	}
	for _, s := range worktrees {
		rs := s
		if r, err := filepath.EvalSymlinks(s); err == nil {
			rs = r
		}
		if s != canon && rs != rc && rvlUIDiff(env, canon, s, bases[s]) != 1 {
			out = append(out, s)
		}
	}
	return out, nil
}

// recordedBases is the worktrees map of `flow state get -C <canon> <change>`:
// each worktree's absolute path, in record order, and the commit
// `flow.kickoff` branched it from, also keyed by the worktree's
// symlink-resolved path. Both are empty with no record; any other failure to
// read it is an error.
func recordedBases(env core.Env, change, canon string) (worktrees []string, bases map[string]string, err error) {
	bases = map[string]string{}
	out, errOut, rc := core.Flow(env, false, "state", "get", "-C", canon, change)
	if rc == 1 && bytes.Contains(errOut, []byte("no state recorded")) {
		return nil, bases, nil
	}
	if rc != 0 {
		return nil, nil, fmt.Errorf("flow state get exited %d: %s", rc, bytes.TrimSpace(errOut))
	}
	st := core.ParseState(string(out))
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
	return worktrees, bases, nil
}

// ownBase is wt's base: its kickoff base in bases (keyed by its
// symlink-resolved path), else the merge base of HEAD and its remote base
// branch ("" when there is none), printed as `- kickoff base: not recorded …` on stdout.
func ownBase(env core.Env, wt string, bases map[string]string, stdout io.Writer) string {
	r := wt
	if e, err := filepath.EvalSymlinks(wt); err == nil {
		r = e
	}
	if mb := bases[r]; mb != "" {
		return mb
	}
	if mb := bases[wt]; mb != "" {
		return mb
	}
	var base bytes.Buffer
	if core.Registry["resolve-base-branch"]([]string{wt}, core.QuietReasons(env), &base, io.Discard) != 0 {
		return ""
	}
	ref := gitops.ResolveRemoteBase(env, wt, strings.TrimSpace(base.String()))
	fmt.Fprintf(stdout, "- kickoff base: not recorded for %s — selecting from merge-base HEAD %s\n", wt, ref)
	mb, _ := core.GitOut(env, "-C", wt, "merge-base", "HEAD", ref)
	return strings.TrimSpace(mb)
}
