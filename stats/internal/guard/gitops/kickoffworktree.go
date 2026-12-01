package gitops

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/tweety53/agents/stats/internal/guard/core"
)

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
