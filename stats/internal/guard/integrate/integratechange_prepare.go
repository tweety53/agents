package integrate

import (
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/tweety53/agents/stats/internal/guard/core"
	"github.com/tweety53/agents/stats/internal/guard/gitops"
	"github.com/tweety53/agents/stats/internal/guard/land"
	"github.com/tweety53/agents/stats/internal/harvest"
	"github.com/tweety53/agents/stats/internal/records"
)

// switchBack returns a clean checkout on another branch to its default branch,
// never from a detached HEAD (its commits sit on no branch) or from the
// change's recorded base, which run 2 refreshes. A refused switch changes
// nothing and leaves the drift for STOP: main-checkout.
func (c *ic) switchBack(m string) {
	b, ok := c.gitQuiet("-C", m, "branch", "--show-current")
	if !ok || b == "" {
		return
	}
	d, ok := c.gitQuiet("-C", m, "symbolic-ref", "--quiet", "--short", "refs/remotes/origin/HEAD")
	if !ok {
		return
	}
	d = strings.TrimPrefix(d, "origin/")
	if c.onRecordedBase(b) {
		return
	}
	sha, _ := c.git("-C", m, "rev-parse", "--short", "HEAD")
	// git overwrites an ignored file the target tracks without asking.
	deleted, _ := c.git("-C", m, "diff", "--name-only", "--no-renames", "--diff-filter=D", d, "HEAD")
	for _, p := range core.ReadLines(deleted) {
		if _, err := os.Lstat(m + "/" + p); err == nil {
			c.say("DRIFT-SWITCH-REFUSED: " + m + " — " + p + " exists on disk and " + d + " tracks it; left on " + b)
			return
		}
	}
	if c.gitPass("-C", m, "switch", "-q", d) {
		n, _ := c.git("-C", m, "rev-list", "--count", d+".."+b)
		c.say(fmt.Sprintf("DRIFT-SWITCHED: %s — %s -> %s, %s kept at %s (%s commits ahead of %s)", m, b, d, b, sha, n, d))
	} else {
		c.say("DRIFT-SWITCH-REFUSED: " + m + " — git switch " + d + " failed; left on " + b)
	}
}

// drift reads main checkout m's drift and prints its lines; one it cannot
// read prints its cause to stderr.
func (c *ic) drift(m string) (Drift, error) {
	d, err := MainCheckoutDrift(c.env, m)
	if err != nil {
		fmt.Fprintln(c.stderr, "check-main-checkout-drift: "+err.Error())
		return d, err
	}
	d.Print(c.stdout)
	return d, nil
}

// onRecordedBase: branch b is the base the change records
// (branch.flow/<name>.flowBase) in any of its main checkouts.
func (c *ic) onRecordedBase(b string) bool {
	for _, k := range c.mains {
		if base, ok := c.gitQuiet("-C", k, "config", "--get", "branch."+core.ChangeBranch(c.name)+".flowBase"); ok && base == b {
			return true
		}
	}
	return false
}

