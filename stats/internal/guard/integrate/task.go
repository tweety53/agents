package integrate

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"

	"github.com/tweety53/agents/stats/internal/guard/core"
	"github.com/tweety53/agents/stats/internal/guard/gitops"
	"github.com/tweety53/agents/stats/internal/guard/land"
	"github.com/tweety53/agents/stats/internal/records"
)

var taskUnitPattern = regexp.MustCompile(`^(?:(t|r)|(mutation)-)(?:0|[1-9][0-9]*)$`)

// taskUnit is one unit of a change and what git holds of it. It is read from
// git on every call; nothing is stored.
type taskUnit struct {
	env            core.Env
	stdout, stderr io.Writer
	git            func(args ...string) core.Result

	kind   string // "t", "r" or "mutation"
	repo   string // the change worktree, or the main checkout for "r"
	path   string // the unit's worktree
	branch string // "" for "mutation"

	registered bool   // git lists a worktree at path
	live       bool   // and its directory exists
	on         string // the branch it is on, "" when detached
	hasBranch  bool   // branch exists
}

func (u *taskUnit) fail(format string, a ...any) int {
	fmt.Fprintf(u.stderr, "flow task: "+format+"\n", a...)
	return 1
}

// run runs git in repo, relaying a failure's output.
func (u *taskUnit) run(args ...string) bool {
	r := u.git(args...)
	if r.Code != 0 || r.Err != nil {
		u.fail("git %s: %s", strings.Join(args, " "), gitOutput(r))
		return false
	}
	return true
}

func gitOutput(r core.Result) string { return gitops.Flat(string(r.Stdout) + string(r.Stderr)) }

// openTaskUnit validates the arguments and reads the unit's state. rc is 0,
// or the exit code of a refusal already printed; nothing was changed.
func openTaskUnit(env core.Env, dir, change, unit string, stdout, stderr io.Writer) (*taskUnit, int) {
	u := &taskUnit{env: env, stdout: stdout, stderr: stderr}
	usage := func(format string, a ...any) (*taskUnit, int) {
		u.fail(format, a...)
		return nil, 2
	}
	if !core.PlainChangeName(change) {
		return usage("change name %q is not a plain change name", change)
	}
	m := taskUnitPattern.FindStringSubmatch(unit)
	if m == nil {
		return usage("unit %q is not t<id>, r<n> or mutation-<round>", unit)
	}
	u.kind = m[1] + m[2]

	dir = core.CleanAbs(env, dir)
	if !core.IsDir(dir) {
		return usage("%s is not a directory", dir)
	}
	u.env.Dir = dir
	top, ok := core.Trimmed(core.Git(u.env, 0)("-C", dir, "rev-parse", "--show-toplevel"))
	if !ok || top == "" {
		return usage("%s is not in a git worktree", dir)
	}
	porcelain, ok := core.Trimmed(core.Git(u.env, 0)("-C", top, "worktree", "list", "--porcelain"))
	if !ok {
		return usage("cannot list the worktrees of %s", top)
	}
	type entry struct{ path, branch string }
	var entries []entry
	topBranch := ""
	for _, block := range strings.Split(porcelain, "\n\n") {
		var e entry
		for _, l := range strings.Split(block, "\n") {
			if p, ok := strings.CutPrefix(l, "worktree "); ok {
				e.path = p
			} else if b, ok := strings.CutPrefix(l, "branch refs/heads/"); ok {
				e.branch = b
			}
		}
		entries = append(entries, e)
		if e.path == top {
			topBranch = e.branch
		}
	}

	switch u.kind {
	case "r":
		// git lists the main checkout first.
		u.repo, u.branch = entries[0].path, change+"-"+unit
		u.path = core.SiblingRoot(u.repo) + "/" + u.branch
	default:
		request, isRequest := strings.CutPrefix(topBranch, change+"-r")
		isRequest = isRequest && request != "" && strings.Trim(request, "0123456789") == ""
		if !core.IsChangeBranch(topBranch, change) && (u.kind != "mutation" || !isRequest) {
			return usage("%s is not a worktree of change %s (it is on %q)", top, change, topBranch)
		}
		u.repo, u.path = top, top+"-"+unit
		if u.kind == "t" {
			u.branch = change + "-" + unit
		}
	}
	// The unit's worktree may be the caller's directory, and clean removes it.
	u.env.Dir = u.repo
	git := core.Git(u.env, 0, "LC_ALL=C")
	u.git = func(args ...string) core.Result { return git(append([]string{"-C", u.repo}, args...)...) }

	for _, e := range entries {
		switch {
		case e.path == u.path:
			u.registered, u.on = true, e.branch
		case u.branch != "" && e.branch == u.branch:
			u.fail("%s is checked out at %s, not at %s", u.branch, e.path, u.path)
			return nil, 1
		}
	}
	u.live = u.registered && core.IsDir(u.path)
	u.hasBranch = u.branch != "" && u.git("show-ref", "--verify", "--quiet", "refs/heads/"+u.branch).Code == 0
	// Another change's worktree can sit at this path: a change named `x-t1`
	// beside a change `x`. A task worktree left detached, as by a rebase that
	// stopped, is still the task's own while its branch exists.
	detachedTask := u.kind == "t" && u.on == "" && u.hasBranch
	if u.live && u.on != u.branch && !detachedTask {
		on := u.on
		if on == "" {
			on = "a detached HEAD"
		}
		want := u.branch
		if want == "" {
			want = "a detached HEAD"
		}
		u.fail("%s is on %s, not on %s — left alone", u.path, on, want)
		return nil, 1
	}
	return u, 0
}

