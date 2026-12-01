package hook

import (
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/tweety53/agents/stats/internal/caller"
	"github.com/tweety53/agents/stats/internal/guard/core"
	"github.com/tweety53/agents/stats/internal/shlex"
)

// flow-guard hook block-unsafe-commands — PreToolUse: keep agents from writing into a repository's
// main checkout while it sits on the default branch, and from the stash and worktree calls that
// reach across worktrees. It denies:
//
//   - Edit / Write / MultiEdit / NotebookEdit on a path inside such a checkout;
//   - a Bash `git` running a mutating verb (bucDeniedGitVerbs) there -- `git commit`,
//     `git -C <main> add`, `cd <main> && git reset …`;
//   - `git stash pop|apply|drop|branch` unless the stash entry it acts on was made on the current
//     branch: the stash list is shared by every worktree, so a bare `git stash pop` may pop another
//     change's work. A call naming no `stash@{N}` (or, bar `branch`, N) is denied outright;
//   - `git worktree add` whose target is not a literal absolute path directly under
//     `<main>-worktrees/`, main the main checkout of the repository the call runs in: a relative
//     target, `~`, a variable or substitution, an unknown option word, a redirect before the
//     target, or a repository the hook cannot resolve is refused (worktreeAddDenial).
//
// "Main checkout" is the worktree whose git dir IS the common dir; a linked worktree passes, and so
// does a path whose nearest existing directory is no git checkout (`<main>-worktrees/<new>`).
// "Default branch" is what `origin/HEAD` points at; when the remote head is unknown, a checkout of
// main, master or develop counts. A main checkout on a feature branch is not protected.
//
// Bash is read by token scan, one line at a time: `cd` moves the directory the next `git` runs in,
// a `cd` inside `( … )` ends at its close, `git -C <dir>` names it, and a `$` or backtick in either
// makes it unknown -- a mutating verb there is let through, a `worktree add` refused. A heredoc's
// body is data and is skipped, so prose quoting `git stash pop` in a commit message is never
// refused. A command substitution -- a backtick pair or `$( … )`, unquoted or inside double quotes,
// never inside single quotes -- is read as a `( … )` group of its own (bucSubstitutions). Writes by
// other tools (`sed -i`, redirects, `cp`, `rm`) and commands inside `sh -c` strings, `eval` or
// scripts are not read. ponytail: token scan, not a shell model; widen the verb list
// when a new shape shows up in a repo's reflog.
//
// It also records who sent each `flow` call (recordCallerAgent), writing nothing to stdout.
//
// Fails open: any unexpected input, git failure or internal fault exits 0 and lets the call
// through.
func init() { hooks["block-unsafe-commands"] = blockUnsafeCommands }

var (
	bucEditTools               = bucSet("Edit", "Write", "MultiEdit", "NotebookEdit")
	bucDeniedGitVerbs          = bucSet("add", "am", "apply", "cherry-pick", "clean", "commit", "merge", "mv", "rebase", "reset", "restore", "revert", "rm", "stash", "update-index", "update-ref")
	bucFallbackDefaultBranches = bucSet("main", "master", "develop")
	bucSeparators              = bucSet("&&", "||", ";", "|", "&")
	// bucWorktreeAddArgOpts are the `git worktree add` options that take the next word as their value.
	bucWorktreeAddArgOpts = bucSet("-b", "-B", "--reason")
	// bucWorktreeAddFlags take no value. Any option word outside these, bucWorktreeAddArgOpts and
	// `--reason=<v>` is refused: git accepts an abbreviation (`--reas`) or a bundle (`-fb`) that takes
	// the next word as its value, hiding the real target.
	bucWorktreeAddFlags = bucSet("-f", "--force", "-d", "--detach", "--checkout", "--no-checkout", "--lock",
		"--orphan", "-q", "--quiet", "--track", "--no-track", "--guess-remote", "--no-guess-remote",
		"--relative-paths", "--no-relative-paths")
	bucHeredocRE   = regexp.MustCompile(`<<-?[ \t]*['"]?([A-Za-z_][A-Za-z0-9_]*)['"]?`)
	bucStashRefRE  = regexp.MustCompile(`^stash@\{(\d+)\}$`)
	bucDigitsRE    = regexp.MustCompile(`^\d+$`)
	bucStashListRE = regexp.MustCompile(`^stash@\{(\d+)\}: (?:WIP on|On) ([^:]+):`)
)

const bucStashBlocked = " Never use git stash pop/apply/drop/branch: the stash list is shared by every worktree of the " +
	"repository, so it can hold another change's work. If a worktree looks wrong, stop and report " +
	"BLOCKED with the exact `git status` output."

func bucSet(words ...string) map[string]bool {
	m := make(map[string]bool, len(words))
	for _, w := range words {
		m[w] = true
	}
	return m
}

