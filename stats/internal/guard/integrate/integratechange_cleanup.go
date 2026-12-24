package integrate

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"strings"

	"github.com/tweety53/agents/stats/internal/guard/core"
	"github.com/tweety53/agents/stats/internal/guard/gitops"
)

var icWorkspaceID = regexp.MustCompile(`^[A-Za-z0-9_.-]*$`)

// workspaceCommands returns the `remove` and `orphans` commands of m's
// committed `workspace_isolation`, each "" when not declared. failed is that
// the settings cannot be read, printed as a failed removal: read as "none
// declared", they would leave the workspace behind unreported.
func workspaceCommands(env core.Env, m, prog string, stdout, stderr io.Writer) (remove, orphans string, failed bool) {
	env.Dir = "/" // the caller's own directory may be a removed worktree
	p, err := gitops.CommittedSettings(env, m, "workspace_isolation", prog, stderr)
	if err != nil {
		fmt.Fprintf(stdout, "WORKSPACE-REMOVE-FAILED: %s — %s\n", m, gitops.Flat(err.Error()))
		return "", "", true
	}
	w := p.WorkspaceIsolation
	if w == nil {
		return "", "", false
	}
	return strings.TrimSpace(string(w.Remove)), strings.TrimSpace(string(w.Orphans)), false
}

func icWithID(command, id string) string {
	command = strings.ReplaceAll(command, "<id_underscored>", strings.ReplaceAll(id, "-", "_"))
	return strings.ReplaceAll(command, "<id>", id)
}

// selfReviewCompleted asks flowd whether the change holds a completed
// flow.self-review stage run -- the self-review pass's land marker, in
// place of a committed report (KAN-1073). ok false when flowd cannot answer.
func (c *ic) selfReviewCompleted() (done, ok bool) {
	switch _, rc := c.flow(nil, "stage", "completed", "-C", c.main, "-stage", "flow.self-review", c.name); rc {
	case 0:
		return true, true
	case 1:
		return false, true
	default:
		return false, false
	}
}

// selfReviewPassRow: some attempt of the change's self-review pass, which the
// flow.self-review stage mark stands for, completed.
func (c *ic) selfReviewPassRow() (bool, error) {
	out, rc := c.flow(nil, "record", "dispatches", "-change", c.name, "-C", c.main)
	if rc != 0 {
		return false, c.die("self-review-state-unknown", "flowd cannot list the dispatches of %s — nothing was removed", c.name)
	}
	var rows []struct{ Kind, Outcome string }
	if json.Unmarshal([]byte(out), &rows) != nil {
		return false, nil
	}
	for _, r := range rows {
		if r.Kind == "self-review" && r.Outcome == "completed" {
			return true, nil
		}
	}
	return false, nil
}