func (u *taskUnit) recordedBase() string {
	return gitops.RecordedBase(func(a ...string) (string, bool) {
		return core.Trimmed(core.Git(u.env, 0)(a...))
	}, u.repo, u.branch)
}

// TaskCheckout creates the worktree of unit (`t<id>`, `r<n>` or
// `mutation-<round>`) of change, or reuses a live `t<id>` or `r<n>` one, and
// runs `worktree_setup` and `prepare-workspace --create` in it. A
// `mutation-<round>` is always made anew, since it may hold mutated code, and
// gets no workspace. dir is the repo's change worktree, for `r<n>` its main
// checkout; base names the base of an `r<n>` in a repo with none recorded.
//
// Prints `worktree: <path>` and the workspace variables. Exit 0 done; 1
// refused or a step failed, and a re-run picks up where it stopped; 2 usage.
func TaskCheckout(env core.Env, dir, change, unit, base string, stdout, stderr io.Writer) int {
	u, rc := openTaskUnit(env, dir, change, unit, stdout, stderr)
	if rc != 0 {
		return rc
	}
	record := false
	if u.kind == "r" {
		if base != "" && !gitops.ValidBase(base) {
			u.fail("the -base branch name is invalid")
			return 2
		}
		switch rec := u.recordedBase(); {
		case rec == "" && base == "":
			return u.fail("%s has no recorded base for %s — pass -base <branch>", u.repo, u.branch)
		case rec == "":
			record = true
		case base != "" && base != rec:
			return u.fail("-base %s differs from the recorded base %s", base, rec)
		case !gitops.ValidBase(rec):
			return u.fail("the recorded base branch name is invalid")
		default:
			base = rec
		}
	} else if base != "" {
		u.fail("-base is only for r<n>")
		return 2
	}

	if u.kind == "mutation" && u.live {
		gitops.StopProcesses(u.env, []string{u.path}, stderr)
		if !u.run("worktree", "remove", "--force", u.path) {
			return 1
		}
		u.live = false
	}
	created := !u.live
	if created && !u.add(base) {
		return 1
	}
	if record && !u.run("config", "branch."+u.branch+".flowBase", base) {
		if created {
			u.run("worktree", "remove", "--force", u.path)
			if !u.hasBranch {
				u.run("branch", "-D", u.branch)
			}
		}
		return 1
	}

	if gitops.KickoffSetup(u.env, u.path, "flow task", stderr) != 0 {
		return 1
	}
	var vars bytes.Buffer
	if u.kind != "mutation" {
		if core.Nested("prepare-workspace", []string{"--create", u.path}, u.env, &vars, stderr) != 0 {
			_, _ = stderr.Write(vars.Bytes())
			return u.fail("prepare-workspace failed in %s", u.path)
		}
	}
	fmt.Fprintf(stdout, "worktree: %s\n%s", u.path, vars.String())
	return 0
}

