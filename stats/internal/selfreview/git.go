// Package selfreview assembles the self-review context bundle from the store and
// the change's worktree. The change directory is gitignored, so its files are read
// from the worktree the caller names; no caller path resolves against the working
// directory, and section labels carry no worktree path.
package selfreview

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/tweety53/agents/stats/internal/records"
)

// changeBranchPrefix names a /flow change's branch, flow/<name>: its
// recorded base (branch.<branch>.flowBase) bounds the finish range, and a
// peer's branch of that name carries its share of a cross-repo change.
const changeBranchPrefix = "flow/"

// liveDir is the change directories' parent in the repository — the label
// root of every file the bundle serves from the change.
const liveDir = ".flow/changes"

// Runner is the git access the assembler needs. Every call is
// `git -C <repo> <args...>`; output is the command's stdout, an error its
// non-zero exit.
type Runner interface {
	Output(repo string, args ...string) ([]byte, error)
}

// DefaultGitBound bounds one git invocation, so a hung repository cannot outlive the
// request; an ExecRunner with a zero Bound applies it. BundleBudget bounds a bundle's
// calls together. Exported for the api package's budget test.
const DefaultGitBound = 10 * time.Second

// waitAfterKill bounds how long Wait may stay blocked on pipes a killed
// git's descendants still hold: without it, a textconv filter or credential
// helper that ignores the signal defeats the bound entirely.
const waitAfterKill = 5 * time.Second

// BundleBudget bounds every git call of one bundle together: many serial calls under
// DefaultGitBound alone could outrun the server's writeTimeout and get an empty reply.
// Once spent, remaining sources are reported skipped. BundleBudget plus
// DefaultGitBound must sit inside writeTimeout (the api package's budget test).
const BundleBudget = 15 * time.Second

// ExecRunner runs the real git binary. A zero Bound means DefaultGitBound.
// A non-zero Deadline caps every call: a call starting past it fails
// without running git, and a call running into it is killed there.
type ExecRunner struct {
	Bound    time.Duration
	Deadline time.Time
}

// Output runs git in repo and returns its stdout. The command is bound —
// the daemon serves local repositories, where git either answers in well
// under a second or is not going to answer at all — and its wait is
// itself bounded past the kill, so no pipe-holding descendant can hang the
// call past the bound.
func (r ExecRunner) Output(repo string, args ...string) ([]byte, error) {
	bound := r.Bound
	if bound == 0 {
		bound = DefaultGitBound
	}
	if !r.Deadline.IsZero() {
		left := time.Until(r.Deadline)
		if left <= 0 {
			return nil, fmt.Errorf("git %s: the bundle's git budget is spent", strings.Join(args, " "))
		}
		bound = min(bound, left)
	}
	ctx, cancel := context.WithTimeout(context.Background(), bound)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", repo}, args...)...)
	cmd.WaitDelay = waitAfterKill
	return cmd.Output()
}

// baseRef is the remote-tracking ref a branch lands on: origin/<the base
// recorded as branch.<branch>.flowBase>, as flow-guard resolve-base-branch reads
// it, else what origin/HEAD points at; "" when neither resolves.
func baseRef(g Runner, repo, branch string) string {
	if rec := trimmedOutput(g.Output(repo, "config", "--get", "branch."+branch+".flowBase")); rec != "" {
		return "origin/" + rec
	}
	return trimmedOutput(g.Output(repo, "symbolic-ref", "--quiet", "--short", "refs/remotes/origin/HEAD"))
}

// unreadableRepos names every supplied repository git cannot read at all —
// the environmental failure class that must never wear the same
// "skipped (absent)" wording a change with no directory on disk wears.
func unreadableRepos(g Runner, repos []string) []string {
	var broken []string
	for _, repo := range repos {
		if _, err := g.Output(repo, "rev-parse", "--git-dir"); err != nil {
			broken = append(broken, repo)
		}
	}
	return broken
}

// firstReadableRepo returns the first supplied repository git can read at
// all — for a change with no directory on disk, the checkout the caller
// resolved, and the only repository the change-branch fallback reads.
func firstReadableRepo(g Runner, repos []string) string {
	for _, repo := range repos {
		if _, err := g.Output(repo, "rev-parse", "--git-dir"); err == nil {
			return repo
		}
	}
	return ""
}