// buc is one call's git reader, its answers cached per directory and arguments.
type buc struct {
	env   core.Env
	cache map[string][2]string
}

func blockUnsafeCommands(env core.Env, payload map[string]any, stdout, _ io.Writer) {
	if payload == nil {
		return
	}
	recordCallerAgent(env, payload)
	input, _ := payload["tool_input"].(map[string]any)
	cwd := strOf(payload["cwd"])
	if cwd == "" {
		cwd = env.Dir
	}
	b := &buc{env: env, cache: map[string][2]string{}}
	tool := strOf(payload["tool_name"])
	reason := ""
	switch {
	case bucEditTools[tool]:
		p := strOf(input["file_path"])
		if p == "" {
			p = strOf(input["notebook_path"])
		}
		if path := b.resolve(p, cwd); path != "" {
			if top, branch, ok := b.protected(path); ok {
				reason = bucDenyReason(top, branch)
			}
		}
	case tool == "Bash":
		reason = b.bashDenial(strOf(input["command"]), cwd)
	}
	if reason != "" {
		_, _ = io.WriteString(stdout, hookDenyJSON(reason))
	}
}

// recordCallerAgent records a Bash call naming flow under its session and agent (caller.Record,
// under $HOME/.cache/flow/caller-agent): subagents share their parent's session id and only a hook
// payload names the agent, so the `flow` process finds its sender here. The main thread records
// as "". Never fails the call.
func recordCallerAgent(env core.Env, payload map[string]any) {
	input, _ := payload["tool_input"].(map[string]any)
	command := strOf(input["command"])
	if env.Getenv == nil || payload["tool_name"] != "Bash" || !strings.Contains(command, "flow") {
		return
	}
	_ = caller.Record(caller.Dir(env.Getenv("HOME")), strOf(payload["session_id"]), strOf(payload["agent_id"]), command)
}

// bashDenial is the reason command is refused, else "".
func (b *buc) bashDenial(command, cwd string) string {
	cur := cwd
	var saved []string // the directory each open `(` restores at its `)`
	for _, line := range bucCommandLines(command) {
		words := bucTokenize(line)
		n := len(words)
		for i := 0; i < n; i++ {
			switch w := words[i]; {
			case w == "(":
				saved = append(saved, cur)
			case w == ")" && len(saved) > 0:
				cur, saved = saved[len(saved)-1], saved[:len(saved)-1]
			case w == "cd" && i+1 < n:
				cur = b.resolve(words[i+1], cur)
				i++
			case w == "git":
				target, j := cur, i+1
				for ; j < n && strings.HasPrefix(words[j], "-"); j++ {
					if (words[j] == "-C" || words[j] == "-c") && j+1 < n {
						if words[j] == "-C" {
							target = b.resolve(words[j+1], target)
						}
						j++
					}
				}
				if j >= n {
					continue
				}
				verb := words[j]
				if verb == "worktree" && j+1 < n && words[j+1] == "add" {
					if deny := b.worktreeAddDenial(words, j+2, target); deny != "" {
						return deny
					}
				}
				if verb == "stash" && j+1 < n && bucSet("pop", "apply", "drop", "branch")[words[j+1]] {
					if deny := b.stashDenial(words[j+1], words[j+2:], target); deny != "" {
						return deny
					}
				}
				if bucDeniedGitVerbs[verb] && target != "" {
					if top, branch, ok := b.protected(target); ok {
						return bucDenyReason(top, branch) + "\n\nThis command reads as writing " + target + "."
					}
				}
				i = j
			}
		}
	}
	return ""
}

// bucCommandLines is command's lines, a backslash-newline joined and every heredoc body (to its
// delimiter line) dropped: a body is data, never commands.
func bucCommandLines(command string) []string {
	var out []string
	delim := ""
	for _, line := range strings.Split(strings.ReplaceAll(command, "\\\n", " "), "\n") {
		if delim != "" {
			if strings.TrimSpace(line) == delim {
				delim = ""
			}
			continue
		}
		out = append(out, line)
		for _, body := range bucSubstitutions(line) {
			out = append(out, "( "+body+" )")
		}
		if m := bucHeredocRE.FindStringSubmatch(strings.ReplaceAll(line, "<<<", "")); m != nil {
			delim = m[1]
		}
	}
	return out
}

