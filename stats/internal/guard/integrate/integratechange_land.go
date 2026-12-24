package integrate

import (
	"cmp"
	"errors"
	"fmt"
	"strings"

	"github.com/tweety53/agents/stats/internal/guard/core"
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
func (c *ic) ghPRCreate(w, branch string) (string, bool) {
	path, found := core.LookPath(c.env, "gh")
	if !found {
		return "gh: command not found", false
	}
	r := core.Runner(c.env)(core.Call{Name: path, Args: []string{"pr", "create", "--fill", "--base", c.base, "--head", branch},
		Dir: w, Env: c.childEnv, Combined: true})
	lines := strings.Split(strings.TrimRight(string(r.Stdout), "\n"), "\n")
	return lines[len(lines)-1], r.Code == 0
}

// ghPRView is the URL of branch's open PR as gh in w reports it,
// and whether gh found one.
func (c *ic) ghPRView(w, branch string) (string, bool) {
	out, rc := c.out(w, "gh", "pr", "view", branch, "--json", "state,url", "-q", `select(.state == "OPEN") | .url`)
	return strings.TrimSpace(out), rc == 0
}

// recordLandBase stores the pre-push merge base for the post-land self-review range.
// A re-land keeps the first base: by then HEAD is its own merge base.
func (c *ic) recordLandBase(w string) {
	b := c.branchOf(w)
	if v, _ := c.git("-C", w, "config", "--get", "branch."+b+".flowLandBase"); v != "" {
		return
	}
	if mb, ok := c.git("-C", w, "merge-base", "HEAD", "origin/"+c.base); ok && mb != "" {
		c.gitPass("-C", w, "config", "branch."+b+".flowLandBase", mb)
	}
}

// mergeAndPush lands worktree o (path w) onto origin/<base> through
// land.Landing, the sequence `flow task merge` runs for a request: under the landing
// lock, a HEAD no green `lint` list stamped runs the list first, the branch
// is pushed, and a rejection re-syncs onto the moved base (fetch and
// rebase) once and pushes again.
func (c *ic) mergeAndPush(o int, w string, pushed []string) error {
	if err := c.baseOf(o); err != nil {
		return err
	}
	var hookErr error
	hook := func(err error) error { hookErr = err; return err }
	prefix := func() string { return "already pushed: " + cmp.Or(strings.Join(pushed, ", "), "none") + "; " }
	l := land.Landing{Env: c.childEnv, Wt: w, Base: c.base, Stderr: c.stderr,
		Sync: func(retry bool) error {
			if !retry {
				return nil
			}
			c.say("PUSH-REJECTED: " + w + " — re-syncing onto origin/" + c.base + " once")
			if err := c.baseOf(o); err != nil {
				return hook(err)
			}
			switch _, rc := c.rebaseOntoBase(w, c.base); rc {
			case 0:
				return nil
			case 1:
				return hook(c.stop("sync-conflict", "resolve keeping both sides' intent, git add, git rebase --continue, run lint and test, re-run land — that push is the one retry"))
			default:
				return hook(c.stopAs("sync-failed", "sync", "git rebase origin/"+c.base+" did not start in "+w+" — report its output"))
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
	if err := c.loadSet(); err != nil {
		return err
	}
	if !c.findCanonical() {
		return c.die("no-worktree-in-the-set", "no worktree in the set holds %s's tasks.md", c.name)
	}
	c.mergeOrder()
	c.openStage = "flow.land"
	c.reopenLand()
	again := "flow-guard integrate-change land " + c.main + " " + c.name + " --route <route> " + c.flags()
	if c.route == "" {
		return c.stopAs("landing-route-not-given", "landing-route", "the operator named no route — ask \"How should this land?\" with no options, then "+again)
	}
	routes := map[string]func(o int, w string, pushed []string) (string, error){
		"merge and push": c.landMerge, "pull request": c.landPR, "manual": c.landManual}
	landOne, ok := routes[c.route]
	if !ok {
		return c.stopAs("landing-route-unknown", "landing-route", fmt.Sprintf("unknown route %q; --route accepts %q, %q or %q — map the operator's words to one, never relaying this list, then %s",
			c.route, "merge and push", "pull request", "manual", again))
	}
	pr := ""
	var pushed []string
	for _, o := range c.order {
		w := c.wt[o]
		url, err := landOne(o, w, pushed)
		if err != nil {
			return err
		}
		pushed = append(pushed, w)
		if url != "" && (w == c.canon || pr == "") {
			pr = url
		}
	}
	if !c.writeState("IN_PROGRESS", nil, pr) {
		return c.stopAs("state-write-failed", "state", "the IN_PROGRESS write failed — report it")
	}
	c.markEnd("flow.land", "completed")
	c.markBegin("flow.self-review")
	next := "print the run 1 handoff — waiting on the merge"
	if c.route == "merge and push" {
		next = "flow-guard integrate-change cleanup " + c.main + " " + c.name + " " + c.flags()
	}
	c.say("NEXT: run the self-review pass over `flow self-review bundle -C " + c.canon + " -change " + c.name + "`, end flow.self-review completed, then " + next)
	return nil
}

// landMerge: the merge-and-push route for worktree o.
func (c *ic) landMerge(o int, w string, pushed []string) (string, error) {
	if err := c.mergeAndPush(o, w, pushed); err != nil {
		return "", err
	}
	c.say("PUSHED: " + w + " — " + c.branchOf(w) + " onto origin/" + c.base)
	return "", nil
}

// pushOnly: worktree o's base resolved and its branch pushed.
func (c *ic) pushOnly(o int, w string) error {
	if err := c.baseOf(o); err != nil {
		return err
	}
	return c.pushBranch(w)
}

// landManual: the branch push alone; the rest is the operator's.
func (c *ic) landManual(o int, w string, _ []string) (string, error) {
	if err := c.pushOnly(o, w); err != nil {
		return "", err
	}
	c.say("PUSHED: " + w + " — " + c.branchOf(w) + "; the rest is the operator's")
	return "", nil
}

// landPR: the branch push, then the PR — the recorded one for the canonical
// worktree, else the --pr-url answer, gh's open PR, or a new one. It returns
// the PR's URL, empty for --pr-url <w>=none.
func (c *ic) landPR(o int, w string, _ []string) (string, error) {
	if err := c.pushOnly(o, w); err != nil {
		return "", err
	}
	if w == c.canon && c.prURLState != "" {
		c.say("PR: " + c.prURLState + " — updated by the push")
		return c.prURLState, nil
	}
	url, ok := c.prArg(o)
	if !ok {
		url, ok = c.ghPRView(w, c.branchOf(w))
		ok = ok && strings.HasPrefix(url, "http")
	}
	if !ok {
		url, ok = c.ghPRCreate(w, c.branchOf(w))
		ok = ok && strings.HasPrefix(url, "http")
	}
	if !ok {
		return "", c.stopAs("gh-unusable", "pr", "no usable gh for "+w+" ("+url+") — print the forge's create-PR URL, ask whether it was opened, then re-run land adding --pr-url "+w+"=<url|none> to every --pr-url already given")
	}
	if url == "none" {
		return "", nil
	}
	c.say("PR: " + url)
	return url, nil
}