// add creates the unit's worktree. A branch left without a worktree is
// checked out as it is: it may hold the unit's only copy of its commits.
func (u *taskUnit) add(base string) bool {
	// A registered worktree whose directory is gone blocks `worktree add`.
	if u.registered && !u.run("worktree", "prune") {
		return false
	}
	switch {
	case u.kind == "mutation":
		return u.run("worktree", "add", "--detach", u.path, "HEAD")
	case u.hasBranch:
		return u.run("worktree", "add", u.path, u.branch)
	case u.kind == "t":
		return u.run("worktree", "add", "--no-track", "-b", u.branch, u.path, "HEAD")
	}
	return u.run("fetch", "origin") &&
		u.run("worktree", "add", "--no-track", "-b", u.branch, u.path, "refs/remotes/origin/"+base)
}

// TaskClean stops the processes of unit's worktree, runs the project's
// workspace remove command and deletes the worktree and its branch. `t<id>`
// and `mutation-<round>` are removed by force, whatever they hold. An `r<n>`
// is refused, with nothing removed, when it is dirty or when its tip is
// neither on origin/<base> nor the tip of its own branch on origin. That
// remote branch is deleted once landed and kept otherwise.
//
// Prints one line per part: `REFUSED:`, `STOPPED:`, `WORKSPACE…:`, `REMOVED:`,
// `REMOVE-FAILED:`, `REMOTE-DELETED:`, `REMOTE-KEPT:`, `REMOTE-GONE:` or
// `REMOTE-REFUSED:`. Exit 0 everything removed or already gone; 1 refused or
// a removal failed; 2 usage.
func TaskClean(env core.Env, dir, change, unit string, stdout, stderr io.Writer) int {
	u, rc := openTaskUnit(env, dir, change, unit, stdout, stderr)
	if rc != 0 {
		return rc
	}
	var remote requestRemote
	if u.kind == "r" {
		var ok bool
		if remote, ok = u.checkRequest(); !ok {
			return 1
		}
	}

	return u.removeAll(remote)
}

// removeAll is remove as an exit code: 0 everything is gone, else 1.
func (u *taskUnit) removeAll(remote requestRemote) int {
	if removed, workspace := u.remove(remote); !removed || !workspace {
		return 1
	}
	return 0
}

// remove deletes the unit's worktree, branch and workspace, printing
// TaskClean's lines. removed is that git holds nothing of the unit any more,
// workspace that its workspace is gone.
func (u *taskUnit) remove(remote requestRemote) (removed, workspace bool) {
	removed, workspace = true, true
	report := func(r core.Result, what string) {
		if r.Code != 0 {
			removed = false
			fmt.Fprintf(u.stdout, "REMOVE-FAILED: %s — %s\n", what, gitOutput(r))
			return
		}
		fmt.Fprintf(u.stdout, "REMOVED: %s\n", what)
	}
	if u.live {
		gitops.StopProcesses(u.env, []string{u.path}, u.stdout)
	}
	if u.branch != "" {
		remove, _, unread := workspaceCommands(u.env, u.repo, "flow task", u.stdout, u.stderr)
		workspace = !unread && !removeWorkspace(u.env, u.repo, remove, gitops.WorkspaceID(u.branch), u.stdout, u.stderr)
	}
	if u.live {
		args := []string{"worktree", "remove", u.path}
		if u.kind != "r" {
			args = []string{"worktree", "remove", "--force", u.path}
		}
		report(u.git(args...), u.path)
	} else {
		fmt.Fprintf(u.stdout, "REMOVED: %s — already gone\n", u.path)
	}
	u.git("worktree", "prune")
	if u.hasBranch {
		report(u.git("branch", "-D", u.branch), u.branch)
	}
	if u.kind == "r" && !u.cleanRemote(remote) {
		removed = false
	}
	return removed, workspace
}