// bucSubstitutions is the body of every command substitution in line, nested ones included: each
// backtick pair and `$( … )` outside single quotes. An unclosed one runs to the line's end.
func bucSubstitutions(line string) []string {
	var out []string
	single, double := false, false
	for i := 0; i < len(line); i++ {
		switch c := line[i]; {
		case single:
			single = c != '\''
		case c == '\\':
			i++
		case c == '\'' && !double:
			single = true
		case c == '"':
			double = !double
		case c == '`':
			end := strings.IndexByte(line[i+1:], '`')
			if end < 0 {
				end = len(line) - i - 1
			}
			body := line[i+1 : i+1+end]
			out = append(append(out, body), bucSubstitutions(body)...)
			i += end + 1
		case c == '$' && i+1 < len(line) && line[i+1] == '(':
			depth, j := 1, i+2
			for ; j < len(line) && depth > 0; j++ {
				depth += map[byte]int{'(': 1, ')': -1}[line[j]]
			}
			body := line[i+2 : j]
			if depth == 0 {
				body = line[i+2 : j-1]
			}
			out = append(append(out, body), bucSubstitutions(body)...)
			i = j - 1
		}
	}
	return out
}

// bucTokenize is line's shell words, each `(` and `)` a word of its own and every run of other
// punctuation (`;`, `&&`, `>`) one word. Unbalanced quotes fall back to whitespace fields.
func bucTokenize(line string) []string {
	split, err := shlex.Split(line)
	if err != nil {
		split = strings.Fields(line)
	}
	var words []string
	for _, w := range split {
		if strings.Trim(w, "();<>|&") != "" {
			words = append(words, w)
			continue
		}
		start := 0 // a punctuation run is one shlex token: each paren split off it
		for i := 0; i < len(w); i++ {
			if w[i] == '(' || w[i] == ')' {
				if i > start {
					words = append(words, w[start:i])
				}
				words, start = append(words, w[i:i+1]), i+1
			}
		}
		if start < len(w) {
			words = append(words, w[start:])
		}
	}
	return words
}

// git is the trimmed stdout of a git call in dir, ok false on any failure.
func (b *buc) git(dir string, args ...string) (string, bool) {
	key := dir + "\x00" + strings.Join(args, "\x00")
	if r, ok := b.cache[key]; ok {
		return r[0], r[1] == "ok"
	}
	r := [2]string{}
	if dir != "" {
		out, rc, err := hookRun(b.env, hookBound(b.env, 5*time.Second), "", "git", append([]string{"-C", dir}, args...)...)
		if err == nil && rc == 0 {
			r = [2]string{strings.TrimSpace(string(out)), "ok"}
		}
	}
	b.cache[key] = r
	return r[0], r[1] == "ok"
}

// resolve is path made absolute against cwd, `~` expanded; "" when the shell would expand it
// (`$VAR`, a backtick) or cwd is unknown -- a path the hook cannot know is never guessed at.
func (b *buc) resolve(path, cwd string) string {
	if path == "" || strings.ContainsAny(path, "$`") {
		return ""
	}
	if path == "~" || strings.HasPrefix(path, "~/") {
		path = b.env.Getenv("HOME") + path[1:]
	}
	if filepath.IsAbs(path) {
		return filepath.Clean(path)
	}
	if cwd == "" {
		return ""
	}
	return filepath.Join(cwd, path)
}

// realpath is p with every symlink resolved; a tail that does not exist is kept below its nearest
// existing ancestor's resolved path.
func realpath(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	parent := filepath.Dir(p)
	if parent == p {
		return p
	}
	return filepath.Join(realpath(parent), filepath.Base(p))
}