// changeBranchLog renders the change branch's own commits against its base
// (branch.<change>.flowLandBase, else baseRef): the git-log source for a change with
// no change directory. An unresolved base or branch yields "": never fatal.
func changeBranchLog(g Runner, repo, change string) string {
	base := trimmedOutput(g.Output(repo, "config", "--get", "branch."+change+".flowLandBase"))
	if base == "" {
		base = baseRef(g, repo, change)
	}
	if base == "" {
		return ""
	}
	return dropPNGStatLines(trimmedOutput(g.Output(repo, "log", "--stat", base+".."+change)))
}

// requestsLog renders a /flow-interactive session's requests in n order, each a
// heading then, if landed or handed off, its base..commit commits, then any dispatch
// commits outside that range, read from repo or the first sibling holding them.
// Each commit prints once; a later request names the one that listed it. An
// unreadable range contributes its heading alone.
func requestsLog(g Runner, repo string, requests []records.Request, dispatches []records.Dispatch, siblings ...string) string {
	sorted := slices.Clone(requests)
	slices.SortFunc(sorted, func(a, b records.Request) int { return a.N - b.N })
	printedUnder := map[string]int{}
	var b strings.Builder
	for _, r := range sorted {
		title := r.Title
		if title == "" {
			title = "(untitled)"
		}
		fmt.Fprintf(&b, "### Request %d: %s — %s\n\n", r.N, title, r.State)
		show := func(repo, sha, from string) {
			if m, ok := printedUnder[sha]; ok {
				if m != r.N {
					fmt.Fprintf(&b, "commit %s — listed under Request %d\n\n", sha[:min(12, len(sha))], m)
				}
				return
			}
			printedUnder[sha] = r.N
			if log := dropPNGStatLines(trimmedOutput(g.Output(repo, "log", "-1", "--stat", sha))); log != "" {
				b.WriteString(from + log + "\n\n")
			}
		}
		if (r.Outcome == "landed" || r.Outcome == "handed-off") && r.BaseSHA != "" && r.CommitSHA != "" {
			for _, sha := range strings.Fields(trimmedOutput(g.Output(repo, "log", "--format=%H", r.BaseSHA+".."+r.CommitSHA))) {
				show(repo, sha, "")
			}
		}
		for _, d := range dispatches {
			if d.Request == nil || *d.Request != r.N || d.CommitSHA == "" {
				continue
			}
			if m, ok := printedUnder[d.CommitSHA]; ok && m == r.N {
				continue
			}
			for i, in := range append([]string{repo}, siblings...) {
				if _, err := g.Output(in, "cat-file", "-e", d.CommitSHA+"^{commit}"); err != nil {
					continue
				}
				from := ""
				if i > 0 {
					from = "repository " + filepath.Base(in) + "\n"
				}
				show(in, d.CommitSHA, from)
				break
			}
		}
	}
	return strings.TrimSpace(b.String())
}

// finishLog renders the change's finish-run commits in repo, the worktree on
// flow/<name>: the first-parent `git log --stat` of merge-base..HEAD
// against the branch's base (baseRef). After a land HEAD equals the base, so
// the branch's recorded flowLandBase, when set, is the lower bound instead.
// No base, or nothing above it, is "".
func finishLog(g Runner, repo, name string) string {
	branch := changeBranchPrefix + name
	base := baseRef(g, repo, branch)
	if base == "" {
		return ""
	}
	mb := trimmedOutput(g.Output(repo, "config", "--get", "branch."+branch+".flowLandBase"))
	if mb == "" {
		mb = trimmedOutput(g.Output(repo, "merge-base", "HEAD", base))
	}
	if mb == "" {
		return ""
	}
	return dropPNGStatLines(trimmedOutput(g.Output(repo, "log", "--first-parent", "--stat", mb+"..HEAD")))
}

// changeFile reads file of change name from repo's working tree on disk —
// .flow/changes/<name>/<file>.
// ok false when absent.
func changeFile(repo, name, file string) ([]byte, bool) {
	b, err := os.ReadFile(filepath.Join(repo, liveDir, name, file))
	return b, err == nil
}