// TaskPlan is one task's line in the change's tasks.md. Tick ticks it there.
type TaskPlan struct {
	Ticked bool
	Tick   func() error
}

// TaskMerge merges the branch of task unit `t<id>` into the change branch
// checked out at dir, ticks the task and removes what TaskClean removes. It
// resumes where an earlier run stopped. openPlan finds the task, given the
// change worktree's root.
//
// Prints `MERGED: <branch>`, `TICKED: <id>` and TaskClean's lines. Exit 0
// merged, ticked and cleaned; 1 a step failed, the task is unticked and has no
// branch, or the change worktree is in the middle of another operation, which
// is left as it was; 2 usage; 3 the branch holds no commit with the trailer
// `Task-Id: <id>`, or its worktree is dirty or off the branch, and nothing was
// changed; 4 the merge conflicts: it was aborted and the task's worktree and
// branch removed, even when the workspace remove command failed.
func TaskMerge(env core.Env, dir, change, unit string, openPlan func(worktree, id string) (TaskPlan, error), stdout, stderr io.Writer) int {
	u, rc := openTaskUnit(env, dir, change, unit, stdout, stderr)
	if rc != 0 {
		return rc
	}
	if u.kind != "t" {
		u.fail("merge takes a t<id>, not %s", unit)
		return 2
	}
	id := unit[1:]
	plan, err := openPlan(u.repo, id)
	if err != nil {
		return u.fail("%v", err)
	}
	if !u.hasBranch {
		if !plan.Ticked {
			return u.fail("task %s is unticked and has no branch %s", id, u.branch)
		}
		return u.removeAll(requestRemote{})
	}

	ref := "refs/heads/" + u.branch
	merged := false
	switch r := u.git("merge-base", "--is-ancestor", ref, "HEAD"); {
	case r.Err != nil || r.Code > 1:
		return u.fail("cannot compare %s with HEAD: %s", u.branch, gitOutput(r))
	default:
		merged = r.Code == 0
	}
	if plan.Ticked {
		// A removal cut short leaves the worktree dirty, so it is not checked:
		// the merge that let the task be ticked found it clean.
		if !merged {
			return u.fail("task %s is ticked, but %s has commits that are not merged", id, u.branch)
		}
		return u.removeAll(requestRemote{})
	}

	if rc := u.checkTask(id, ref, merged); rc != 0 {
		return rc
	}
	if !merged {
		if rc := u.merge(); rc != 0 {
			return rc
		}
	}
	fmt.Fprintf(stdout, "MERGED: %s\n", u.branch)
	if err := plan.Tick(); err != nil {
		return u.fail("tick task %s: %v", id, err)
	}
	fmt.Fprintf(stdout, "TICKED: %s\n", id)
	return u.removeAll(requestRemote{})
}

// checkTask refuses, with exit 3, a task branch that is not ready to merge.
func (u *taskUnit) checkTask(id, ref string, merged bool) int {
	refuse := func(format string, a ...any) int {
		u.fail(format, a...)
		return 3
	}
	if u.live {
		if u.on != u.branch {
			return refuse("%s is on a detached HEAD, not on %s", u.path, u.branch)
		}
		s, ok := core.Trimmed(core.Git(u.env, 0)("-C", u.path, "status", "--porcelain", "--untracked-files=all"))
		if !ok {
			return u.fail("git status failed in %s", u.path)
		}
		if s != "" {
			return refuse("%s has uncommitted or untracked changes: %s", u.path, gitops.Flat(s))
		}
	}
	// A merged branch has no commit of its own left, so the whole change is
	// searched. The base is left out: landed changes carry the same ids.
	since := "HEAD"
	if merged {
		var base bytes.Buffer
		if gitops.ResolveBaseBranch([]string{"--no-fetch", u.repo}, u.env, &base, u.stderr) != 0 {
			return u.fail("no base branch resolved for %s", u.repo)
		}
		since = "refs/remotes/origin/" + strings.TrimSpace(base.String())
	}
	r := u.git("log", "--format=%(trailers:key=Task-Id,valueonly)", since+".."+ref, "--")
	if r.Err != nil || r.Code != 0 {
		return u.fail("cannot read the commits of %s: %s", u.branch, gitOutput(r))
	}
	if !slices.Contains(strings.Fields(string(r.Stdout)), id) {
		return refuse("%s has no commit with the trailer Task-Id: %s", u.branch, id)
	}
	return 0
}

