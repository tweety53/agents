package integrate

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/tweety53/agents/stats/internal/guard/land"
)

// prArg: the --pr-url answer given for worktree <i>, by its path or its
// main checkout.
func (c *ic) prArg(i int) (string, bool) {
	for _, s := range c.prArgs {
		k, v, _ := strings.Cut(s, "=")
		if k == c.wt[i] || k == c.repo[i] {
			return v, true
		}
	}
	return "", false
}

// ghPRCreate is `(cd <w> && gh pr create --fill …) 2>&1 | tail -1`: its
// last line, and whether the pipeline (pipefail) succeeded.
func (c *ic) ghPRCreate(w string) (string, bool) {
	cmd := c.cmd(w, "gh", "pr", "create", "--fill", "--base", c.base, "--head", "spectre/"+c.name)
	var b bytes.Buffer
	cmd.Stdout, cmd.Stderr = &b, &b
	err := cmd.Run()
	if rcOf(err) == 127 {
		b.WriteString("gh: command not found\n")
	}
	lines := strings.Split(strings.TrimRight(b.String(), "\n"), "\n")
	return lines[len(lines)-1], err == nil
}

// ghPRView is the URL of spectre/<name>'s open PR as gh in w reports it,
// and whether gh found one.
func (c *ic) ghPRView(w string) (string, bool) {
	out, err := c.cmd(w, "gh", "pr", "view", "spectre/"+c.name, "--json", "url", "-q", ".url").Output()
	return strings.TrimSpace(string(out)), err == nil
}

// recordLandBase stores the pre-push merge base for the post-land self-review range.
// A re-land keeps the first base: by then HEAD is its own merge base.
func (c *ic) recordLandBase(w string) {
	if v, _ := c.git("-C", w, "config", "--get", "branch.spectre/"+c.name+".flowLandBase"); v != "" {
		return
	}
	if mb, ok := c.git("-C", w, "merge-base", "HEAD", "origin/"+c.base); ok && mb != "" {
		c.gitPass("-C", w, "config", "branch.spectre/"+c.name+".flowLandBase", mb)
	}
}

// mergeAndPush lands worktree o (path w) onto origin/<base> through
// land.PushToBase, the code /flow-interactive's request landing pushes
// through: a HEAD no green ## lint list ran on runs the list first (flow
// interactive land's flow-lint-green == HEAD check), and a rejection
// re-syncs onto the moved base once and pushes again.
func (c *ic) mergeAndPush(o int, w string, alreadyPushed func() string) error {
	if err := c.lintAtHead(w, "already pushed: "+alreadyPushed()+"; "); err != nil {
		return err
	}
	c.recordLandBase(w)
	err := land.PushToBase(c.childEnv, w, c.base)
	if err == nil {
		return nil
	}
	if !errors.Is(err, land.ErrRejected) {
		return c.stopAs("push-unverified", "push", err.Error()+" — report it; the change stays IN_PROGRESS")
	}
	fmt.Fprintln(c.stderr, err)
	c.say("PUSH-REJECTED: " + w + " — re-syncing onto origin/" + c.base + " once")
	if err := c.baseOf(o); err != nil {
		return err
	}
	fork, _ := c.git("-C", w, "merge-base", "HEAD", "origin/"+c.base)
	c.run("sync-onto-base", w, c.base, fork)
	switch c.rc {
	case 0:
	case 1:
		return c.stop("sync-conflict", "resolve in place per Conflict (skills/flow/land.md), --resume, run the whole ## lint and ## test lists, then re-run land — that push is the one retry")
	default:
		return c.stopAs("sync-failed", "sync", fmt.Sprintf("sync-onto-base exit %d — report its output", c.rc))
	}
	if err := c.rebaseLint(w, "already pushed: "+alreadyPushed()+"; "); err != nil {
		return err
	}
	if err := c.pushBranch(w); err != nil {
		return err
	}
	c.recordLandBase(w)
	if err := land.PushToBase(c.childEnv, w, c.base); err != nil {
		fmt.Fprintln(c.stderr, err)
		if errors.Is(err, land.ErrRejected) {
			return c.stopAs("push-rejected", "push", "origin/"+c.base+" moved again and rejected the second push of "+w+" — report git's output; the change stays IN_PROGRESS")
		}
		return c.stopAs("push-unverified", "push", "the second push of "+w+" to origin/"+c.base+" failed or could not be proven landed: "+err.Error()+" — report it; the change stays IN_PROGRESS")
	}
	return nil
}