// changeRepo returns the first supplied repository whose working tree holds
// change name's directory, "" when none does.
func changeRepo(repos []string, name string) string {
	for _, repo := range repos {
		if fi, err := os.Stat(filepath.Join(repo, liveDir, name)); err == nil && fi.IsDir() {
			return repo
		}
	}
	return ""
}

// pngStatLine matches a `git log --stat` file line whose path ends `.png`.
var pngStatLine = regexp.MustCompile(`^ \S.*\.png\s+\|`)

// dropPNGStatLines drops every `git log --stat` line naming a `*.png` path:
// screenshot churn the reasoning pass cannot read.
func dropPNGStatLines(s string) string {
	var b strings.Builder
	for l := range strings.Lines(s) {
		if !pngStatLine.MatchString(l) {
			b.WriteString(l)
		}
	}
	return b.String()
}

// elideMatrixRows drops every table row between a heading naming a matrix
// (its text holds `matrix`, any case, at any level) and the next heading,
// leaving one `_(<n> matrix rows elided)_` line per run. A line inside a ```
// fence is never a heading or a row.
func elideMatrixRows(md string) string {
	var b strings.Builder
	inMatrix, inFence, run := false, false, 0
	flush := func() {
		if run > 0 {
			fmt.Fprintf(&b, "_(%d matrix rows elided)_\n", run)
			run = 0
		}
	}
	for l := range strings.Lines(md) {
		if strings.HasPrefix(strings.TrimSpace(l), "```") {
			inFence = !inFence
			flush()
		} else if inFence {
			flush()
		} else if strings.HasPrefix(l, "#") {
			flush()
			inMatrix = strings.Contains(strings.ToLower(l), "matrix")
		} else if inMatrix && strings.HasPrefix(strings.TrimSpace(l), "|") {
			run++
			continue
		} else {
			flush()
		}
		b.WriteString(l)
	}
	flush()
	return b.String()
}

// measurementHeading names a verification record's raw measurement section by its
// heading's first word (bands, seams, ink), which no review angle reads. A heading
// naming one later, such as `### Sweeps (rows, ink)`, is a verdict section.
var measurementHeading = regexp.MustCompile(`(?i)^#+\s+(bands|seams|ink)\b`)

// elideMeasurementSections replaces each measurementHeading section, down to the next
// heading of its level or higher, with one `_(<n> lines elided: <heading> — in
// <label>)_` line. A line inside a ``` fence is never a heading.
func elideMeasurementSections(md, label string) string {
	var b strings.Builder
	inFence, level, n, heading := false, 0, 0, ""
	flush := func() {
		if level > 0 {
			fmt.Fprintf(&b, "_(%d lines elided: %s — in %s)_\n\n", n, heading, label)
		}
		level, n = 0, 0
	}
	for l := range strings.Lines(md) {
		if strings.HasPrefix(strings.TrimSpace(l), "```") {
			inFence = !inFence
		}
		if !inFence && strings.HasPrefix(l, "#") {
			depth := len(l) - len(strings.TrimLeft(l, "#"))
			if level > 0 && depth <= level {
				flush()
			}
			if level == 0 && measurementHeading.MatchString(l) {
				level, heading = depth, strings.TrimSpace(strings.TrimLeft(l, "# "))
			}
		}
		if level > 0 {
			n++
			continue
		}
		b.WriteString(l)
	}
	flush()
	return b.String()
}