func (c *ic) prepare() error {
	if err := c.loadSet(); err != nil {
		return err
	}
	if len(c.wt) == 0 {
		return c.stopAs("worktree-set-empty", "preflight", "the resolved worktree set is empty — report it and ask the operator")
	}

	// A main checkout holds no staged or dirty work — everything is done in
	// worktrees — so anything but a clean checkout on its default branch, or on
	// the base the change records (run 2 refreshes it), stops.
	dirty := false
	for _, m := range c.mains {
		d, err := c.drift(m)
		if err == nil && d.OffBranch() && !d.Dirty() {
			c.switchBack(m)
			d, err = c.drift(m)
		}
		if err != nil || !d.Clean() {
			b, _ := c.gitQuiet("-C", m, "branch", "--show-current")
			onBase := err == nil && !d.Dirty() && b != "" && c.onRecordedBase(b)
			dirty = dirty || !onBase
		}
	}
	if dirty {
		return c.stopAs("main-checkout-dirty", "main-checkout", "a main checkout holds staged or dirty work, or is off its default branch — report the lines above; the operator cleans it, then re-run prepare")
	}

	run1 := false
	ahead := make([]bool, len(c.wt)) // each RUN1 worktree
	for i := range c.wt {
		if !core.IsDir(c.wt[i]) {
			return c.stopAs("worktree-missing", "preflight", c.wt[i]+" is not on disk — report it and ask the operator")
		}
		if err := c.baseOf(i); err != nil {
			return err
		}
		c.bases[i] = c.base
		p, rc := gitops.FinishPreflight(core.QuietReasons(c.env), c.wt[i], "origin/"+c.base, c.mb[i], c.stderr)
		c.relay(p.Line)
		switch {
		case rc == 0 && p.Kind == "RUN1":
			run1 = true
			ahead[i] = true
		case rc == 0 && p.Kind == "RUN2":
		default:
			return c.stopAs("verdict-needs-operator", "preflight", "relay the verdict and its hand-verification procedure, then ask the operator")
		}
	}
	if !run1 {
		c.say("NEXT: run 2 — flow-guard integrate-change cleanup " + c.main + " " + c.name + " " + c.flags())
		return nil
	}

	c.markBegin("flow.land")
	if !c.findCanonical() {
		return c.stopAs("tasks-md-not-found", "preflight", "no worktree in the set holds "+c.name+"'s tasks.md — ask the operator")
	}
	// This prepare's own flow.land run supersedes a stopped earlier one; a stale
	// marker would make the next commit open a second run (c.canon is known only now).
	_ = os.Remove(c.landStoppedFile())

	c.endOpenDispatches()

	ask := false
	// The unfinished-work gate (land.Unfinished): one that cannot tell is
	// not OUTSTANDING but its own stop.
	for i := range c.wt {
		reasons, err := land.Unfinished(c.env, c.wt[i], c.name, c.canon)
		switch {
		case err != nil:
			return c.stop("no-verdict", fmt.Sprintf("the unfinished-work gate cannot tell for %s (%v) — report it and ask the operator", c.wt[i], err))
		case len(reasons) > 0:
			c.say("OUTSTANDING: " + c.wt[i] + " — " + strings.Join(reasons, "; "))
			ask = true
		}
	}
	if ask {
		return c.stop("unfinished-work", "finish the work each OUTSTANDING: line names, asking nothing, then re-run prepare")
	}
	for i := range c.wt {
		if !ahead[i] { // a RUN2 worktree, already landed: nothing to sync
			continue
		}
		if c.noOwnWork(i) { // HEAD is its merge base and the tree is clean: nothing to rebase or reshape
			c.say("CLEAN: " + c.wt[i] + " — no commits of its own, nothing to rebase")
			ahead[i] = false
			continue
		}
		if c.mb[i] != "-" {
			// Exit 1 only: any other failure (an unresolvable ref) is left to the later steps.
			if _, rc := c.out("/", "git", "-C", c.wt[i], "merge-base", "--is-ancestor", c.mb[i], "origin/"+c.bases[i]); rc == 1 {
				return c.stopAs("base-mismatch", "base", fmt.Sprintf("%s was cut from %s, which is not on origin/%s — if its real base is another branch, run git -C %s config branch.<branch>.flowBase <the real base>, then re-run prepare", c.wt[i], c.mb[i], c.bases[i], c.wt[i]))
			}
		}
		onto, rc := c.rebaseOntoBase(c.wt[i], c.bases[i])
		switch rc {
		case 0:
		case 1:
			return c.stop("sync-conflict", "resolve keeping both sides' intent, git add, git rebase --continue, run lint and test, re-run prepare")
		default:
			return c.stopAs("sync-failed", "sync", "git rebase origin/"+c.bases[i]+" did not start in "+c.wt[i]+" — report its output and ask the operator")
		}
		if onto == "" {
			c.rb[i], _ = c.git("-C", c.wt[i], "merge-base", "HEAD", "origin/"+c.bases[i])
			continue
		}
		c.rb[i] = onto
		if err := c.rebaseLint(c.wt[i], ""); err != nil {
			return err
		}
	}

	if c.prURLState != "" {
		c.say("PR: " + c.prURLState)
	}

	subjects := ""
	for i := range c.wt {
		f := c.reshapeFile(c.wt[i])
		os.Remove(f)
		if !ahead[i] { // landed: no base to reshape to, and nothing to commit
			continue
		}
		rb := c.reshapeBase(c.wt[i], c.rb[i])
		if err := os.WriteFile(f, []byte(rb+"\n"), 0o644); err != nil {
			fmt.Fprintf(c.stderr, "integrate-change: %v\n", err)
		}
		c.say("WORKTREE: " + c.wt[i] + " — base " + c.bases[i] + ", reshape base " + rb)
		sp := ".flow"
		c.gitPass("-C", c.wt[i], "diff", "--no-renames", "--stat", rb, "--", ".", ":(exclude)"+sp+"/changes/")
		others, _ := c.git("-C", c.wt[i], "ls-files", "--others", "--exclude-standard", "--", ".", ":(exclude)"+sp+"/changes/")
		for _, l := range core.ReadLines(others) {
			c.say(" new: " + l)
		}
		if len(c.implPaths(c.wt[i], rb)) > 0 {
			subjects += " " + c.wt[i] + "=<impl subject>"
		}
	}
	c.say("NEXT: flow-guard integrate-change commit " + c.main + " " + c.name + subjects + " " + c.flags())
	return nil
}

