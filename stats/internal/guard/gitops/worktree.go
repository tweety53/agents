package gitops

import (
	"bytes"
	"errors"
	"fmt"
	"github.com/tweety53/agents/stats/internal/guard/core"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// swpGrace is how long a SIGTERMed process has to exit before SIGKILL.
const swpGrace = 5 * time.Second

// swpKill and swpGetpgid are the signal boundary, swapped by unit tests so
// no real process is signalled.
var (
	swpKill    = syscall.Kill
	swpGetpgid = syscall.Getpgid
)

// StopProcesses stops every process whose working directory lies inside one of the worktrees,
// before the worktree is removed: a dev stack, a Gradle daemon, a dev server or a test worker
// started from a change's worktree has that worktree as its cwd; nothing else names it as theirs.
//
// Each is sent SIGTERM; one still alive after swpGrace is sent SIGKILL. The caller's own process,
// every ancestor of it (the shell running the cleanup) and every member of its process group (a
// sibling of its pipeline, `| tail -1`) are never touched.
//
// ponytail: a process the invoking shell itself backgrounded shares that group too and is spared;
// a caller stopping its own background job kills it by pid.
//
// Prints one line per process, `STOPPED: <pid> <worktree> — <command>`. It returns how many it
// stopped, or why it could not look (`lsof` missing: nothing can be found, and a cleanup is never
// blocked by this).
//
// ponytail: a Gradle daemon is reused across projects, so one started from a finished worktree
// and now serving another build dies under it; the client of that build starts a new daemon.
func StopProcesses(env core.Env, worktrees []string, stdout io.Writer) (int, string) {
	lsof, ok := core.LookPath(env, "lsof")
	if !ok {
		return 0, "lsof is not on PATH"
	}
	var roots []string
	for _, w := range worktrees {
		a := WorkspaceAbs(env, w)
		if r, err := filepath.EvalSymlinks(a); err == nil {
			a = r
		}
		roots = append(roots, filepath.Clean(a))
	}
	run := core.Runner(env)
	lr := run(core.Call{Name: lsof, Args: []string{"-nP", "-d", "cwd", "-Fpn"}})
	out := lr.Stdout
	if len(bytes.TrimSpace(out)) == 0 {
		if lr.Code != 0 {
			return 0, "lsof failed: " + lastErr(lr)
		}
		return 0, ""
	}
	skip := swpAncestors(run)
	group := syscall.Getpgrp()
	type proc struct {
		pid  int
		root string
	}
	var found []proc
	pid := 0
	for _, l := range strings.Split(string(out), "\n") {
		switch {
		case strings.HasPrefix(l, "p"):
			pid, _ = strconv.Atoi(l[1:])
			if g, err := swpGetpgid(pid); err != nil || g == group { // gone already (lsof itself), or of this pipeline
				skip[pid] = true
			}
		case strings.HasPrefix(l, "n") && pid > 0 && !skip[pid]:
			for _, r := range roots {
				if p := l[1:]; p == r || strings.HasPrefix(p, r+"/") {
					found = append(found, proc{pid, r})
					skip[pid] = true
				}
			}
		}
	}
	for _, p := range found {
		cmd := run(core.Call{Name: "ps", Args: []string{"-o", "command=", "-p", strconv.Itoa(p.pid)}})
		fmt.Fprintf(stdout, "STOPPED: %d %s — %s\n", p.pid, p.root, cut(strings.TrimSpace(string(cmd.Stdout)), 100))
		_ = swpKill(p.pid, syscall.SIGTERM)
	}
	deadline := time.Now().Add(swpGrace)
	for _, p := range found {
		for swpKill(p.pid, 0) == nil && time.Now().Before(deadline) {
			time.Sleep(50 * time.Millisecond)
		}
		if swpKill(p.pid, 0) == nil {
			_ = swpKill(p.pid, syscall.SIGKILL)
		}
	}
	return len(found), ""
}

// StopDesignProcesses stops what still runs from change name's design worktree
// (`<design clone>-worktrees/<name>`, the designer's `serve` server). The
// worktree itself stays. A project with no `design_repo` has none. Settings
// that cannot be read are reported and stop nothing: a cleanup is never
// blocked by this.
func StopDesignProcesses(env core.Env, main, name string, stdout io.Writer) {
	p, err := core.LoadProject(env, main)
	if errors.Is(err, core.ErrProjectNotConfigured) {
		return
	}
	if err != nil {
		fmt.Fprintf(stdout, "design processes not stopped: %s\n", core.Sanitize(err.Error()))
		return
	}
	v := p.VisualVerification
	if v == nil || v.DesignRepo == nil || v.DesignRepo.Path == "" {
		return
	}
	clone := v.DesignRepo.Path
	if !filepath.IsAbs(clone) {
		clone = filepath.Join(main, clone)
	}
	StopProcesses(env, []string{filepath.Join(clone+"-worktrees", name)}, stdout)
}

// swpAncestors is this process and every ancestor of it.
func swpAncestors(run func(core.Call) core.Result) map[int]bool {
	skip := map[int]bool{}
	for pid := os.Getpid(); pid > 1 && !skip[pid]; {
		skip[pid] = true
		r := run(core.Call{Name: "ps", Args: []string{"-o", "ppid=", "-p", strconv.Itoa(pid)}})
		if r.Code != 0 {
			break
		}
		pid, _ = strconv.Atoi(strings.TrimSpace(string(r.Stdout)))
	}
	return skip
}

// lastErr is why r failed: its start error, else its exit status.
func lastErr(r core.Result) string {
	if r.Err != nil {
		return r.Err.Error()
	}
	return fmt.Sprintf("exit status %d", r.Code)
}

func cut(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

// flow-guard kickoff-worktree [-C <dir>] [--create-base] <project> <name> [<base>] — /flow's
// kickoff worktree step, in order, in one call.
//
// <base> is a bare branch name the change is cut from and lands on instead of origin/HEAD's;
// it is written as `branch.flow/<name>.flowBase` for resolve-base-branch. A name failing
// resolve-base-branch's validation, or starting with a configured remote's name and `/`, is
// exit 2. An origin/<base> this origin lacks is exit 2, unless --create-base (the operator asked
// for it) first pushes it from the default branch (one stderr line).
//
// -C <dir> names the change's project as `flow state` resolves it (default <project>), so a
// worktree of another repository joins the change's existing record; with <base> omitted it
// is cut from the base recorded on the change's own worktree branch (an explicit <base> wins).
//
//  0. `flow` must be on PATH: a worktree step 2 could not persist is never created.
//  2. `git fetch origin`; `git worktree add <project>-worktrees/<name>` on flow/<name>,
//     tracking origin/flow/<name> when it exists (which must descend from origin/<base>),
//     else `-b --no-track` from origin/<base> or origin/HEAD's branch, never HEAD. The merge base is the
//     new worktree's HEAD, persisted at once by `flow state add-worktree` (its failure,
//     or the flowBase write's, removes the worktree and any branch this run created); then
//     `flow-guard ignore-scratch <worktree>` (its exit 1 stops the run).
//  3. `worktree_setup`'s lines run in order from the worktree root (KickoffSetup).
//  4. `git -C <worktree> push -u origin flow/<name>`.
//
// stdout on success: `worktree: <path>`, `merge-base: <sha>`. Exit 0 done; 1 a step stopped the run (its output relayed; the worktree
// already persisted when step 2 got that far); 2 usage, no `flow`, no resolvable default branch,
// settings that cannot be read, or an unresolvable path.
func init() {
	core.Registry["kickoff-worktree"] = kickoffWorktree
}

// runCombined runs name args in dir (env.Dir when empty) through env.Exec
// and returns its exit code and combined output.
func runCombined(env core.Env, dir, name string, args ...string) (int, string) {
	if dir == "" {
		dir = env.Dir
	}
	r := core.Runner(env)(core.Call{Name: name, Args: args, Dir: dir, Combined: true})
	return r.Code, string(r.Stdout)
}

// Stdout runs name args like runCombined but returns stdout alone on exit 0, so
// a list a command prints is never mixed with its stderr diagnostics; on a
// failure the output is both streams, for the message.
func Stdout(env core.Env, dir, name string, args ...string) (int, string) {
	if dir == "" {
		dir = env.Dir
	}
	r := core.Runner(env)(core.Call{Name: name, Args: args, Dir: dir})
	if r.Code != 0 {
		return r.Code, string(r.Stdout) + string(r.Stderr)
	}
	return r.Code, string(r.Stdout)
}

// CommittedSettings is root's settings at HEAD (core.LoadProjectHead), empty
// when the project has none. The loader's warning goes to stderr under self,
// the calling guard. An error's message can quote the file: print it through
// core.Sanitize.
func CommittedSettings(env core.Env, root, key, self string, stderr io.Writer) (*core.Project, error) {
	p, warning, err := core.LoadProjectHead(env, root, key)
	if warning != "" {
		fmt.Fprintf(stderr, "%s: WARNING: %s\n", self, core.Sanitize(warning))
	}
	if errors.Is(err, core.ErrProjectNotConfigured) {
		return &core.Project{}, nil
	}
	return p, err
}

func kickoffWorktree(args []string, env core.Env, stdout, stderr io.Writer) int {
	const self = "kickoff-worktree"
	const usage = "usage: flow-guard kickoff-worktree [-C <dir>] [--create-base] <project> <name> [<base>]\n"
	stateDir, createBase := "", false
	for len(args) > 0 {
		if args[0] == "--create-base" {
			createBase, args = true, args[1:]
		} else if args[0] == "-C" && len(args) > 1 && args[1] != "" {
			stateDir, args = core.Abs(env, args[1]), args[2:]
		} else {
			break
		}
	}
	if len(args) < 2 || len(args) > 3 || args[0] == "" || args[1] == "" || (len(args) == 3 && args[2] == "") {
		fmt.Fprint(stderr, usage)
		core.Reason(env, "usage")
		return 2
	}
	project, name := core.Abs(env, args[0]), args[1]
	if stateDir == "" {
		stateDir = project
	}
	// An optional base names the branch the change is cut from and lands
	// on; it flows into refs and a git config value, so it passes the
	// name validation resolve-base-branch applies.
	base := ""
	if len(args) == 3 {
		base = args[2]
	}
	git, ok := core.ResolveGit(env, self, stderr)
	if !ok {
		core.Reason(env, "git-unresolved")
		return 2
	}
	// A repository joining the change (-C names another project) with no
	// <base> takes the base the change's own worktree branch recorded.
	inherited := false
	if base == "" && stateDir != project {
		r := core.Runner(env)(core.Call{Name: git, Args: []string{"-C", stateDir, "config", "--get", "branch." + core.ChangeBranch(name) + ".flowBase"}, Dir: env.Dir})
		switch {
		case r.Err == nil && r.Code == 0:
			base, inherited = strings.TrimSpace(string(r.Stdout)), true
		case r.Err == nil && r.Code == 1: // unset: the peer's default branch, as for any change with no recorded base
		default:
			fmt.Fprintf(stderr, "%s: cannot read the change's recorded base in %s — pass <base> explicitly\n", self, stateDir)
			core.Reason(env, "recorded-base-unreadable")
			return 2
		}
	}
	if base != "" {
		for i := 0; i < len(base); i++ {
			if !rbbNameByte(base[i], i > 0) {
				fmt.Fprintf(stderr, "%s: the base branch name is invalid\n", self)
				core.Reason(env, "base-branch-name-is-invalid")
				return 2
			}
		}
	}
	// Before step 1: a worktree step 2 could not persist is never created.
	flow, ok := core.LookPath(env, "flow")
	if !ok {
		fmt.Fprintf(stderr, "%s: no flow binary on PATH — step 2 could not persist the worktree, so none is created\n", self)
		core.Reason(env, "no-flow-binary-on-path")
		return 2
	}
	relay := func(id string, rc int, out string) int {
		core.Reason(env, id)
		fmt.Fprint(stderr, out)
		return rc
	}

	// 2. Fetch, add in one of two forms, persist before anything else runs.
	// The worktree lives beside the main checkout's physical path, outside the repository, so nothing
	// needs ignoring; `git worktree add` creates the root on first use.
	physical, err := filepath.EvalSymlinks(project)
	if err != nil {
		fmt.Fprintf(stderr, "%s: cannot resolve %s: %v\n", self, project, err)
		core.Reason(env, "cannot-resolve")
		return 2
	}
	branch := core.ChangeBranch(name)
	wt := filepath.Join(core.SiblingRoot(physical), name)
	if rc, out := runCombined(env, "", git, "-C", project, "fetch", "origin"); rc != 0 {
		return relay("fetch-failed", 1, out)
	}
	// The default branch by name, never HEAD: the main checkout may be on
	// any branch and is never moved.
	defaultBranch := func() (string, bool) {
		rc, out := runCombined(env, "", git, "-C", project, "symbolic-ref", "--short", "refs/remotes/origin/HEAD")
		if rc != 0 {
			fmt.Fprintf(stderr, "%s: cannot resolve the default branch — refs/remotes/origin/HEAD is unset (git remote set-head origin --auto)\n", self)
			return "", false
		}
		return strings.TrimSpace(out), true
	}
	// A base this origin lacks is created from its default branch only when
	// the operator asked (--create-base), so every repository of the change
	// records the same base.
	if base != "" {
		if rc, _ := runCombined(env, "", git, "-C", project, "rev-parse", "-q", "--verify", "refs/remotes/origin/"+base); rc != 0 {
			// A missing base carrying a remote prefix was meant as that
			// remote's branch, never one to create as origin/<remote>/<branch>.
			rc, out := Stdout(env, "", git, "-C", project, "remote")
			if rc != 0 {
				return relay("remote-list-failed", 1, out)
			}
			for _, r := range strings.Fields(out) {
				if bare, ok := strings.CutPrefix(base, r+"/"); ok {
					fmt.Fprintf(stderr, "%s: <base> %s starts with the remote name %s and origin/%s does not exist — pass the bare branch name %s\n", self, base, r, base, bare)
					core.Reason(env, "base-has-remote-prefix")
					return 2
				}
			}
			if !createBase {
				src := ""
				if inherited {
					src = " (the base is the change's recorded flowBase; an explicit <base> overrides it)"
				}
				fmt.Fprintf(stderr, "%s: origin/%s does not exist in %s%s — check the branch name; pass --create-base only when the operator asked to create it from the default branch\n", self, base, project, src)
				core.Reason(env, "base-missing-on-origin")
				return 2
			}
			def, ok := defaultBranch()
			if !ok {
				core.Reason(env, "default-branch-unresolved")
				return 2
			}
			if rc, out := runCombined(env, "", git, "-C", project, "push", "origin", "refs/remotes/"+def+":refs/heads/"+base); rc != 0 {
				return relay("base-push-failed", 1, out)
			}
			if rc, out := runCombined(env, "", git, "-C", project, "fetch", "origin", base); rc != 0 {
				return relay("fetch-failed", 1, out)
			}
			fmt.Fprintf(stderr, "%s: origin/%s did not exist in %s — created it from %s\n", self, base, project, def)
		}
	}
	add := []string{"-C", project, "worktree", "add", wt, branch}
	created := false
	if rc, _ := runCombined(env, "", git, "-C", project, "rev-parse", "-q", "--verify", "origin/"+branch); rc != 0 {
		start := "origin/" + base
		if base == "" {
			def, ok := defaultBranch()
			if !ok {
				core.Reason(env, "default-branch-unresolved")
				return 2
			}
			start = def
		}
		// --no-track: a bare `git push` from the new branch never lands on the base.
		add = []string{"-C", project, "worktree", "add", "--no-track", wt, "-b", branch, start}
		created = true
	} else if base != "" {
		// Resuming a pushed branch: it must already sit on <base>, or
		// flowBase would record a base the branch was never cut from.
		if rc, _ := runCombined(env, "", git, "-C", project, "merge-base", "--is-ancestor", "origin/"+base, "origin/"+branch); rc != 0 {
			fmt.Fprintf(stderr, "%s: origin/%s does not descend from origin/%s in %s — stop and ask the operator: rebase it with git rebase --onto origin/%s <its merge base> %s and push, then re-run\n", self, branch, base, project, base, branch)
			core.Reason(env, "branch-not-cut-from-base")
			return 1
		}
	}
	if rc, out := runCombined(env, "", git, add...); rc != 0 {
		return relay("worktree-add-failed", 1, out)
	}
	rc, out := runCombined(env, "", git, "-C", wt, "rev-parse", "HEAD")
	if rc != 0 {
		return relay("head-unresolved", 1, out)
	}
	mergeBase := strings.TrimSpace(out)
	// rollback removes the worktree and the branch this run created, so a
	// failure before the worktree is recorded never blocks a re-run.
	rollback := func(id string, out string) int {
		runCombined(env, "", git, "-C", project, "worktree", "remove", "--force", wt)
		if created {
			runCombined(env, "", git, "-C", project, "branch", "-D", branch)
		}
		return relay(id, 1, out)
	}
	if rc, out := runCombined(env, "", flow, "state", "add-worktree", "-C", stateDir, name, wt, mergeBase); rc != 0 {
		return rollback("state-add-worktree-failed", out)
	}
	// Recorded on the branch, so resolve-base-branch and every guard it
	// feeds land the change back on <base> rather than on origin/HEAD.
	if base != "" {
		if rc, out := runCombined(env, "", git, "-C", wt, "config", "branch."+branch+".flowBase", base); rc != 0 {
			return rollback("config-write-failed", out)
		}
	}
	// The session's scratch never rides along in a commit (kan-1081
	// self-review, F2); its line goes to stderr, so stdout keeps its two.
	if ignoreScratch([]string{wt}, env, stderr, stderr) != 0 {
		core.Reason(env, "ignore-scratch-failed")
		return 1
	}

	// 3. The project's worktree setup, line by line, in order.
	if rc := KickoffSetup(env, wt, self, stderr); rc != 0 {
		return rc
	}

	// 4. The branch exists on the remote from its first minute.
	if rc, out := runCombined(env, "", git, "-C", wt, "push", "-u", "origin", branch); rc != 0 {
		return relay("push-failed", 1, out)
	}
	fmt.Fprintf(stdout, "worktree: %s\nmerge-base: %s\n", wt, mergeBase)
	return 0
}

// KickoffSetup runs the lines of wt's `worktree_setup` commands, each on its
// own, in order, from wt: 0 done or none declared, 1 a command failed (named,
// its output relayed), 2 the settings cannot be read, and nothing ran.
func KickoffSetup(env core.Env, wt, self string, stderr io.Writer) int {
	p, err := CommittedSettings(env, wt, "worktree_setup", self, stderr)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %s\n", self, core.Sanitize(err.Error()))
		core.Reason(env, "project-settings-refused")
		return 2
	}
	if p.WorktreeSetup == nil || strings.TrimSpace(string(p.WorktreeSetup.Commands)) == "" {
		fmt.Fprintf(stderr, "%s: no worktree_setup declared — skipped\n", self)
		return 0
	}
	for c := range strings.Lines(string(p.WorktreeSetup.Commands)) {
		c = strings.TrimSuffix(c, "\n")
		if strings.TrimSpace(c) == "" {
			continue
		}
		if rc, cout := runCombined(env, wt, "bash", "-c", c); rc != 0 {
			fmt.Fprintf(stderr, "%s: worktree setup command failed (exit %d): %s\n", self, rc, core.Sanitize(c))
			fmt.Fprint(stderr, cout)
			core.Reason(env, "worktree-setup-command-failed")
			return 1
		}
	}
	return 0
}

// twRun runs name args in env.Dir, as the fence's shell ran it, with stdin
// piped in; a failure carries the command's stderr.
func twRun(env core.Env, stdin []byte, name string, args ...string) ([]byte, error) {
	if p, ok := core.LookPath(env, name); ok {
		name = p
	}
	r := core.Runner(env)(core.Call{Name: name, Args: args, Dir: env.Dir, Stdin: bytes.NewReader(stdin)})
	if r.Code != 0 || r.Err != nil {
		err := r.Err
		if err == nil {
			err = fmt.Errorf("exit status %d", r.Code)
		}
		return r.Stdout, fmt.Errorf("%s %s: %v: %s", filepath.Base(name), strings.Join(args, " "), err, strings.TrimSpace(string(r.Stderr)))
	}
	return r.Stdout, nil
}

// twDropCopyBranch deletes the copy's flow-copy/<basename> branch when it
// exists; a copy made detached, before F14, has none.
func twDropCopyBranch(env core.Env, wt, cp string) error {
	ref := "refs/heads/flow-copy/" + filepath.Base(cp)
	if _, err := twRun(env, nil, "git", "-C", wt, "rev-parse", "--verify", "-q", ref); err != nil {
		return nil
	}
	_, err := twRun(env, nil, "git", "-C", wt, "branch", "-D", "flow-copy/"+filepath.Base(cp))
	return err
}

// WorkspaceAbs is p resolved against the working directory. The empty path names nothing.
func WorkspaceAbs(env core.Env, p string) string {
	if p == "" || strings.HasPrefix(p, "/") {
		return p
	}
	return env.Dir + "/" + p
}

// changeWorktrees reads `git worktree list --porcelain` output: the
// worktrees checked out on refs/heads/<name>, and the detached or
// flow-copy/-branched mutation copies of that change's apply worktree (ccMutationCopy) and its
// task worktrees on `<name>-t<id>` (TaskBranches), each
// in git's listed order. remove-change-worktrees removes them.
//
// The path is the whole rest of the `worktree ` line, never a
// whitespace-split field: `worktree list --porcelain` emits the path raw, so
// a worktree under a TMPDIR or a home directory containing a space is
// truncated at the first one by a field reference, and the operator is then
// sent to a path that does not exist. The branch is a ref name and cannot
// contain a space, so its first field is right for it — and the comparison
// is for EQUALITY, so a neighbouring change's <name>-something is
// not taken for this change's worktree.
func ChangeWorktrees(porcelain []byte, name string) (wts, copies []string) {
	wt := ""
	for _, l := range strings.Split(string(porcelain), "\n") {
		if p, ok := strings.CutPrefix(l, "worktree "); ok {
			wt = p
		} else if b, ok := strings.CutPrefix(l, "branch "); ok {
			if f := strings.Fields(b); len(f) > 0 && f[0] == "refs/heads/"+core.ChangeBranch(name) {
				wts = append(wts, wt)
			} else if len(f) > 0 && len(TaskBranches(strings.TrimPrefix(f[0], "refs/heads/"), name)) == 1 {
				copies = append(copies, wt)
			} else if len(f) > 0 && f[0] == "refs/heads/flow-copy/"+wt[strings.LastIndex(wt, "/")+1:] && ccMutationCopy(wt, name) {
				copies = append(copies, wt)
			}
		} else if l == "detached" && ccMutationCopy(wt, name) {
			copies = append(copies, wt)
		}
	}
	return wts, copies
}

// ccMutationCopy reports whether path is a throwaway copy of change name's
// apply worktree: a reviewer's
// `<worktree>-mutation-<round>` (kan-1037), matched on the path's last
// element as `<name>-mutation-` followed by digits and nothing else. The
// caller only
// asks for an entry that is DETACHED or on `refs/heads/flow-copy/<its path's
// last element>` -- a copy is created on that branch (kan-1090 self-review,
// F14), one made before that detached -- so a change actually named
// `<name>-mutation-3`, whose apply worktree carries that branch, is
// never read as this change's copy. The path is read from git's
// own worktree list, never guessed from a layout.
func ccMutationCopy(path, name string) bool {
	base := path[strings.LastIndex(path, "/")+1:]
	g, ok := strings.CutPrefix(base, name+"-mutation-")
	return ok && g != "" && strings.Trim(g, "0123456789") == ""
}

// TaskBranches is the change name's task branches (`<name>-t<id>`, one per task
// worktree) among refs, one short branch name per line.
func TaskBranches(refs, name string) []string {
	var out []string
	for _, b := range strings.Split(refs, "\n") {
		if id, ok := strings.CutPrefix(b, name+"-t"); ok && id != "" && strings.Trim(id, "0123456789") == "" {
			out = append(out, b)
		}
	}
	return out
}

// WorkspaceID derives a short deterministic workspace identifier from a change
// or branch name: ASCII-lowercased, non-alphanumeric bytes folded to `-`,
// trimmed to at most 12 chars on a `-` boundary, plus a 4-hex sha256 suffix of
// the original name.
func WorkspaceID(name string) string {
	b := []byte(core.ASCIILower(name))
	for i, c := range b {
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') {
			b[i] = '-'
		}
	}
	prefix := string(b)
	for len(prefix) > 12 && strings.Contains(prefix, "-") {
		prefix = prefix[:strings.LastIndex(prefix, "-")]
	}
	prefix = strings.TrimRight(prefix[:min(12, len(prefix))], "-")
	return prefix + "-" + core.Sha256Hex(name)[:4]
}