// lintAtHead: w's HEAD is the commit a green ## lint list stamped
// (flow-lint-green), else the list runs on it now through rebaseLint — a
// pass there is the same proof when the tree's uncommitted planning paths
// kept run-verify-list from stamping it.
func (c *ic) lintAtHead(w, prefix string) error {
	head, ok := c.git("-C", w, "rev-parse", "HEAD")
	if p, okp := c.git("-C", w, "rev-parse", "--path-format=absolute", "--git-path", "flow-lint-green"); ok && okp {
		if b, err := os.ReadFile(p); err == nil && strings.TrimSpace(string(b)) == head {
			return nil
		}
	}
	return c.rebaseLint(w, prefix)
}

func (c *ic) land() error {
	c.canonBase = ""
	if err := c.loadSet(); err != nil {
		return err
	}
	if !c.findCanonical() {
		return c.die("no-worktree-in-the-set", "no worktree in the set holds %s's tasks.md", c.name)
	}
	c.mergeOrder()
	if c.route == "" {
		c.route = c.defaultRoute()
	}
	switch c.route {
	case "pull request", "merge and push", "manual":
	default:
		return c.stopAs("landing-route-not-given", "landing-route", "no route — ask the landing question, then flow-guard integrate-change land "+c.main+" "+c.name+" --route <route> "+c.flags())
	}
	c.openStage = "flow.land"
	c.reopenLand()
	pr, pushed := "", ""
	alreadyPushed := func() string {
		if pushed == "" {
			return "none"
		}
		return pushed
	}
	for _, o := range c.order {
		w := c.wt[o]
		// Merge and push holds the landing lock across the base fetch, the
		// branch push, the re-sync and the push onto the base.
		unlock := func() {}
		if c.route == "merge and push" {
			r, err := land.Lock(c.childEnv, w, c.stderr)
			if err != nil {
				return c.stopAs("landing-lock-failed", "push", "no landing lock for "+w+": "+err.Error())
			}
			unlock = r
		}
		err := c.baseOf(o)
		if err == nil {
			err = c.pushBranch(w)
		}
		if err == nil && c.route == "merge and push" {
			err = c.mergeAndPush(o, w, alreadyPushed)
		}
		unlock()
		if err != nil {
			return err
		}
		if w == c.canon {
			c.canonBase = c.base
		}
		switch c.route {
		case "merge and push":
			c.say("PUSHED: " + w + " — spectre/" + c.name + " onto origin/" + c.base)
			if pushed != "" {
				pushed += ", "
			}
			pushed += w
		case "pull request":
			if w == c.canon && c.prURLState != "" {
				pr = c.prURLState
				c.say("PR: " + pr + " — updated by the push")
				continue
			}
			url, ok := c.prArg(o)
			if !ok {
				url, ok = c.ghPRView(w)
				ok = ok && strings.HasPrefix(url, "http")
			}
			if !ok {
				url, ok = c.ghPRCreate(w)
				ok = ok && strings.HasPrefix(url, "http")
			}
			if !ok {
				return c.stopAs("gh-unusable", "pr", "no usable gh for "+w+" ("+url+") — print the forge's create-PR URL, ask whether it was opened, then re-run land adding --pr-url "+w+"=<url|none> to every --pr-url already given")
			}
			if url == "none" {
				continue
			}
			c.say("PR: " + url)
			if w == c.canon || pr == "" {
				pr = url
			}
		case "manual":
			c.say("PUSHED: " + w + " — spectre/" + c.name + "; the rest is the operator's")
		}
	}
	if !c.writeState("IN_PROGRESS", nil, pr) {
		return c.stopAs("state-write-failed", "state", "the IN_PROGRESS write failed — report it")
	}
	c.markEnd("flow.land", "completed")
	c.markBegin("flow.self-review")
	pass := "run the self-review pass over `flow self-review bundle -C " + c.canon + " -change " + c.name + "`"
	if c.route == "merge and push" {
		c.say("NEXT: " + pass + ", end flow.self-review completed, then flow-guard integrate-change cleanup " + c.main + " " + c.name + " " + c.flags())
	} else {
		c.say("NEXT: " + pass + ", end flow.self-review completed, then print the run 1 handoff — waiting on the merge")
	}
	return nil
}