// endOpenDispatches ends every dispatch row of the change still open, one line
// per row: by its agent's report when it delivered one (the SubagentStop hook
// drops an end while the store is slow), else as aborted. A failure is printed
// and never stops the land.
func (c *ic) endOpenDispatches() {
	out, rc := c.flow(nil, "record", "dispatches", "-change", c.name, "-C", c.canon)
	var rows []records.Dispatch
	if rc != 0 || json.Unmarshal([]byte(out), &rows) != nil {
		c.say("DISPATCH-OPEN: unknown — the dispatch rows could not be listed")
		return
	}
	for _, r := range rows {
		if r.EndedAt != nil {
			continue
		}
		outcome, commit := "aborted", ""
		report := deliveredReport(r)
		if report != "" {
			outcome, commit = core.ReportEnd(report)
		}
		args := []string{"record", "dispatch", "end", "-C", c.canon, "-change", c.name, "-outcome", outcome, "-key", r.Key, "-session-token", r.SessionToken}
		if r.Request != nil {
			args = append(args, "-request", strconv.Itoa(*r.Request))
		}
		if report != "" {
			args = append(args, "-agent-id", r.AgentID)
		}
		if commit != "" {
			args = append(args, "-commit", commit)
		}
		if _, rc := c.flow(nil, args...); rc != 0 {
			c.say("DISPATCH-OPEN: " + r.Key + " — could not be ended")
			continue
		}
		c.say("DISPATCH-" + strings.ToUpper(outcome) + ": " + r.Key)
	}
}

// deliveredReport is the report row r's agent delivered under r's key, "" when
// its transcript is unreadable or holds none.
func deliveredReport(r records.Dispatch) string {
	root, err := harvest.DefaultTranscriptsRoot()
	if err != nil || r.AgentID == "" {
		return ""
	}
	// Any session's directory: a resumed session runs under a new id.
	path, found, err := harvest.AgentTranscriptPath(root, "", r.AgentID)
	if err != nil || !found {
		return ""
	}
	report, err := core.DeliveredReport(path, r.Key)
	if err != nil {
		return ""
	}
	return report
}

// noOwnWork: worktree i's HEAD is its recorded merge base and its tree is
// clean, so a rebase onto the base has nothing of its own to replay.
func (c *ic) noOwnWork(i int) bool {
	mb, ok := c.gitQuiet("-C", c.wt[i], "rev-parse", "--verify", c.mb[i]+"^{commit}")
	if !ok {
		return false
	}
	head, ok := c.gitQuiet("-C", c.wt[i], "rev-parse", "HEAD")
	if !ok || head != mb {
		return false
	}
	st, ok := c.gitQuiet("-C", c.wt[i], "status", "--porcelain", "--untracked-files=normal")
	return ok && st == ""
}