// merge merges the task branch into the change branch: 0 done, 1 failed, 4
// conflict. A merge that did not complete is aborted. One that was already in
// progress is refused first: its conflicts are not this branch's.
func (u *taskUnit) merge() int {
	unmerged, listed := core.Trimmed(u.git("ls-files", "--unmerged"))
	if !listed {
		return u.fail("cannot list the unmerged files of %s", u.repo)
	}
	c := &ic{env: u.env, stdout: u.stdout, stderr: u.stderr, childEnv: core.ChildEnv(u.env)}
	if unmerged != "" || c.midOperation(u.repo) {
		return u.fail("%s has unmerged files or an unfinished merge, rebase or cherry-pick — finish or abort it, then merge again", u.repo)
	}
	r := u.git("merge", "--no-edit", u.branch)
	if r.Err == nil && r.Code == 0 {
		return 0
	}
	u.fail("git merge %s: %s", u.branch, gitOutput(r))
	unmerged, listed = core.Trimmed(u.git("ls-files", "--unmerged"))
	if u.git("rev-parse", "--verify", "--quiet", "MERGE_HEAD").Code == 0 && !u.run("merge", "--abort") {
		return 1
	}
	if !listed || unmerged == "" {
		return 1
	}
	fmt.Fprintf(u.stdout, "CONFLICT: %s\n", u.branch)
	if removed, _ := u.remove(requestRemote{}); !removed {
		return 1
	}
	return 4
}

const (
	routeMerge  = "merge and push"
	routePR     = "pull request"
	routeManual = "manual"
)

