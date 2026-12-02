package gitops

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/tweety53/agents/stats/internal/guard/core"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// flow-guard stop-worktree-processes <worktree>... — stop every process whose working directory
// lies inside one of the worktrees, before the worktree is removed (KAN-1156: a finished change's
// backend jars and Gradle daemons kept ~6 GB resident for a day and a half). A dev stack, a Gradle
// daemon, a dev server, a test worker started from a change's worktree has that worktree as its
// cwd; nothing else names it as theirs.
//
// Each is sent SIGTERM; one still alive after swpGrace is sent SIGKILL. This guard's own process,
// every ancestor of it (the shell running the cleanup) and every member of its process group (a
// sibling of its pipeline, `| tail -1`) are never touched.
//
// ponytail: a process the invoking shell itself backgrounded shares that group too and is spared;
// a caller stopping its own background job kills it by pid.
//
// Prints one line per process, `STOPPED: <pid> <worktree> — <command>`, then
// `STOP-WORKTREE-PROCESSES-OK: <n> stopped`. Exit 0 always for a stoppable or absent process,
// including `lsof` missing (`STOP-WORKTREE-PROCESSES-NA: lsof is not on PATH`: nothing can be
// found, and a cleanup is never blocked by this); 2 a usage error.
//
// ponytail: a Gradle daemon is reused across projects, so one started from a finished worktree
// and now serving another build dies under it; the client of that build starts a new daemon.
func init() { core.Registry["stop-worktree-processes"] = stopWorktreeProcesses }

// swpGrace is how long a SIGTERMed process has to exit before SIGKILL.
const swpGrace = 5 * time.Second

func stopWorktreeProcesses(args []string, env core.Env, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		core.Reason(env, "usage")
		fmt.Fprintln(stderr, "usage: flow-guard stop-worktree-processes <worktree>...")
		return 2
	}
	n, na := StopProcesses(env, args, stdout)
	if na != "" {
		fmt.Fprintln(stdout, "STOP-WORKTREE-PROCESSES-NA: "+na)
		return 0
	}
	fmt.Fprintf(stdout, "STOP-WORKTREE-PROCESSES-OK: %d stopped\n", n)
	return 0
}

// StopProcesses stops the processes inside the worktrees and returns how many it stopped, or why it could not look.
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
	out, err := exec.Command(lsof, "-nP", "-d", "cwd", "-Fpn").Output()
	if len(bytes.TrimSpace(out)) == 0 {
		if err != nil {
			return 0, "lsof failed: " + err.Error()
		}
		return 0, ""
	}
	skip := swpAncestors()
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
			if g, err := syscall.Getpgid(pid); err != nil || g == group { // gone already (lsof itself), or of this pipeline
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
		cmd, _ := exec.Command("ps", "-o", "command=", "-p", strconv.Itoa(p.pid)).Output()
		fmt.Fprintf(stdout, "STOPPED: %d %s — %s\n", p.pid, p.root, cut(strings.TrimSpace(string(cmd)), 100))
		_ = syscall.Kill(p.pid, syscall.SIGTERM)
	}
	deadline := time.Now().Add(swpGrace)
	for _, p := range found {
		for syscall.Kill(p.pid, 0) == nil && time.Now().Before(deadline) {
			time.Sleep(50 * time.Millisecond)
		}
		if syscall.Kill(p.pid, 0) == nil {
			_ = syscall.Kill(p.pid, syscall.SIGKILL)
		}
	}
	return len(found), ""
}

// swpAncestors is this process and every ancestor of it.
func swpAncestors() map[int]bool {
	skip := map[int]bool{}
	for pid := os.Getpid(); pid > 1 && !skip[pid]; {
		skip[pid] = true
		out, err := exec.Command("ps", "-o", "ppid=", "-p", strconv.Itoa(pid)).Output()
		if err != nil {
			break
		}
		pid, _ = strconv.Atoi(strings.TrimSpace(string(out)))
	}
	return skip
}

