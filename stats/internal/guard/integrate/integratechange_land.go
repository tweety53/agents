package integrate

import (
	"bytes"
	"errors"
	"fmt"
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
// land.Landing, the sequence `flow interactive land` runs: under the landing
// lock, a HEAD no green ## lint list stamped runs the list first, the branch
// is pushed, and a rejection re-syncs onto the moved base (sync-onto-base)
// once and pushes again.
func (c *ic) mergeAndPush(o int, w string, alreadyPushed func() string) error {
	if err := c.baseOf(o); err != nil {
		return err
	}
	var hookErr error
	hook := func(err error) error { hookErr = err; return err }
	prefix := func() string { return "already pushed: " + alreadyPushed() + "; " }
	l := land.Landing{Env: c.childEnv, Wt: w, Base: c.base, Stderr: c.stderr,
		Sync: func(retry bool) error {
			if !retry {
				return nil
			}
			c.say("PUSH-REJECTED: " + w + " — re-syncing onto origin/" + c.base + " once")
			if err := c.baseOf(o); err != nil {
				return hook(err)
			}
			fork, _ := c.git("-C", w, "merge-base", "HEAD", "origin/"+c.base)
			switch _, rc := c.syncOntoBase(w, c.base, fork); rc {
			case 0:
				return nil
			case 1:
				return hook(c.stop("sync-conflict", "resolve in place per Conflict (skills/flow/land.md), --resume, run the whole ## lint and ## test lists, then re-run land — that push is the one retry"))
			default:
				return hook(c.stopAs("sync-failed", "sync", fmt.Sprintf("sync-onto-base exit %d — report its output", rc)))
			}
		},
		Lint: func() error { return hook(c.rebaseLint(w, prefix())) },
		BeforePush: func(bool) error {
			if err := c.pushBranch(w); err != nil {
				return hook(err)
			}
			c.recordLandBase(w)
			return nil
		}}
	got, err := l.Run()
	switch {
	case err == nil:
		return nil
	case err == hookErr:
		return err
	case errors.Is(err, land.ErrLock):
		return c.stopAs("landing-lock-failed", "push", "no landing lock for "+w+": "+strings.TrimPrefix(err.Error(), land.ErrLock.Error()+": "))
	}
	fmt.Fprintln(c.stderr, err)
	if !got.Retried {
		return c.stopAs("push-unverified", "push", err.Error()+" — report it; the change stays IN_PROGRESS")
	}
	if errors.Is(err, land.ErrRejected) {
		return c.stopAs("push-rejected", "push", "origin/"+c.base+" moved again and rejected the second push of "+w+" — report git's output; the change stays IN_PROGRESS")
	}
	return c.stopAs("push-unverified", "push", "the second push of "+w+" to origin/"+c.base+" failed or could not be proven landed: "+err.Error()+" — report it; the change stays IN_PROGRESS")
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
		var err error
		if c.route == "merge and push" {
			err = c.mergeAndPush(o, w, alreadyPushed)
		} else if err = c.baseOf(o); err == nil {
			err = c.pushBranch(w)
		}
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