// TaskLand lands the committed work of request unit `r<n>` by route, under the
// repository's landing lock: rebase onto origin/<base>, then push HEAD onto the
// base (`merge and push`), or push the request's own branch and leave the base
// alone (`pull request`, `manual`). A rejected push is synced and pushed once
// more. The tree must be clean, HEAD track nothing under .flow/changes, and a
// declared `lint` list have passed on the rebased HEAD. It can be run again
// after any refusal.
//
// `pull request` takes the branch's open PR, else has gh create one, else stops
// after the push; prURL, a URL or `none`, then answers for gh. stage runs
// `flow stage <args>`: flow.land opens before the first push and is ended with
// the outcome.
//
// Prints `commit: <HEAD>`, `base: <origin/<base>>` and, for `pull request`,
// `pr: <url|none>`. Exit 0 landed; 1 refused, a failing rebase left in place;
// 2 usage, with nothing fetched.
func TaskLand(env core.Env, dir, change, unit, route, prURL string, stage func(args ...string) int, stdout, stderr io.Writer) int {
	u, rc := openTaskUnit(env, dir, change, unit, stdout, stderr)
	if rc != 0 {
		return rc
	}
	usage := func(format string, a ...any) int {
		u.fail(format, a...)
		return 2
	}
	switch {
	case u.kind != "r":
		return usage("-route and -pr-url are only for r<n>, not %s", unit)
	case route == "":
		return usage("the operator named no -route — ask \"How should this land?\" with no options")
	case !slices.Contains([]string{routeMerge, routePR, routeManual}, route):
		return usage("unknown -route %q; it takes %q, %q or %q — map the operator's words to one, never relaying this list", route, routeMerge, routePR, routeManual)
	case prURL != "" && route != routePR:
		return usage("-pr-url is only for -route %q", routePR)
	case prURL != "" && prURL != "none" && !records.ValidPRURL(prURL):
		return usage("-pr-url %q is neither none nor an http(s) URL", prURL)
	}
	if !u.live {
		return u.fail("%s has no worktree at %s", unit, u.path)
	}
	wt := u.path
	s, ok := core.Trimmed(core.Git(u.env, 0)("-C", wt, "status", "--porcelain", "--untracked-files=all"))
	if !ok {
		return u.fail("git status failed in %s", wt)
	}
	if s != "" {
		return u.fail("%s is not clean — commit or remove: %s", wt, gitops.Flat(s))
	}
	var out bytes.Buffer
	if gitops.ResolveBaseBranch([]string{wt}, u.env, &out, stderr) != 0 {
		return u.fail("no base branch resolved for %s", wt)
	}
	base := strings.TrimSpace(out.String())

	mark := func(verb string, extra ...string) int {
		args := append([]string{verb, "-C", wt, "-command", "/flow-interactive", "-stage", "flow.land", "-request", unit[1:]}, extra...)
		return stage(append(args, change)...)
	}
	begun := false
	refuse := func(format string, a ...any) int {
		reason := gitops.Flat(fmt.Sprintf(format, a...))
		if begun {
			mark("end", "-outcome", "failed", "-reason", reason)
		}
		return u.fail("%s", reason)
	}
	l := land.Landing{Env: core.ChildEnv(u.env), Wt: wt, Base: base, Stderr: stderr, Exec: u.env.Exec,
		Sync: func(bool) error {
			err := land.Rebase(u.env.Exec, core.ChildEnv(u.env), wt, base)
			if errors.Is(err, land.ErrConflict) {
				err = fmt.Errorf("%w — resolve keeping both sides' intent, git add, git rebase --continue, run lint and test, merge again", err)
			}
			return err
		},
		Check: func(head string) error {
			first, err := TrackedScratch(u.env, wt, head)
			if err == nil && first != "" {
				err = fmt.Errorf("HEAD %s tracks %s — untrack .flow/changes/ (git rm -r --cached .flow/changes), commit, and merge again", head, first)
			}
			return err
		},
		NeedLint: func() (bool, error) {
			p, err := gitops.CommittedSettings(u.env, wt, "lint", "flow task", stderr)
			if err != nil {
				return false, errors.New(core.Sanitize(err.Error()))
			}
			return p.Lint != nil, nil
		},
		BeforePush: func(bool) error {
			if !begun && mark("begin") != 0 {
				return errors.New("flow stage begin flow.land failed")
			}
			begun = true
			return nil
		}}
	if route != routeMerge {
		l.Branch = u.branch
	}
	got, err := l.Run()
	if errors.Is(err, land.ErrStaleLint) {
		err = fmt.Errorf("%w — run flow-guard run-verify-list %s lint, then merge again", err, wt)
	}
	if err != nil {
		return refuse("%v", err)
	}
	if route == routePR && prURL == "" {
		gh := &ic{env: u.env, stdout: stdout, stderr: stderr, childEnv: core.ChildEnv(u.env), base: base}
		if prURL, ok = gh.ghPRView(wt, u.branch); !ok || !records.ValidPRURL(prURL) {
			if prURL, ok = gh.ghPRCreate(wt, u.branch); !ok || !records.ValidPRURL(prURL) {
				return refuse("%s is pushed, but gh gave no pull request (%s) — print the forge's create-PR URL, ask whether it was opened, then merge again with -pr-url <url|none>", u.branch, prURL)
			}
		}
	}
	if code := mark("end", "-outcome", "completed"); code != 0 {
		return u.fail("flow stage end flow.land exited %d after the push", code)
	}
	fmt.Fprintf(stdout, "commit: %s\nbase: %s\n", got.Head, got.Base)
	if route == routePR {
		fmt.Fprintf(stdout, "pr: %s\n", prURL)
	}
	return 0
}