// protected is the (toplevel, branch) when path lies in a main checkout on its default branch.
func (b *buc) protected(path string) (string, string, bool) {
	d := realpath(path)
	for st, err := os.Stat(d); err != nil || !st.IsDir(); st, err = os.Stat(d) {
		if filepath.Dir(d) == d {
			return "", "", false
		}
		d = filepath.Dir(d)
	}
	top, _ := b.git(d, "rev-parse", "--show-toplevel")
	gitDir, _ := b.git(d, "rev-parse", "--absolute-git-dir")
	common, _ := b.git(d, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if top == "" || gitDir == "" || realpath(gitDir) != realpath(common) {
		return "", "", false // no checkout, or a linked worktree
	}
	branch, _ := b.git(d, "branch", "--show-current")
	if branch == "" {
		return "", "", false // detached
	}
	head, _ := b.git(d, "symbolic-ref", "-q", "--short", "refs/remotes/origin/HEAD")
	def, ok := strings.CutPrefix(head, "origin/")
	if !ok && !bucFallbackDefaultBranches[branch] || ok && branch != def {
		return "", "", false
	}
	return top, branch, true
}

// worktreeAddDenial is the reason a `git worktree add` whose arguments start at words[k], run in
// repo ("" when the hook cannot resolve it), is refused, else "". The one target allowed is a
// literal absolute path directly under `<main>-worktrees/`, main that repository's main checkout.
func (b *buc) worktreeAddDenial(words []string, k int, repo string) string {
	redirect := func(w string) bool { return strings.ContainsAny(w[:1], "<>") || strings.HasPrefix(w, "&>") }
	target, opts, unknown := "", true, ""
	for ; k < len(words) && target == "" && unknown == ""; k++ {
		w := words[k]
		switch {
		case bucSeparators[w] || w == ")":
			k = len(words)
		case redirect(w) || bucDigitsRE.MatchString(w) && k+1 < len(words) && redirect(words[k+1]):
			unknown = w // a redirect before the target takes words the hook would read as arguments
		case opts && w == "--":
			opts = false
		case opts && bucWorktreeAddArgOpts[w]:
			if k+1 < len(words) && redirect(words[k+1]) {
				unknown = words[k+1]
			}
			k++
		case opts && (bucWorktreeAddFlags[w] || strings.HasPrefix(w, "--reason=")):
		case opts && strings.HasPrefix(w, "-") && w != "-":
			unknown = w // an abbreviation or a bundle may take the next word as its value
		default:
			target = w
		}
	}
	main := ""
	if common, ok := b.git(repo, "rev-parse", "--path-format=absolute", "--git-common-dir"); ok && filepath.Base(common) == ".git" {
		main = filepath.Dir(common)
	}
	var why string
	switch {
	case main == "":
		why = "the repository it runs in cannot be resolved — a `$VAR` or substitution in `-C` or `cd`, or no " +
			"git repository there"
	case unknown != "":
		why = "its word `" + unknown + "` is an option the hook does not know or a redirect before the target — " +
			"spell every option out in full, unbundled, and put any redirect after the target"
	case target == "":
		why = "it names no target"
	case !strings.HasPrefix(target, "/") || strings.ContainsAny(target, "$`~*?[{\\") ||
		filepath.Clean(target) != strings.TrimRight(target, "/"):
		why = "its target `" + target + "` is not a literal absolute path — relative, `~`, `.`/`..`, a variable or a substitution"
	case filepath.Clean(target) == "/" || realpath(filepath.Dir(filepath.Clean(target))) != realpath(main+"-worktrees"):
		why = "its target `" + target + "` is not directly under " + main + "-worktrees/"
	default:
		return ""
	}
	form := main
	if form == "" {
		form = "<main checkout>"
	}
	return "Blocked: `git worktree add` — " + why + ". A worktree lands only directly under its repository's " +
		"`<main checkout>-worktrees/`, named as a literal absolute path, never a relative path or a shell " +
		"variable that may resolve inside a main checkout. Use:\n\n  git -C " + form + " worktree add " + form +
		"-worktrees/<name> -b <name> origin/<base>\n\nwith every path written out absolutely."
}

// stashDenial is the reason a `git stash <verb> <args>` run in dir acts on a stash not made on the
// current branch, or names none, else "".
func (b *buc) stashDenial(verb string, args []string, dir string) string {
	ref := ""
	for _, a := range args {
		if bucSeparators[a] || a == ")" {
			break
		}
		if m := bucStashRefRE.FindStringSubmatch(a); m != nil {
			ref = m[1]
		} else if ref == "" && verb != "branch" && bucDigitsRE.MatchString(a) {
			ref = a
		}
	}
	if ref == "" {
		return "Blocked: `git stash " + verb + "` names no stash entry, so it acts on stash@{0}, which may belong to another change." + bucStashBlocked
	}
	listing, _ := b.git(dir, "stash", "list")
	current, ok := b.git(dir, "rev-parse", "--abbrev-ref", "HEAD")
	if !ok {
		current = "None"
	}
	madeOn := ""
	for _, l := range strings.Split(listing, "\n") {
		if x := bucStashListRE.FindStringSubmatch(l); x != nil && strings.TrimLeft(x[1], "0") == strings.TrimLeft(ref, "0") {
			madeOn = x[2]
		}
	}
	if madeOn == current {
		return ""
	}
	why := "is not in the stash list."
	if madeOn != "" {
		why = "was made on `" + madeOn + "`, not on `" + current + "`."
	}
	return "Blocked: `git stash " + verb + " stash@{" + ref + "}` — that entry " + why + bucStashBlocked
}

func bucDenyReason(top, branch string) string {
	name := filepath.Base(top)
	return "Blocked: " + top + " is the main checkout of " + name + ", and it is on `" + branch + "`, the default " +
		"branch. Agents never edit, stage, commit, stash or reset there — it is the landing " +
		"target every pipeline run pushes to, and anything left behind becomes residue no later " +
		"session owns.\n\n" +
		"Work in a worktree on a branch of its own instead:\n\n" +
		"  git -C " + top + " worktree add " + top + "-worktrees/<change> -b <change> origin/" + branch + "\n\n" +
		"then edit, commit and push there, and land with a push of `<change>:" +
		branch + "` or a pull request. To bring this checkout up to date afterwards, " +
		"`git -C " + top + " pull --ff-only` is allowed. Reads are always allowed. If the user " +
		"themselves must act here, hand them the exact command to run with the `!` prefix."
}