func trimmedOutput(b []byte, err error) string {
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// changeFiles are the change directory's files the bundle serves, in
// order. visual-verification.md is the visual verifier's record, and
// live-verification.md the live check's before/after figures; a change with
// neither reports each skipped like any absent source.
var changeFiles = []string{"tasks.md", "narrative.md", "visual-verification.md", "live-verification.md"}

// Bundle assembles the self-review context bundle for change as one Markdown document.
// A source is skipped when absent: ledger and panel need run rows, change files the
// first of repos holding the change directory. panelRan with no dispatch rows is
// reported as records loss; an unreadable repository and a non-empty build get notes.
// requests, when any, replace the git-log source; an invalid change name is the one error.
func Bundle(change string, run records.Run, panelRan bool, build, transcripts string, repos []string, requests []records.Request, g Runner, siblings ...string) (string, error) {
	if !records.ValidChangeName(change) {
		return "", fmt.Errorf("change name %q is not a plain change name — it must start with a letter or digit and contain only letters, digits, '.', '_' and '-'", change)
	}

	type source struct {
		label   string
		content string
		found   bool
	}

	var sources []source
	add := func(label, content string, found bool) {
		sources = append(sources, source{label: label, content: content, found: found})
	}

	// The change-directory sources all come from one worktree: the first
	// supplied one holding the directory on disk. None skips all of them
	// together — the store renders still stand. A repository git cannot read
	// at all is named in a note rather than folded into "absent".
	var notes []string
	if build != "" {
		notes = append(notes, "note: served by flowd "+build+" — a source reported skipped that the tree holds means this daemon predates it, not that it is absent")
	}
	// The records-source loss note leads the notes after the build: a panel whose stage
	// completed while the store holds no dispatch rows lost them, and every "skipped
	// (absent)" line below would otherwise read as the panel never having run.
	if panelRan && len(run.Dispatches) == 0 {
		notes = append(notes, "note: RECORDS LOSS — a flow.review stage run completed for "+change+", but the store holds no dispatch rows for it: the run's dispatch and finding records never reached this store, most plausibly written to a per-workspace database later removed at cleanup. The ledger and panel sources below are absent or degraded for that reason, not because no panel ran.")
	}
	repo := changeRepo(repos, change)
	if repo == "" {
		for _, broken := range unreadableRepos(g, repos) {
			notes = append(notes, "note: repository "+broken+" could not be read — its sources are reported skipped for that reason, not because the change has no directory")
		}
	}

	// The store renders: the ledger needs dispatch rows (RenderKind's own
	// rule); the panel needs any row of the run at all, so an unknown
	// change's empty run never renders a findings-total: 0 record nobody
	// wrote. records.Run.HasRows is the one home of that row set.
	ledger, ledgerOK := records.RenderKind("ledger", run)
	add("dispatch ledger", ledger, ledgerOK)
	panel, _ := records.RenderKind("panel", run)
	add("review panel", panel, run.HasRows())
	toolErrors, ok := records.RenderToolErrors(run)
	add("failed tool calls per dispatch", toolErrors, ok)
	toOpen, ok := renderTranscriptsToOpen(run, transcripts)
	add(transcriptsLabel, toOpen, ok)

	for _, file := range changeFiles {
		label := liveDir + "/" + change + "/" + file
		var content []byte
		ok := false
		if repo != "" {
			content, ok = changeFile(repo, change, file)
		}
		text := string(content)
		if file == "visual-verification.md" {
			text = elideMeasurementSections(elideMatrixRows(text), label)
		}
		add(label, text, ok)
	}

	gitLog := ""
	if len(requests) > 0 {
		if mainRepo := firstReadableRepo(g, repos); mainRepo != "" {
			gitLog = requestsLog(g, mainRepo, requests, run.Dispatches, siblings...)
		}
	} else if repo != "" {
		gitLog = strings.TrimSpace(finishLog(g, repo, change))
	} else if mainRepo := firstReadableRepo(g, repos); mainRepo != "" {
		gitLog = changeBranchLog(g, mainRepo, change)
	}
	add("git log --stat", gitLog, gitLog != "")

	var found, skipped []string
	for _, s := range sources {
		if s.found {
			found = append(found, s.label)
		} else {
			skipped = append(skipped, s.label)
		}
	}

	var b strings.Builder
	fmt.Fprintf(&b, "# Self-review context bundle for %s\n\n", change)
	fmt.Fprintf(&b, "found: %d of %d sources; skipped: %d of %d sources\n",
		len(found), len(sources), len(skipped), len(sources))
	for _, note := range notes {
		b.WriteString(note)
		b.WriteString("\n")
	}
	for _, label := range skipped {
		fmt.Fprintf(&b, "skipped: %s (absent)\n", label)
	}
	b.WriteString("\n")
	for _, s := range sources {
		if !s.found {
			continue
		}
		fmt.Fprintf(&b, "## %s\n\n%s\n", s.label, strings.TrimRight(s.content, "\n"))
	}
	return b.String(), nil
}