// TrackedScratch is the first path under .flow/changes that commit tracks in
// wt, "" for none.
func TrackedScratch(env core.Env, wt, commit string) (string, error) {
	r := core.Git(env, 0)("-C", wt, "ls-tree", "-r", "--name-only", commit, "--", ".flow/changes")
	if err := core.ResultErr(r); err != nil {
		return "", fmt.Errorf("git ls-tree %s -- .flow/changes failed in %s: %w", commit, wt, err)
	}
	first, _, _ := strings.Cut(strings.TrimSpace(string(r.Stdout)), "\n")
	return first, nil
}

// requestRemote is a request branch on origin.
type requestRemote struct {
	sha    string // "" when origin does not carry the branch
	read   bool   // origin answered
	landed bool   // the branch's work is on origin/<base>, so it may be deleted
}

// checkRequest decides whether an `r<n>` may be removed, printing the refusal.
func (u *taskUnit) checkRequest() (requestRemote, bool) {
	refused := func(what, format string, a ...any) (requestRemote, bool) {
		fmt.Fprintf(u.stdout, "REFUSED: %s — %s\n", what, gitops.Flat(fmt.Sprintf(format, a...)))
		return requestRemote{}, false
	}
	if u.live {
		if s, ok := core.Trimmed(core.Git(u.env, 0)("-C", u.path, "status", "--porcelain", "--untracked-files=all")); !ok {
			return refused(u.path, "git status failed")
		} else if s != "" {
			return refused(u.path, "uncommitted or untracked changes: %s", s)
		}
	}
	base := u.recordedBase()
	if base == "" {
		head, _ := core.Trimmed(u.git("symbolic-ref", "--quiet", "--short", "refs/remotes/origin/HEAD"))
		base = strings.TrimPrefix(head, "origin/")
	}
	landed := func(rev string) bool {
		return base != "" && u.git("merge-base", "--is-ancestor", rev, "refs/remotes/origin/"+base).Code == 0
	}

	var remote requestRemote
	// ls-remote --exit-code exits 2 when origin does not carry the branch.
	ls := u.git("ls-remote", "--exit-code", "--heads", "origin", "refs/heads/"+u.branch)
	remote.read = ls.Code == 0 || ls.Code == 2
	if ls.Code == 0 {
		remote.sha, _, _ = strings.Cut(string(ls.Stdout), "\t")
	}
	if !u.hasBranch {
		// Only origin still holds the request, so its own tip decides.
		remote.landed = remote.sha != "" && landed(remote.sha)
		return remote, true
	}
	if remote.landed = landed("refs/heads/" + u.branch); remote.landed {
		return remote, true
	}
	tip, ok := core.Trimmed(u.git("rev-parse", "--verify", "--quiet", "refs/heads/"+u.branch))
	if !ok || tip == "" || tip != remote.sha {
		return refused(u.branch, "not an ancestor of origin/%s, nor the tip of origin/%s", base, u.branch)
	}
	return remote, true
}

func (u *taskUnit) cleanRemote(remote requestRemote) bool {
	switch {
	case !remote.read:
		fmt.Fprintf(u.stdout, "REMOTE-REFUSED: origin/%s — cannot read origin\n", u.branch)
		return false
	case remote.sha == "":
		fmt.Fprintf(u.stdout, "REMOTE-GONE: origin/%s\n", u.branch)
	case !remote.landed:
		fmt.Fprintf(u.stdout, "REMOTE-KEPT: origin/%s\n", u.branch)
	default:
		if r := u.git("push", "origin", "--delete", u.branch); r.Code != 0 {
			fmt.Fprintf(u.stdout, "REMOTE-REFUSED: origin/%s — %s\n", u.branch, gitOutput(r))
			return false
		}
		fmt.Fprintf(u.stdout, "REMOTE-DELETED: origin/%s\n", u.branch)
	}
	return true
}