func (c *ic) cleanup() error {
	rbase := map[int]string{}
	if err := c.loadSet(); err != nil {
		return err
	}
	done, ok := c.selfReviewCompleted()
	if !ok {
		return c.die("self-review-state-unknown", "flowd cannot say whether flow.self-review completed for %s — nothing was removed", c.name)
	}
	// The self-review pass is optional: a change whose pass never ran cleans
	// up; one whose flow.self-review stage completed must hold its pass row.
	if done {
		passed, err := c.selfReviewPassRow()
		if err != nil {
			return err
		}
		if !passed {
			return c.stopAs("self-review-pass-missing", "self-review-report", "flow.self-review completed for "+c.name+" with no completed self-review-"+c.name+"-pass dispatch row — run the self-review pass, then re-run cleanup; nothing was removed")
		}
	}
	if !done {
		// land began flow.self-review; a pass that never ran closes skipped so
		// the FINISHED change keeps no open stage run.
		c.markEnd("flow.self-review", "skipped", "self-review pass not run before cleanup")
	}
	c.markBegin("flow.cleanup")
	// The save keeps whichever of tasks.md, plan.md and self-review-context.md
	// the worktree holds in flowd before anything removes a worktree (each is
	// optional); a re-run past a removed canonical worktree already saved,
	// since remove-change-worktrees refuses one holding an unsaved file.
	if c.findCanonical() {
		out, rc := c.flow(nil, "change", "save", "-C", c.canon, c.name)
		if out != "" {
			fmt.Fprintln(c.stdout, out)
		}
		if rc != 0 {
			return c.stopAs("change-save-failed", "change-save", fmt.Sprintf("flow change save exit %d for %s — report its lines, restore each file it names, re-run cleanup; nothing was removed", rc, c.name))
		}
	}
	for i := range c.wt {
		if !core.IsDir(c.wt[i]) {
			continue
		}
		if err := c.baseOf(i); err != nil {
			return err
		}
		rbase[i] = c.base
	}
	// Task worktrees (`<name>-t<id>`) each hold their own workspace; their branches are read
	// before remove-change-worktrees deletes them, and their workspaces dropped after.
	tasks := map[string][]string{}
	for _, m := range c.mains {
		refs, _ := c.out(m, "git", "for-each-ref", "--format=%(refname:short)", "refs/heads/")
		tasks[m] = gitops.TaskBranches(refs, c.name)
	}
	for _, m := range c.mains {
		c.runIn(gitops.RemoveChangeWorktrees, m, c.name)
		if c.rc != 0 {
			return c.stopAs("worktree-removal-failed", "worktree-cleanup", fmt.Sprintf("remove-change-worktrees exit %d for %s — report its lines; every worktree it refused is left alone", c.rc, m))
		}
	}
	// The design server outlives the landed change otherwise.
	var stopped bytes.Buffer
	gitops.StopDesignProcesses(c.env, c.main, c.name, &stopped)
	c.relay(stopped.String())
	id := gitops.WorkspaceID(c.name)
	for _, m := range c.mains {
		remove, orphans, failed := workspaceCommands(c.env, m, c.prog, c.stdout, c.stderr)
		if failed {
			continue
		}
		removeWorkspace(c.env, m, remove, id, c.stdout, c.stderr)
		if remove == "" || id == "" {
			continue
		}
		for _, b := range tasks[m] {
			removeWorkspace(c.env, m, remove, gitops.WorkspaceID(b), c.stdout, c.stderr)
		}
		if orphans == "" {
			continue
		}
		out, rc := c.out(m, "bash", "-c", orphans)
		if rc != 0 {
			c.say(fmt.Sprintf("WORKSPACE-ORPHANS-FAILED: %s — exit %d", m, rc))
			continue
		}
		for _, o := range strings.Split(out, "\n") {
			if o == "" {
				continue
			}
			if !icWorkspaceID.MatchString(o) {
				c.say("WORKSPACE-ORPHAN-REMOVE-FAILED: " + o + " — refused, not an id")
				continue
			}
			if rc := bashIn(c.env, m, icWithID(remove, o), c.stdout, c.stderr); rc == 0 {
				c.say("WORKSPACE-ORPHAN-REMOVED: " + o)
			} else {
				c.say(fmt.Sprintf("WORKSPACE-ORPHAN-REMOVE-FAILED: %s — exit %d", o, rc))
			}
		}
	}
	keep := []string{}
	for _, w := range c.wt {
		if core.IsDir(w) {
			keep = append(keep, w)
		}
	}
	if !c.writeState("FINISHED", keep, "") {
		return c.stopAs("state-write-failed", "state", "the FINISHED write failed — report it")
	}
	if c.jiraKey != "" {
		c.say("JIRA: transition " + c.jiraKey + " to Done")
	}

	for _, m := range c.mains {
		base, _ := c.gitQuiet("-C", m, "symbolic-ref", "--short", "refs/remotes/origin/HEAD")
		base = strings.TrimPrefix(base, "origin/")
		// A main checkout on a --base change's base is refreshed onto it (KAN-911).
		cur, _ := c.gitQuiet("-C", m, "branch", "--show-current")
		hit := false
		for i, rb := range rbase {
			if c.repo[i] == m {
				hit = true
				if cur != "" && rb == cur {
					base = cur
				}
			}
		}
		// A re-run after the worktrees were removed has no rbase for m: fall back
		// to the checkout's own branch when origin carries it and it is not the
		// change's branch.
		if !hit && cur != "" && !core.IsChangeBranch(cur, c.name) {
			if _, ok := c.git("-C", m, "rev-parse", "--verify", "--quiet", "refs/remotes/origin/"+cur); ok {
				base = cur
			}
		}
		c.runIn(gitops.RefreshMainCheckout, m, base)
	}
	c.markEnd("flow.cleanup", "completed")
	c.say("NEXT: print the Finished handoff")
	return nil
}

// removeWorkspace runs m's remove command for workspace id, printing its
// verdict line, and returns whether it failed. With no command or no id it
// removes nothing.
func removeWorkspace(env core.Env, m, remove, id string, stdout, stderr io.Writer) (failed bool) {
	if remove == "" || id == "" {
		fmt.Fprintf(stdout, "WORKSPACE: %s — skipped, no remove command declared\n", m)
		return false
	}
	if rc := bashIn(env, m, icWithID(remove, id), stdout, stderr); rc != 0 {
		fmt.Fprintf(stdout, "WORKSPACE-REMOVE-FAILED: %s — exit %d\n", m, rc)
		return true
	}
	fmt.Fprintf(stdout, "WORKSPACE-REMOVED: %s\n", m)
	return false
}

func bashIn(env core.Env, dir, command string, stdout, stderr io.Writer) int {
	c := &ic{env: env, stdout: stdout, stderr: stderr, childEnv: core.ChildEnv(env)}
	return c.pass(dir, "bash", "-c", command)
}