func cut(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

// flow-guard kickoff-worktree [--from <worktree>] <project> <name> [<base>] — /flow's kickoff
// worktree step (skills/flow/plan.md **1. Kickoff**), in order, in one call.
//
// <base> names the branch the change is cut from and lands on instead of origin/HEAD's; an
// origin/<base> this origin lacks is first pushed from its default branch (one stderr line), so
// every repository of the change records the same base, written as
// `branch.spectre/<name>.flowBase` for resolve-base-branch. A name failing resolve-base-branch's
// validation is exit 2.
//
// --from <worktree> names one of the change's existing worktrees, for a worktree added after
// kickoff: with no <base> the base is that worktree's recorded flowBase (none: the default
// branch, no flowBase written), and the state record is found through it. When
// `<worktree>/spectre/changes/<name>/` exists, the new repository's `spectre/peers` name is
// resolved before anything is cut (undeclared or unreadable: exit 2, nothing added), and after
// step 4 `link.md` there gets a `## Merge order` naming every repository the state record holds,
// in `spectre/peers` order: a new file lists `.` first, then the names, an existing section gets each
// missing name appended, numbered, nothing reordered; a file with no such section is left alone.
// It is never committed.
//
//  0. `flow` must be on PATH: a worktree step 2 could not persist is never created.
//  2. `git fetch origin`; `git worktree add <project>-worktrees/<name>` on spectre/<name>,
//     tracking origin/spectre/<name> when it exists (which must descend from origin/<base>),
//     else `-b` from origin/<base> or origin/HEAD's branch, never HEAD. The merge base is the
//     new worktree's HEAD, persisted at once by `flow state add-worktree`; then
//     `flow-guard ignore-scratch <worktree>` (its exit 1 stops the run).
//  3. `## worktree setup`'s fenced lines run in order from the worktree root (KickoffSetup).
//  4. `git -C <worktree> push -u origin spectre/<name>`.
//
// stdout on success: `worktree: <path>`, `merge-base: <sha>`, then `merge-order: <link.md>`
// when that file changed. Exit 0 done; 1 a step stopped the run (its output relayed; the worktree
// already persisted when step 2 got that far); 2 usage, no `flow`, no resolvable default branch,
// project-get cannot answer, or an unresolvable path.
func init() {
	core.Registry["kickoff-worktree"] = kickoffWorktree
}

// Stdout runs name args like RunCombined but returns stdout alone on exit 0, so
// a list a command prints is never mixed with its stderr diagnostics; on a
// failure the output is both streams, for the message.
func Stdout(env core.Env, dir, name string, args ...string) (int, string) {
	cmd := exec.Command(name, args...)
	cmd.Dir = env.Dir
	if dir != "" {
		cmd.Dir = dir
	}
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	rc := core.ExitCode(cmd.Run())
	if rc != 0 {
		return rc, out.String() + errb.String()
	}
	return rc, out.String()
}

// Fenced is every line inside a ``` fence of body, in order: the commands
// of a `## worktree setup` section, never its fence markers or prose.
func Fenced(body string) []string {
	var cmds []string
	in := false
	for _, l := range strings.Split(body, "\n") {
		if strings.HasPrefix(strings.TrimSpace(l), "```") {
			in = !in
			continue
		}
		if in && strings.TrimSpace(l) != "" {
			cmds = append(cmds, l)
		}
	}
	return cmds
}

func kickoffWorktree(args []string, env core.Env, stdout, stderr io.Writer) int {
	const self = "kickoff-worktree"
	const usage = "usage: flow-guard kickoff-worktree [--from <worktree>] <project> <name> [<base>]\n"
	// --from names this change's existing worktree: the base defaults to the
	// flowBase it records, and the state record is found through it.
	from := ""
	if len(args) > 0 && args[0] == "--from" {
		if len(args) < 2 || args[1] == "" {
			fmt.Fprint(stderr, usage)
			core.Reason(env, "usage")
			return 2
		}
		from, args = core.Abs(env, args[1]), args[2:]
	}
	if len(args) < 2 || len(args) > 3 || args[0] == "" || args[1] == "" || (len(args) == 3 && args[2] == "") {
		fmt.Fprint(stderr, usage)
		core.Reason(env, "usage")
		return 2
	}
	project, name := core.Abs(env, args[0]), args[1]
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
	if base == "" && from != "" {
		// Outside a repository `config --get` still reads the global config
		// and exits 1, so the worktree is checked first.
		if rc, _ := core.RunCombined(env, "", git, "-C", from, "rev-parse", "--git-dir"); rc != 0 {
			fmt.Fprintf(stderr, "%s: --from %s is not a git worktree — cannot read its base, so none is added\n", self, from)
			core.Reason(env, "from-not-a-worktree")
			return 2
		}
		// Exit 1 is no flowBase: the default branch, as without --from; any
		// other failure cannot answer the base.
		switch rc, out := core.RunCombined(env, "", git, "-C", from, "config", "--get", "branch.spectre/"+name+".flowBase"); rc {
		case 0:
			base = strings.TrimSpace(out)
		case 1:
		default:
			fmt.Fprint(stderr, out)
			core.Reason(env, "base-branch-unresolved")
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
	// sr15 (kan-1017): with --from and the change's directory in that
	// worktree, the new repository's name in its spectre/peers is resolved
	// before anything is cut — a repository the file does not declare stops
	// here, nothing added or recorded.
	link, peerName := "", ""
	if from != "" && core.IsDir(filepath.Join(from, "spectre/changes", name)) {
		link = filepath.Join(from, "spectre/changes", name, "link.md")
		var msg string
		if peerName, msg = kwPeerName(env, git, from, project); msg != "" {
			fmt.Fprintf(stderr, "%s: %s — cannot write %s's merge order, so no worktree is added\n", self, msg, link)
			core.Reason(env, "peer-name-unresolved")
			return 2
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
	branch := "spectre/" + name
	wt := filepath.Join(core.SiblingRoot(physical), name)
	if rc, out := core.RunCombined(env, "", git, "-C", project, "fetch", "origin"); rc != 0 {
		return relay("fetch-failed", 1, out)
	}
	// The default branch by name, never HEAD: the main checkout may be on
	// any branch and is never moved.
	defaultBranch := func() (string, bool) {
		rc, out := core.RunCombined(env, "", git, "-C", project, "symbolic-ref", "--short", "refs/remotes/origin/HEAD")
		if rc != 0 {
			fmt.Fprintf(stderr, "%s: cannot resolve the default branch — refs/remotes/origin/HEAD is unset (git remote set-head origin --auto)\n", self)
			return "", false
		}
		return strings.TrimSpace(out), true
	}
	// A base this origin lacks is created from its default branch, so every
	// repository of the change records the same base.
	if base != "" {
		if rc, _ := core.RunCombined(env, "", git, "-C", project, "rev-parse", "-q", "--verify", "refs/remotes/origin/"+base); rc != 0 {
			def, ok := defaultBranch()
			if !ok {
				core.Reason(env, "default-branch-unresolved")
				return 2
			}
			if rc, out := core.RunCombined(env, "", git, "-C", project, "push", "origin", "refs/remotes/"+def+":refs/heads/"+base); rc != 0 {
				return relay("base-push-failed", 1, out)
			}
			if rc, out := core.RunCombined(env, "", git, "-C", project, "fetch", "origin", base); rc != 0 {
				return relay("fetch-failed", 1, out)
			}
			fmt.Fprintf(stderr, "%s: origin/%s did not exist in %s — created it from %s\n", self, base, project, def)
		}
	}
	add := []string{"-C", project, "worktree", "add", wt, branch}
	if rc, _ := core.RunCombined(env, "", git, "-C", project, "rev-parse", "-q", "--verify", "origin/"+branch); rc != 0 {
		start := "origin/" + base
		if base == "" {
			def, ok := defaultBranch()
			if !ok {
				core.Reason(env, "default-branch-unresolved")
				return 2
			}
			start = def
		}
		add = []string{"-C", project, "worktree", "add", wt, "-b", branch, start}
	} else if base != "" {
		// Resuming a pushed branch: it must already sit on <base>, or
		// flowBase would record a base the branch was never cut from.
		if rc, _ := core.RunCombined(env, "", git, "-C", project, "merge-base", "--is-ancestor", "origin/"+base, "origin/"+branch); rc != 0 {
			fmt.Fprintf(stderr, "%s: origin/%s does not descend from origin/%s in %s — stop and ask the operator: rebase it with git rebase --onto origin/%s <its merge base> %s and push, then re-run\n", self, branch, base, project, base, branch)
			core.Reason(env, "branch-not-cut-from-base")
			return 1
		}
	}
	if rc, out := core.RunCombined(env, "", git, add...); rc != 0 {
		return relay("worktree-add-failed", 1, out)
	}
	rc, out := core.RunCombined(env, "", git, "-C", wt, "rev-parse", "HEAD")
	if rc != 0 {
		return relay("head-unresolved", 1, out)
	}
	mergeBase := strings.TrimSpace(out)
	stateDir := project
	if from != "" {
		stateDir = from
	}
	if rc, out := core.RunCombined(env, "", flow, "state", "add-worktree", "-C", stateDir, name, wt, mergeBase); rc != 0 {
		return relay("state-add-worktree-failed", 1, out)
	}
	// Recorded on the branch, so resolve-base-branch and every guard it
	// feeds land the change back on <base> rather than on origin/HEAD.
	if base != "" {
		if rc, out := core.RunCombined(env, "", git, "-C", wt, "config", "branch."+branch+".flowBase", base); rc != 0 {
			return relay("config-write-failed", 1, out)
		}
	}
	// The session's scratch never rides along in a commit (kan-1081
	// self-review, F2); its line goes to stderr, so stdout keeps its two.
	if ignoreScratch([]string{wt}, env, stderr, stderr) != 0 {
		core.Reason(env, "ignore-scratch-failed")
		return 1
	}

	// 3. The project's worktree setup, fenced lines only, in order.
	if rc := KickoffSetup(env, wt, self, stderr); rc != 0 {
		return rc
	}

	// 4. The branch exists on the remote from its first minute.
	if rc, out := core.RunCombined(env, "", git, "-C", wt, "push", "-u", "origin", branch); rc != 0 {
		return relay("push-failed", 1, out)
	}
	fmt.Fprintf(stdout, "worktree: %s\nmerge-base: %s\n", wt, mergeBase)
	if link != "" {
		// Every repository the state record holds is listed, not only the
		// one added now: a worktree added before the change directory
		// existed would otherwise be left out of the merge order.
		names := kwRecordedPeers(env, git, flow, from, name)
		if !slices.Contains(names, peerName) {
			names = append(names, peerName)
		}
		changed := false
		for _, n := range names {
			wrote, err := kwMergeOrder(link, n)
			if err != nil {
				fmt.Fprintf(stderr, "%s: cannot write %s: %v\n", self, link, err)
				core.Reason(env, "cannot-write")
				return 1
			}
			changed = changed || wrote
		}
		if changed {
			fmt.Fprintf(stdout, "merge-order: %s\n", link)
		}
	}
	return 0
}

// kwRecordedPeers is the spectre/peers name of every worktree from's state
// record holds for name, in spectre/peers order; from's own repository and a
// worktree no peer names are skipped. A record that cannot be read yields
// none.
func kwRecordedPeers(env core.Env, git, flow, from, name string) []string {
	// stdout alone: a fallback warning on stderr is not part of the record.
	get := exec.Command(flow, "state", "get", "-C", from, name)
	get.Dir = env.Dir
	out, err := get.Output()
	if err != nil {
		return nil
	}
	var rec struct {
		Worktrees map[string]json.RawMessage `json:"worktrees"`
	}
	if json.Unmarshal(out, &rec) != nil {
		return nil
	}
	peers, own, msg := kwPeers(env, git, from)
	if msg != "" {
		return nil
	}
	held := map[string]bool{}
	for wt := range rec.Worktrees {
		rc, out := core.RunCombined(env, "", git, "-C", wt, "rev-parse", "--path-format=absolute", "--git-common-dir")
		if rc != 0 {
			continue
		}
		if m := kwReal(filepath.Dir(strings.TrimSpace(out))); m != own {
			held[m] = true
		}
	}
	var names []string
	for _, p := range peers {
		if held[p[1]] {
			names = append(names, p[0])
		}
	}
	return names
}

// kwReal is p with symlinks resolved, or cleaned when it cannot be.
func kwReal(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	return filepath.Clean(p)
}

// kwPeers is from's spectre/peers as {name, resolved path} pairs in file
// order, and from's own main checkout, resolved. A non-empty message is why
// they cannot be read.
func kwPeers(env core.Env, git, from string) ([][2]string, string, string) {
	body, err := os.ReadFile(filepath.Join(from, "spectre/peers"))
	if err != nil {
		return nil, "", "cannot read " + filepath.Join(from, "spectre/peers")
	}
	rc, out := core.RunCombined(env, "", git, "-C", from, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if rc != 0 {
		return nil, "", "cannot resolve " + from + "'s main checkout"
	}
	main := filepath.Dir(strings.TrimSpace(out))
	var peers [][2]string
	for _, line := range strings.Split(string(body), "\n") {
		f := strings.Fields(line)
		if len(f) != 2 {
			continue
		}
		p := f[1]
		if !filepath.IsAbs(p) {
			p = filepath.Join(main, p)
		}
		peers = append(peers, [2]string{f[0], kwReal(p)})
	}
	return peers, kwReal(main), ""
}

// kwPeerName is project's name in from's spectre/peers: one `<name> <path>`
// line per peer, the path relative to from's main checkout. A non-empty
// message is why it cannot be named.
func kwPeerName(env core.Env, git, from, project string) (string, string) {
	peers, _, msg := kwPeers(env, git, from)
	if msg != "" {
		return "", msg
	}
	want := kwReal(project)
	for _, p := range peers {
		if p[1] == want {
			return p[0], ""
		}
	}
	return "", filepath.Join(from, "spectre/peers") + " declares no entry for " + project
}

// kwMergeOrder writes link with `## Merge order` naming `.` then peer, or
// appends peer as the next numbered entry of an existing section that lacks
// it; a file holding no such section is left alone. wrote is whether the
// file changed.
func kwMergeOrder(link, peer string) (bool, error) {
	entry := "`" + peer + "`"
	body, err := os.ReadFile(link)
	if errors.Is(err, fs.ErrNotExist) {
		return true, os.WriteFile(link, []byte("## Merge order\n\n1. `.`\n2. "+entry+"\n"), 0o644)
	}
	if err != nil {
		return false, err
	}
	lines := strings.Split(string(body), "\n")
	in, last, n := false, -1, 0
	for i, l := range lines {
		if strings.HasPrefix(l, "## ") {
			if in {
				break
			}
			in = strings.TrimSpace(l) == "## Merge order"
			continue
		}
		if num, rest, ok := strings.Cut(l, ". "); in && ok {
			if v, err := strconv.Atoi(num); err == nil {
				if strings.TrimSpace(rest) == entry {
					return false, nil
				}
				last, n = i, v
			}
		}
	}
	if last < 0 {
		return false, nil
	}
	lines = slices.Insert(lines, last+1, fmt.Sprintf("%d. %s", n+1, entry))
	return true, os.WriteFile(link, []byte(strings.Join(lines, "\n")), 0o644)
}

// KickoffSetup runs wt's `## worktree setup` fenced lines, in order, from wt:
// 0 done or none declared, 1 a command failed (named, its output relayed),
// 2 project-get cannot answer. stdout alone is the section body; a warning
// project-get prints on stderr is relayed, never parsed as a command.
func KickoffSetup(env core.Env, wt, self string, stderr io.Writer) int {
	get := core.SiblingCmd(env, "FLOW_GUARD_PROJECT_GET", "project-get", wt, "worktree setup")
	var body, getErr bytes.Buffer
	get.Stdout, get.Stderr = &body, &getErr
	switch rc := core.ExitCode(get.Run()); rc {
	case 0:
		fmt.Fprint(stderr, getErr.String())
		for _, c := range Fenced(body.String()) {
			if rc, cout := core.RunCombined(env, wt, "bash", "-c", c); rc != 0 {
				fmt.Fprintf(stderr, "%s: worktree setup command failed (exit %d): %s\n", self, rc, c)
				fmt.Fprint(stderr, cout)
				core.Reason(env, "worktree-setup-command-failed")
				return 1
			}
		}
	case 1:
		fmt.Fprintf(stderr, "%s: no ## worktree setup declared — skipped\n", self)
	default:
		fmt.Fprint(stderr, getErr.String())
		core.Reason(env, "project-get-failed")
		return 2
	}
	return 0
}

// The contract below moved here from the header of the deleted
// scripts/throwaway-worktree.sh shim (KAN-1058).
//
// flow-guard throwaway-worktree — create or remove the throwaway copy of a
// worktree that a review-panel slot (skills/flow/review-panel.md, **Mutation.**) works in.
//
// Usage: flow-guard throwaway-worktree create <worktree> <copy> [--sdd]
//        flow-guard throwaway-worktree remove <worktree> <copy> [--fold-back]
//
// create: `git worktree add -B flow-copy/<basename of copy> <copy> HEAD` -- the
//   copy on its own branch, reset to HEAD when one is left from an earlier
//   copy -- and, when the worktree's branch records `branch.<branch>.flowBase`,
//   the same value set as `branch.flow-copy/<basename>.flowBase`, so a tool
//   reading `branch.<current>.flowBase` in the copy resolves the change's base
//   (kan-1090 self-review, F14); then the worktree's
//   uncommitted diff against HEAD (`diff HEAD --binary`) applied in the copy,
//   then every untracked (`??`) entry of `status --porcelain -z` copied with
//   `cp -a`, then every ignored directory `ls-files --others --ignored
//   --exclude-standard --directory` lists whose last path element is `build`,
//   `.gradle`, `.kotlin` or `node_modules` cloned with `cp -cR` (APFS
//   clonefile) into the same path of the copy, unless the copy already holds
//   it or the entry is a symlink -- a cache, so a failed clone is removed
//   from the copy and is never an exit 2 -- then the worktree's `<spec root>/changes/` -- gitignored, so
//   neither the diff nor the untracked entries carry it -- copied into the
//   same path of the copy, when present. --sdd also copies `<worktree>/.superpowers/sdd`, when present,
//   to the same path in the copy.
// remove: `git worktree remove --force <copy>`, then `branch -D
//   flow-copy/<basename of copy>` when that branch exists, which drops its
//   config section with it. --fold-back first copies each
//   non-empty `.superpowers/sdd/panel-report-*.md`,
//   `.superpowers/sdd/reproducers/*.sh`, `.superpowers/sdd/dispatch-context-group-*.md`
//   `.superpowers/sdd/implementer-report-*.md` and every file under each
//   `.superpowers/sdd/*-frames/` directory from the copy back into the worktree,
//   unless the worktree already holds a non-empty file the copy's is not
//   newer than. By the same rule it also folds each non-empty
//   `panel-report-*.md` at the copy's root (copied) and at the worktree's root
//   (moved) into `<worktree>/.superpowers/sdd/` — a report a slot wrote by a
//   relative path after a `cd` (kan-1119 self-review, F2).
//
// Prints nothing on success.
// Exit 0 done; exit 2 usage, or a step failed — one stderr line names it, and
// no later step ran.
//
// The logic lives in stats/internal/guard/gitops/worktree.go.

// throwawayWorktree is `flow-guard throwaway-worktree`: the comment above is the contract. It ports, step for step, the create fence the
// slot copy used and the slot copy's fold-back and
// remove fence (skills/flow/sdd-dispatch.md and
// skills/flow/review-panel-optional-slots.md at ae805186). One deliberate
// difference: the fences ran every step whatever the last one did, where the
// guard stops at the first failed step with exit 2, so a half-made copy is
// never handed to a dispatch as a whole one.
func init() {
	core.Registry["throwaway-worktree"] = throwawayWorktree
}

const twUsage = "usage: flow-guard throwaway-worktree create <worktree> <copy> [--sdd]\n" +
	"       flow-guard throwaway-worktree remove <worktree> <copy> [--fold-back]\n"

func throwawayWorktree(args []string, env core.Env, stdout, stderr io.Writer) int {
	if len(args) < 3 || len(args) > 4 {
		fmt.Fprint(stderr, twUsage)
		core.Reason(env, "usage")
		return 2
	}
	verb, wt, cp := args[0], args[1], args[2]
	flag := ""
	if len(args) == 4 {
		flag = args[3]
	}
	switch {
	case verb == "create" && (flag == "" || flag == "--sdd"):
		return twStep(env, stderr, CreateThrowaway(env, wt, cp, flag == "--sdd"))
	case verb == "remove" && (flag == "" || flag == "--fold-back"):
		return twStep(env, stderr, RemoveThrowaway(env, wt, cp, flag == "--fold-back"))
	}
	fmt.Fprint(stderr, twUsage)
	core.Reason(env, "usage")
	return 2
}

func twStep(env core.Env, stderr io.Writer, err error) int {
	if err != nil {
		fmt.Fprintf(stderr, "throwaway-worktree: %v\n", err)
		core.Reason(env, "step-failed")
		return 2
	}
	return 0
}

// twRun runs name args in env.Dir, as the fence's shell ran it, with stdin
// piped in; a failure carries the command's stderr.
func twRun(env core.Env, stdin []byte, name string, args ...string) ([]byte, error) {
	if p, ok := core.LookPath(env, name); ok {
		name = p
	}
	cmd := exec.Command(name, args...)
	cmd.Dir = env.Dir
	cmd.Stdin = bytes.NewReader(stdin)
	var errb bytes.Buffer
	cmd.Stderr = &errb
	out, err := cmd.Output()
	if err != nil {
		return out, fmt.Errorf("%s %s: %v: %s", filepath.Base(name), strings.Join(args, " "), err, strings.TrimSpace(errb.String()))
	}
	return out, nil
}

// twDirname is dirname(1): a trailing slash is not a path component, so an
// untracked directory's `u/` entry is created under ".".
func twDirname(p string) string {
	return filepath.Dir(strings.TrimRight(p, "/"))
}

func CreateThrowaway(env core.Env, wt, cp string, sdd bool) error {
	br := "flow-copy/" + filepath.Base(cp)
	if _, err := twRun(env, nil, "git", "-C", wt, "worktree", "add", "-B", br, cp, "HEAD"); err != nil {
		return err
	}
	if src, _ := twRun(env, nil, "git", "-C", wt, "symbolic-ref", "-q", "--short", "HEAD"); len(src) > 0 {
		if base, _ := twRun(env, nil, "git", "-C", wt, "config", "--get", "branch."+strings.TrimSpace(string(src))+".flowBase"); len(base) > 0 {
			if _, err := twRun(env, nil, "git", "-C", wt, "config", "branch."+br+".flowBase", strings.TrimSpace(string(base))); err != nil {
				return err
			}
		}
	}
	diff, err := twRun(env, nil, "git", "-C", wt, "diff", "--no-renames", "HEAD", "--binary")
	if err != nil {
		return err
	}
	if _, err := twRun(env, diff, "git", "-C", cp, "apply", "--whitespace=nowarn", "--allow-empty"); err != nil {
		return err
	}
	status, err := twRun(env, nil, "git", "-C", wt, "status", "--porcelain", "--untracked-files=normal", "-z")
	if err != nil {
		return err
	}
	// Every NUL-terminated token is read as an entry, a rename's origin token
	// included, exactly as the fence's `read -d ''` loop read them; only an
	// untracked (`??`) entry is copied.
	for _, entry := range strings.Split(strings.TrimSuffix(string(status), "\x00"), "\x00") {
		if len(entry) < 3 || entry[:2] != "??" {
			continue
		}
		f := entry[3:]
		if err := os.MkdirAll(core.Abs(env, cp+"/"+twDirname(f)), 0o755); err != nil {
			return err
		}
		if _, err := twRun(env, nil, "cp", "-a", wt+"/"+f, cp+"/"+f); err != nil {
			return err
		}
	}
	twCloneBuildState(env, wt, cp)
	leaf := core.SpecRootLeaf(core.Abs(env, wt), io.Discard)
	if core.IsDir(core.Abs(env, wt+"/"+leaf+"/changes")) {
		if err := os.MkdirAll(core.Abs(env, cp+"/"+leaf+"/changes"), 0o755); err != nil {
			return err
		}
		if _, err := twRun(env, nil, "cp", "-a", wt+"/"+leaf+"/changes/.", cp+"/"+leaf+"/changes"); err != nil {
			return err
		}
	}
	if !sdd {
		return nil
	}
	if err := os.MkdirAll(core.Abs(env, cp+"/.superpowers"), 0o755); err != nil {
		return err
	}
	if core.IsDir(core.Abs(env, wt+"/.superpowers/sdd")) {
		if _, err := twRun(env, nil, "cp", "-a", wt+"/.superpowers/sdd", cp+"/.superpowers/sdd"); err != nil {
			return err
		}
	}
	return nil
}

// twBuildDirs are the ignored directories whose state a copy's first build
// reuses: Gradle's per-module output and incremental-compile state, its
// project cache, the Kotlin daemon's state, and installed npm packages.
var twBuildDirs = map[string]bool{"build": true, ".gradle": true, ".kotlin": true, "node_modules": true}

// twCloneBuildState clones each ignored build directory of wt into the same
// path of cp with `cp -cR` (APFS clonefile; off APFS, cp falls back to a full
// copy). It is a cache: a failed listing skips the step, a failed clone is
// removed from the copy, so no build starts from a torn cache, and neither
// fails the create. A path the copy already holds is left as it is, and a
// symlink is never cloned: in the copy it would still point at the shared
// directory, which the copy's `npm ci` empties.
func twCloneBuildState(env core.Env, wt, cp string) {
	out, err := twRun(env, nil, "git", "-C", wt, "ls-files", "-z", "--others", "--ignored", "--exclude-standard", "--directory")
	if err != nil {
		return
	}
	for _, d := range strings.Split(string(out), "\x00") {
		d = strings.TrimSuffix(d, "/")
		if !twBuildDirs[filepath.Base(d)] {
			continue
		}
		if st, err := os.Lstat(core.Abs(env, wt+"/"+d)); err != nil || !st.IsDir() {
			continue
		}
		if _, err := os.Lstat(core.Abs(env, cp+"/"+d)); err == nil {
			continue
		}
		if os.MkdirAll(core.Abs(env, cp+"/"+twDirname(d)), 0o755) != nil {
			continue
		}
		if _, err := twRun(env, nil, "cp", "-cR", wt+"/"+d, cp+"/"+d); err != nil {
			_ = os.RemoveAll(core.Abs(env, cp+"/"+d))
		}
	}
}

// twNonEmpty is `[ -s <p> ]`.
func twNonEmpty(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.Size() > 0
}

// RemoveThrowaway always removes the copy, as the fence did: a failed fold-back is
// still reported (exit 2), but never leaves the copy registered behind it.
func RemoveThrowaway(env core.Env, wt, cp string, foldBack bool) error {
	var foldErr error
	if foldBack {
		foldErr = twFoldBack(env, wt, cp)
	}
	_, err := twRun(env, nil, "git", "-C", wt, "worktree", "remove", "--force", cp)
	if err == nil {
		err = twDropCopyBranch(env, wt, cp)
	}
	return errors.Join(foldErr, err)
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

// twHeld reports whether c already holds a non-empty file that f is not newer than.
func twHeld(f, c string) bool {
	if !twNonEmpty(c) {
		return false
	}
	fs, _ := os.Stat(f)
	cs, _ := os.Stat(c)
	return !fs.ModTime().After(cs.ModTime())
}

// twFoldBack copies a slot's report or reproducer back into the worktree
// unless the worktree already holds a non-empty file the copy's is not newer
// than.
func twFoldBack(env core.Env, wt, cp string) error {
	var found []string
	for _, pat := range []string{"/.superpowers/sdd/panel-report-*.md", "/.superpowers/sdd/reproducers/*.sh",
		"/.superpowers/sdd/dispatch-context-group-*.md", "/.superpowers/sdd/implementer-report-*.md"} {
		m, _ := filepath.Glob(core.Abs(env, cp) + pat)
		found = append(found, m...)
	}
	// A plan's frames directory carries a render script and its frames at any
	// depth (kan-1132 self-review, F5).
	dirs, _ := filepath.Glob(core.Abs(env, cp) + "/.superpowers/sdd/*-frames")
	for _, d := range dirs {
		_ = filepath.WalkDir(d, func(p string, e fs.DirEntry, err error) error {
			if err == nil && e.Type().IsRegular() {
				found = append(found, p)
			}
			return nil
		})
	}
	prefix := core.Abs(env, cp) + "/.superpowers/sdd/"
	for _, f := range found {
		if !twNonEmpty(f) {
			continue
		}
		b := strings.TrimPrefix(f, prefix)
		if err := os.MkdirAll(core.Abs(env, wt+"/.superpowers/sdd/"+twDirname(b)), 0o755); err != nil {
			return err
		}
		c := core.Abs(env, wt+"/.superpowers/sdd/"+b)
		if twHeld(f, c) {
			continue
		}
		if _, err := twRun(env, nil, "cp", "-a", f, c); err != nil {
			return err
		}
	}
	for _, root := range []string{cp, wt} {
		m, _ := filepath.Glob(core.Abs(env, root) + "/panel-report-*.md")
		for _, f := range m {
			if !twNonEmpty(f) {
				continue
			}
			sdd := core.Abs(env, wt+"/.superpowers/sdd")
			if err := os.MkdirAll(sdd, 0o755); err != nil {
				return err
			}
			c := sdd + "/" + filepath.Base(f)
			if twHeld(f, c) {
				if root == wt {
					if err := os.Remove(f); err != nil {
						return err
					}
				}
				continue
			}
			var err error
			if root == wt {
				err = os.Rename(f, c)
			} else {
				_, err = twRun(env, nil, "cp", "-a", f, c)
			}
			if err != nil {
				return err
			}
		}
	}
	return nil
}

// The helpers run 2's worktree cleanup (remove-change-worktrees), the
// workspace guards and prepare-workspace share: the bound on a
// project-supplied command, the workspace id, and the change's worktrees.

const (
	// ccDefaultTimeout is the bound on the project's `## stop` command under
	// **Worktree cleanup** (`skills/flow/land.md`).
	//
	// ccDefaultGrace is the grace between the SIGTERM and the SIGKILL
	// ccRunSurvivors sends, spent AFTER the bound has fired: two seconds is
	// enough for a client that closes a socket on SIGTERM.
	ccDefaultTimeout = 60 * time.Second
	ccDefaultGrace   = 2 * time.Second
)

// CleanupHeading is the `## workspace isolation` heading rule, written once.
var (
	ccUnknownToken = regexp.MustCompile(`<[A-Za-z0-9_:.-]+>`)
	CleanupHeading = regexp.MustCompile(`^##[ \t\n\v\f\r]+workspace isolation[ \t\n\v\f\r]*$`)
	ccAnyHeading   = regexp.MustCompile(`^#+[ \t\n\v\f\r]`)
)

// WorkspaceID is the derivation skills/flow-contracts/workspace.md
// carries as a runnable block, which is canonical: ASCII-lowercase, every
// byte outside [a-z0-9] to `-`, drop trailing segments while longer than 12
// and a `-` remains, cut to 12, strip every trailing `-`, then `-` and the
// first four hex digits of the SHA-256 of the original name.
//
// Derived from the change name exactly as workspace.md derives it,
// and from nothing else. This is a second implementation of that block; the
// bash copy DID drift, in the three ways the three paragraphs below each
// name.
//
// THE NORMALISATION RUNS FIRST, and the order is the whole of step 2 and step
// 3 being separate steps. From there on the string is pure ASCII, so its
// length and its first 12 bytes count the same thing in every locale — a
// C-locale shell counts bytes and a UTF-8 one counts characters, and on an
// ASCII string those are one number. Normalising LAST, as "truncate then
// clean up" would have it, leaves that arithmetic running over the raw name
// where the two disagree, and makes `.` and `_` opaque characters inside a
// segment rather than the segment boundaries they are: `KAN-99-Fix.Thing`
// keeps `kan-99-fix` under this order and `kan-99` under the other.
//
// THE CASE FOLD IS A-Z ONLY (ASCIILower), which is the whole of that step's
// locale independence. The bash needed `LC_ALL=C` on both `tr` calls, since
// without it `tr` consults the ambient locale's case table and does — the
// canonical file records `İstanbul-test` yielding two different prefixes from
// one script on one machine — and explicit `A-Z`/`a-z` ranges rather than
// `[:upper:]`/`[:lower:]`, a character class being exactly the construct that
// starts meaning something else in another locale. The digest is still taken
// over the ORIGINAL name's bytes, with no trailing newline, so normalizing
// can never merge two distinct names into one id.
//
// EVERY trailing `-` is removed, not one. Stripping a single one is
// indistinguishable from this on every name whose normalised prefix ends in
// exactly one separator — and differs on the first one that ends in two,
// `Trailing.__` deriving `trailing---…` instead of `trailing-…`. The digest
// comes from the repository's one sha256 helper (sha256.go).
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

// ccRunSurvivors runs a project-supplied command: `bash -o pipefail -c <cmd>`
// from dir, stdin /dev/null, stdout into an unlinked-after-read scratch file
// under TMPDIR, stderr inherited, in a process group of its own. On the bound,
// SIGTERM to the group, the grace, then SIGKILL to the group. started is false
// only when the scratch file could not be created.
//
// NO `timeout(1)`: it is absent from stock macOS. THE KILL GOES TO THE PROCESS
// GROUP, not to the one pid, since `bash -c` forks for a pipeline; it reaches
// nothing that left the group (a `docker exec` runs in another PID namespace),
// but this function still returns, because Wait names the direct child alone
// and WaitDelay stops it waiting on a stderr pipe an escaped descendant holds.
// `-o pipefail` makes a failing earlier stage of a pipeline visible.
func ccRunSurvivors(env core.Env, repo, cmdText string, timeout, grace time.Duration, stderr io.Writer) (out []byte, rc int, timedOut, started bool) {
	tmpdir := env.Getenv("TMPDIR")
	if tmpdir == "" {
		tmpdir = "/tmp"
	}
	// The scratch file the command's stdout is captured in, removed on every
	// return. It lives under TMPDIR and NEVER inside the worktree. An in-memory capture
	// through a pipe cannot be used here, though — reading it to EOF blocks
	// until every holder of the write end exits, which is precisely the wait
	// that has to be bounded.
	scratch, err := os.CreateTemp(tmpdir, "flow-survivors.*")
	if err != nil {
		return nil, 0, false, false
	}
	defer os.Remove(scratch.Name())
	defer scratch.Close()

	bash := "bash"
	if p, ok := core.LookPath(env, "bash"); ok {
		bash = p
	}
	cmd := exec.Command(bash, "-o", "pipefail", "-c", cmdText)
	cmd.Args[0] = "bash" // $0 as the bash guard's `bash -c` gave it, in the command's own messages
	cmd.Dir = repo
	// stdin is /dev/null (a nil cmd.Stdin) because this guard is
	// non-interactive: a client that prompts for a password fails immediately
	// instead of waiting on a terminal nobody is watching. That is a NARROWER
	// guarantee than the bound and not a substitute for it. stderr is
	// deliberately NOT swallowed: the command's own message is the only thing
	// that says why it failed.
	cmd.Stdout, cmd.Stderr = scratch, stderr
	// A non-file stderr is a pipe Go drains; a descendant that escaped the
	// group still holds it, so Wait stops waiting for it after the grace.
	cmd.WaitDelay = grace
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		// The bash subshell's exec failing: exit 127, its message on stderr.
		fmt.Fprintf(stderr, "flow-guard: %v\n", err)
		return nil, 127, false, true
	}
	pid := cmd.Process.Pid
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()

	expire := env.SurvivorsExpire
	if expire == nil {
		bound := time.NewTimer(timeout)
		defer bound.Stop()
		expire = bound.C
	}
	select {
	case <-done:
	case <-expire:
		timedOut = true
		if syscall.Kill(-pid, syscall.SIGTERM) != nil {
			_ = cmd.Process.Signal(syscall.SIGTERM)
		}
		select {
		case <-done:
		case <-time.After(grace):
		}
		if syscall.Kill(-pid, syscall.SIGKILL) != nil {
			_ = cmd.Process.Kill()
		}
		<-done
	}
	out, _ = os.ReadFile(scratch.Name())
	return out, core.WaitExitCode(cmd.ProcessState), timedOut, true
}

// changeWorktrees reads `git worktree list --porcelain` output: the
// worktrees checked out on refs/heads/spectre/<name>, and the detached or
// flow-copy/-branched mutation copies of that change's apply worktree (ccMutationCopy), each
// in git's listed order. remove-change-worktrees removes them.
//
// The path is the whole rest of the `worktree ` line, never a
// whitespace-split field: `worktree list --porcelain` emits the path raw, so
// a worktree under a TMPDIR or a home directory containing a space is
// truncated at the first one by a field reference, and the operator is then
// sent to a path that does not exist. The branch is a ref name and cannot
// contain a space, so its first field is right for it — and the comparison
// is for EQUALITY, so a neighbouring change's spectre/<name>-something is
// not taken for this change's worktree.
func ChangeWorktrees(porcelain []byte, name string) (wts, copies []string) {
	wt := ""
	for _, l := range strings.Split(string(porcelain), "\n") {
		if p, ok := strings.CutPrefix(l, "worktree "); ok {
			wt = p
		} else if b, ok := strings.CutPrefix(l, "branch "); ok {
			if f := strings.Fields(b); len(f) > 0 && f[0] == "refs/heads/spectre/"+name {
				wts = append(wts, wt)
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
// apply worktree: skills/flow/review-panel.md's
// `<worktree>-mutation-<round>` (kan-1037), matched on the path's last
// element as `<name>-mutation-` followed by digits and nothing else. The
// caller only
// asks for an entry that is DETACHED or on `refs/heads/flow-copy/<its path's
// last element>` -- a copy is created on that branch (kan-1090 self-review,
// F14), one made before that detached -- so a change actually named
// `<name>-mutation-3`, whose apply worktree carries a spectre/ branch, is
// never read as this change's copy. The path is read from git's
// own worktree list, never guessed from a layout.
func ccMutationCopy(path, name string) bool {
	base := path[strings.LastIndex(path, "/")+1:]
	g, ok := strings.CutPrefix(base, name+"-mutation-")
	return ok && g != "" && strings.Trim(g, "0123456789") == ""
}
