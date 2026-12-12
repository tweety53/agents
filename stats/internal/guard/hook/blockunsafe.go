package hook

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/tweety53/agents/stats/internal/caller"
	"github.com/tweety53/agents/stats/internal/guard/core"
)

// flow-guard hook block-unsafe-commands — PreToolUse: a plain check that keeps agents out of a
// repository's main checkout while it sits on its default branch, and off the stash and worktree
// calls that reach across worktrees. It denies:
//
//   - Edit / Write / MultiEdit / NotebookEdit on a path inside such a checkout;
//   - a Bash `git commit|add|reset|checkout|restore|stash|merge|rebase|rm|mv|clean|cherry-pick|
//     revert|am|apply|switch` run there — in the call's cwd, after a `cd <dir>`, or with
//     `git -C <dir>` — matched as a whole word, so `merge-base` passes;
//   - from a subagent (a payload with an agent_id), a `git switch`, or a `git checkout` with no `--`
//     pathspec, run in a linked worktree whose branch is flow/* — HEAD of a change worktree is
//     shared with the coordinator and every other dispatch on it;
//   - a bare `git stash pop|apply|drop|branch`, one naming no `stash@{N}`;
//   - a `git worktree add` whose target is relative or holds `~`, a variable or a substitution, or
//     lies inside a main checkout on any branch;
//   - from a subagent, in a task worktree (a linked worktree on a `<change>-t<digits>` branch; the cwd
//     moved by `cd`), a shell read — `cat|head|tail|grep|rg|find|sed` (no -i) with a file or directory
//     operand — (task-worktree-shell-read; use Read/Grep/Glob), and a file edit by `sed -i`, `perl -i`
//     or a python/node heredoc, -c or -e body that writes (task-worktree-script-edit; use Edit/Write,
//     or mark a bulk transform with `# bulk-transform`). A command after a `|` is a filter and passes;
//   - an unscoped full test suite: `gradlew`/`gradle` running `test`, `allTests`, `check`, `build`,
//     `assemble`, `desktopTest` or `wasmJsBrowserTest` (bare or `:<module>:`-qualified) with no
//     `--tests` selector, `--dry-run` or `-m`; `playwright test` naming no spec, `--grep` or
//     `--test-list`; and `npm|pnpm|yarn run test:e2e|test:e2e:full|test:fidelity|shots`. Dist,
//     compile and smoke tasks pass. FLOW_OPERATOR_FULL_SUITE=1 (core.OperatorFullSuite, the
//     variable run-verify-list -full reads) allows one: as the hook's own environment, as the
//     runner's env prefix (`FLOW_OPERATOR_FULL_SUITE=1 ./gradlew test`, `env …`), or exported
//     earlier in the call. Only agent tool calls reach this hook; the operator's terminal never does.
//
// "Main checkout" is the worktree whose git dir IS the common dir; "default branch" is what
// `origin/HEAD` points at, else main, master or develop. A Bash command is read as shell words,
// backslash-newline continuations joined and heredoc bodies skipped; nothing else is modelled. ponytail: a word check, not a shell model — it
// misses `sh -c`, eval and subshells and may block a quoted look-alike; widen it when a miss shows
// up in a repo's reflog.
//
// It also denies a main-thread edit or `git commit|push` in a session opened with /flow-interactive
// that has no stage run yet (sessiongate.go).
//
// It also records who sent each `flow` call (recordCallerAgent), writing nothing to stdout.
//
// Fails open: any unexpected input, git failure or internal fault exits 0 and lets the call through.
func init() { hooks["block-unsafe-commands"] = blockUnsafeCommands }

var (
	bucEditTools = bucSet("Edit", "Write", "MultiEdit", "NotebookEdit")
	bucMainVerbs = bucSet("commit", "add", "reset", "checkout", "restore", "stash", "merge", "rebase", "rm", "mv",
		"clean", "cherry-pick", "revert", "am", "apply", "switch")
	bucStashVerbs   = bucSet("pop", "apply", "drop", "branch")
	bucFallbackDefs = bucSet("main", "master", "develop")
	bucHeredocRE    = regexp.MustCompile(`<<-?[ \t]*['"]?([A-Za-z_][A-Za-z0-9_]*)['"]?`)
	bucStashRefRE   = regexp.MustCompile(`^stash@\{\d+\}$`)
)

func bucSet(words ...string) map[string]bool {
	m := make(map[string]bool, len(words))
	for _, w := range words {
		m[w] = true
	}
	return m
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
	reason := ""
	switch tool := strOf(payload["tool_name"]); {
	case bucEditTools[tool]:
		p := strOf(input["file_path"])
		if p == "" {
			p = strOf(input["notebook_path"])
		}
		reason = bucMainDenial(env, bucResolve(env, p, cwd))
	case tool == "Bash":
		cmd := strOf(input["command"])
		reason = bucBashDenial(env, cmd, cwd, strOf(payload["agent_id"]))
		if reason == "" {
			reason = checkPlannerPair(env, payload, cmd)
		}
		if reason == "" {
			reason = checkInteractiveStart(env, cmd, cwd)
		}
	}
	if reason == "" {
		reason = checkInteractiveSession(env, payload, strOf(payload["tool_name"]), input)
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

// bucBashDenial is the reason command is refused, else "". agent is the payload's agent_id, "" for
// the parent session.
func bucBashDenial(env core.Env, command, cwd, agent string) string {
	cur := cwd
	suites, exported := !core.OperatorFullSuite(env.Getenv), false
	lines := bucLines(command)
	for _, ln := range lines {
		words := bucWords(ln.text)
		if suites {
			if r := bucSuiteDenial(words, &exported); r != "" {
				return r
			}
		}
		for i := 0; i < len(words); i++ {
			if words[i] == "cd" && i+1 < len(words) {
				cur = bucResolve(env, words[i+1], cur)
				continue
			}
			if words[i] != "git" {
				continue
			}
			dir, j := cur, i+1
			for ; j < len(words) && strings.HasPrefix(words[j], "-"); j++ {
				if words[j] == "-C" && j+1 < len(words) {
					dir = bucResolve(env, words[j+1], dir)
				}
				if (words[j] == "-C" || words[j] == "-c") && j+1 < len(words) {
					j++
				}
			}
			if j >= len(words) {
				continue
			}
			rest := words[j+1:]
			switch verb := words[j]; {
			case verb == "stash" && len(rest) > 0 && bucStashVerbs[rest[0]] && !bucNamesStashRef(rest[1:]):
				return "Blocked: `git stash " + rest[0] + "` names no `stash@{N}`, so it acts on stash@{0}, which may " +
					"belong to another change — the stash list is shared by every worktree of the repository. " +
					"Never use git stash pop/apply/drop/branch except on an explicit `stash@{N}` made on the " +
					"current branch. If a worktree looks wrong, stop and report BLOCKED with the exact " +
					"`git status` output. To prove a regression test fails without the fix, save the fix's " +
					"production-file diff to a scratch patch (`git diff -- <fix files> > <scratch>.patch`), " +
					"`git apply -R` it, run the test, then `git apply` it back; never stash."
			case verb == "worktree" && len(rest) > 0 && rest[0] == "add":
				if t := bucWorktreeTarget(rest[1:]); t != "" && (!filepath.IsAbs(t) || strings.ContainsAny(t, "$`~")) {
					return "Blocked: `git worktree add` target `" + t + "` is not a literal absolute path — a relative " +
						"path or a variable may resolve inside a main checkout. Use\n\n  git -C <main checkout> " +
						"worktree add <main checkout>-worktrees/<name> -b <name> origin/<base>\n\nwith every path " +
						"written out absolutely."
				} else if top, _ := bucMainCheckout(env, t); top != "" {
					return "Blocked: `git worktree add` target `" + t + "` is inside the main checkout " + top +
						". Use\n\n  git -C " + top + " worktree add " + top + "-worktrees/<name> -b <name> origin/<base>"
				}
			case bucMainVerbs[verb]:
				if deny := bucMainDenial(env, dir); deny != "" {
					return deny
				}
				if agent != "" && (verb == "switch" || verb == "checkout" && !bucHasPathspec(rest)) {
					if deny := bucFlowHeadDenial(env, dir, verb); deny != "" {
						return deny
					}
				}
			}
			i = j
		}
	}
	if agent != "" {
		return bucTaskShellDenial(env, lines, cwd)
	}
	return ""
}

// bucLine is one logical line of a Bash command — backslash continuations joined — with the
// heredoc body it opens, if any.
type bucLine struct{ text, body string }

// bucLines splits command into logical lines, each carrying the heredoc body that follows it.
func bucLines(command string) []bucLine {
	var out []bucLine
	delim := ""
	raw := strings.Split(command, "\n")
	for k := 0; k < len(raw); k++ {
		line := raw[k]
		if delim != "" {
			if strings.TrimSpace(line) == delim {
				delim = ""
			} else {
				out[len(out)-1].body += line + "\n"
			}
			continue
		}
		for bucContinues(line) && k+1 < len(raw) {
			k++
			line = line[:len(line)-1] + raw[k]
		}
		if m := bucHeredocRE.FindStringSubmatch(strings.ReplaceAll(line, "<<<", "")); m != nil {
			delim = m[1]
		}
		out = append(out, bucLine{text: line})
	}
	return out
}

// bucWords is line read as shell words, falling back to blank-separated fields on a parse error.
func bucWords(line string) []string {
	words, err := bucSplit(line)
	if err != nil {
		return strings.Fields(line)
	}
	return words
}

// bucContinues is whether line ends in a live backslash-newline continuation: an odd run of
// trailing backslashes on a line with no comment. ponytail: any ` #` or leading `#` counts as a
// comment, quoted ones too — such a line is then read alone, missing only a command split across it.
func bucContinues(line string) bool {
	if strings.HasPrefix(strings.TrimSpace(line), "#") || strings.Contains(line, " #") || strings.Contains(line, "\t#") {
		return false
	}
	n := len(line) - len(strings.TrimRight(line, `\`))
	return n%2 == 1
}

// bucNamesStashRef is whether args, up to the next command separator, name a `stash@{N}`.
func bucNamesStashRef(args []string) bool {
	for _, a := range args {
		if strings.Trim(a, ";&|") == "" {
			return false
		}
		if bucStashRefRE.MatchString(a) {
			return true
		}
	}
	return false
}

// bucWorktreeTarget is the first non-option word of `git worktree add`'s arguments.
func bucWorktreeTarget(args []string) string {
	for k := 0; k < len(args); k++ {
		switch a := args[k]; {
		case a == "-b" || a == "-B" || a == "--reason":
			k++
		case strings.HasPrefix(a, "-"):
		default:
			return a
		}
	}
	return ""
}

// bucResolve is path made absolute against cwd, `~` expanded; "" when the path holds a `$` or
// backtick, or cwd is unknown.
func bucResolve(env core.Env, path, cwd string) string {
	switch {
	case path == "" || strings.ContainsAny(path, "$`"):
		return ""
	case path == "~" || strings.HasPrefix(path, "~/"):
		path = env.Getenv("HOME") + path[1:]
	}
	if filepath.IsAbs(path) {
		return filepath.Clean(path)
	}
	if cwd == "" {
		return ""
	}
	return filepath.Join(cwd, path)
}

// bucMainDenial is the reason path, lying in a main checkout on its default branch, is refused,
// else "".
func bucMainDenial(env core.Env, path string) string {
	top, git := bucMainCheckout(env, path)
	if top == "" {
		return ""
	}
	branch := git("branch", "--show-current")
	def, ok := strings.CutPrefix(git("symbolic-ref", "-q", "--short", "refs/remotes/origin/HEAD"), "origin/")
	if branch == "" || ok && branch != def || !ok && !bucFallbackDefs[branch] {
		return ""
	}
	return "Blocked: " + top + " is the main checkout of " + filepath.Base(top) + ", and it is on `" + branch +
		"`, the default branch. Agents never edit, stage, commit, stash or reset there. Work in a worktree:\n\n" +
		"  git -C " + top + " worktree add " + top + "-worktrees/<change> -b <change> origin/" + branch + "\n\n" +
		"then edit, commit and push there. `git -C " + top + " pull --ff-only` and reads are allowed. If the " +
		"user must act here, hand them the exact command to run with the `!` prefix."
}

// bucHasPathspec is whether args, up to the next command separator, hold a `--` followed by at
// least one path — a bare trailing `--` still lets checkout move HEAD.
func bucHasPathspec(args []string) bool {
	dashes := false
	for _, a := range args {
		switch {
		case a != "" && strings.Trim(a, "();|&") == "":
			return false
		case dashes:
			return true
		case a == "--":
			dashes = true
		}
	}
	return false
}

// bucFlowHeadDenial is the reason a subagent's `git <verb>` in dir, a linked worktree on a flow/*
// branch, is refused, else "".
func bucFlowHeadDenial(env core.Env, dir, verb string) string {
	d, git := bucGitAt(env, dir)
	if git == nil {
		return ""
	}
	gitDir := git("rev-parse", "--path-format=absolute", "--absolute-git-dir")
	if gitDir == "" || gitDir == git("rev-parse", "--path-format=absolute", "--git-common-dir") {
		return "" // no repository, or a main checkout
	}
	branch := git("branch", "--show-current")
	if !strings.HasPrefix(branch, "flow/") {
		return ""
	}
	return "Blocked: `git " + verb + "` would move HEAD of " + d + ", a change worktree on `" + branch +
		"` shared with the coordinator — leave HEAD alone. Read another commit with\n\n" +
		"  git show <sha>:<path>\n  git -C " + d + " worktree add --detach <path> <sha>\n\n" +
		"and report BLOCKED if the branch looks wrong."
}

// bucGitAt is the nearest existing directory to path and a git runner there; nil when path is "" or
// no directory of it exists.
func bucGitAt(env core.Env, path string) (string, func(...string) string) {
	if path == "" {
		return "", nil
	}
	d := path
	for st, err := os.Stat(d); err != nil || !st.IsDir(); st, err = os.Stat(d) {
		if filepath.Dir(d) == d {
			return "", nil
		}
		d = filepath.Dir(d)
	}
	return d, func(args ...string) string {
		out, rc, err := hookRun(env, hookBound(env, 5*time.Second), "", "git", append([]string{"-C", d}, args...)...)
		if err != nil || rc != 0 {
			return ""
		}
		return strings.TrimSpace(string(out))
	}
}

// bucMainCheckout is the top of the main checkout path lies in, on any branch, and a git runner
// there; "" when it lies in none — a linked worktree, or no repository. A path that does not exist
// yet is judged by its nearest existing directory.
func bucMainCheckout(env core.Env, path string) (string, func(...string) string) {
	_, git := bucGitAt(env, path)
	if git == nil {
		return "", nil
	}
	top, gitDir := git("rev-parse", "--show-toplevel"), git("rev-parse", "--path-format=absolute", "--absolute-git-dir")
	if top == "" || gitDir == "" || gitDir != git("rev-parse", "--path-format=absolute", "--git-common-dir") {
		return "", nil // no checkout, or a linked worktree
	}
	return top, git
}

// bucSplit splits line into shell words: blanks separate, '...' is literal, "..." honours
// a backslash before `"` and `\` only, a backslash elsewhere outside quotes escapes the next
// character, `#` outside quotes starts a comment, and a run of `();<>|&` is a word of its
// own. An unclosed quote or a trailing backslash is an error (the caller falls back to
// strings.Fields). ponytail: no $(...) or heredoc parsing; add if a bypass shows up.
func bucSplit(line string) ([]string, error) {
	var words []string
	var cur strings.Builder
	in := false // a word is open (an empty "" is a word)
	flush := func() {
		if in {
			words = append(words, cur.String())
			cur.Reset()
			in = false
		}
	}
	const punct = "();<>|&"
	for i := 0; i < len(line); i++ {
		switch c := line[i]; {
		case c == ' ' || c == '\t' || c == '\r' || c == '\n':
			flush()
		case c == '#':
			flush()
			return words, nil
		case strings.IndexByte(punct, c) >= 0:
			flush()
			j := i
			for j < len(line) && strings.IndexByte(punct, line[j]) >= 0 {
				j++
			}
			words = append(words, line[i:j])
			i = j - 1
		case c == '\\':
			if i+1 == len(line) {
				return nil, errors.New("no escaped character")
			}
			i++
			cur.WriteByte(line[i])
			in = true
		case c == '\'':
			end := strings.IndexByte(line[i+1:], '\'')
			if end < 0 {
				return nil, errors.New("no closing quotation")
			}
			cur.WriteString(line[i+1 : i+1+end])
			i += end + 1
			in = true
		case c == '"':
			in = true
			for i++; ; i++ {
				if i >= len(line) {
					return nil, errors.New("no closing quotation")
				}
				if line[i] == '"' {
					break
				}
				if line[i] == '\\' && i+1 < len(line) && (line[i+1] == '"' || line[i+1] == '\\') {
					i++
				}
				cur.WriteByte(line[i])
			}
		default:
			cur.WriteByte(c)
			in = true
		}
	}
	flush()
	return words, nil
}

var (
	bucGradleFullTasks = bucSet("test", "allTests", "check", "build", "assemble", "desktopTest", "wasmJsBrowserTest")
	bucGradleValueOpts = bucSet("-p", "--project-dir", "-x", "--exclude-task", "-b", "--build-file", "-c",
		"--settings-file", "-I", "--init-script", "-g", "--gradle-user-home", "--include-build", "--task", "--console",
		"--warning-mode", "--priority", "--project-cache-dir", "--max-workers", "-P", "-D")
	bucPlaywrightValueOpts = bucSet("-c", "--config", "--project", "--reporter", "-j", "--workers", "--retries",
		"--repeat-each", "--timeout", "--shard", "--max-failures", "--output", "--grep-invert", "--trace",
		"--global-timeout", "--tsconfig", "--browser", "--ui-host", "--ui-port")
	bucPlaywrightScopes = bucSet("--grep", "-g", "--test-list", "--list", "--help", "-h")
	bucNpmValueOpts     = bucSet("--prefix", "-w", "--workspace", "-C", "--dir", "--cwd", "--filter")
	bucNpmSuiteScripts  = bucSet("test:e2e", "test:e2e:full", "test:fidelity", "shots")
)

// bucSuiteDenial is the reason one line's words run an unscoped full suite, else "". The words are
// cut into simple commands at `;`, `&&`, `||`, `|`, `&` and parentheses; a redirection and its
// target (and a file-descriptor number before it) are dropped. *exported carries an
// `export FLOW_OPERATOR_FULL_SUITE=1` from one simple command to the rest of the call.
func bucSuiteDenial(words []string, exported *bool) string {
	var seg []string
	for i := 0; i <= len(words); i++ {
		var w string
		if i < len(words) {
			w = words[i]
		}
		switch {
		case i == len(words) || w != "" && strings.Trim(w, "();|&") == "":
			if r := bucSegmentSuite(seg, exported); r != "" {
				return r
			}
			seg = nil
		case w != "" && strings.Trim(w, "();<>|&") == "":
			if n := len(seg); n > 0 && strings.Trim(seg[n-1], "0123456789") == "" {
				seg = seg[:n-1]
			}
			i++
		default:
			seg = append(seg, w)
		}
	}
	return ""
}

// bucSegmentSuite is the reason one simple command runs an unscoped full suite, else "". The
// runner is found by word anywhere in it, so a wrapper (`env`, `timeout 900`, `npx`) passes
// through; FLOW_OPERATOR_FULL_SUITE=1 ahead of the runner allows it.
func bucSegmentSuite(seg []string, exported *bool) string {
	operator := *exported
	for k, w := range seg {
		switch base := filepath.Base(w); {
		case w == core.OperatorFullSuiteVar+"=1":
			operator = true
			*exported = *exported || seg[0] == "export"
		case operator:
		case base == "gradlew" || base == "gradle":
			if task := bucGradleFullTask(seg[k+1:]); task != "" {
				return "Blocked: `" + w + " " + task + "` runs a full Gradle suite — no `--tests` selector scopes it, and " +
					"agents run scoped tests only. Run one of\n\n  ./gradlew affectedTests\n  ./gradlew :<m>:smokeTest\n" +
					"  ./gradlew :shared:desktopSmokeTest\n  " + w + " " + task + " --tests '<selector>'\n\n" + bucOperatorHint
			}
		case base == "playwright" && k+1 < len(seg) && seg[k+1] == "test":
			if !bucPlaywrightScoped(seg[k+2:]) {
				return bucPlaywrightDenial("playwright test` names no spec and no `--grep")
			}
		case base == "npm" || base == "pnpm" || base == "yarn":
			if s := bucNpmSuiteScript(seg[k+1:]); s != "" {
				return bucPlaywrightDenial(base + " run " + s)
			}
		}
	}
	return ""
}

const bucOperatorHint = "A full suite is the operator's to start: hand them the exact command to run with " +
	core.OperatorFullSuiteVar + "=1 set, and never set that variable yourself."

func bucPlaywrightDenial(what string) string {
	return "Blocked: `" + what + "` runs a full Playwright suite, and agents run scoped tests only. Run one of\n\n" +
		"  npm run test:smoke\n  node scripts/specs-for-diff.mjs …\n  npx playwright test <spec>\n\n" + bucOperatorHint
}

// bucGradleFullTask is the first full-suite task among a Gradle invocation's arguments, "" when
// there is none or a `--tests` selector, `--dry-run` or `-m` makes the run harmless.
func bucGradleFullTask(args []string) string {
	full := ""
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch name, _, _ := strings.Cut(a, "="); {
		case name == "--tests" || a == "--dry-run" || a == "-m":
			return ""
		case bucGradleValueOpts[a]:
			i++
		case strings.HasPrefix(a, "-"):
		case full == "" && bucGradleFullTasks[a[strings.LastIndex(a, ":")+1:]]:
			full = a
		}
	}
	return full
}

// bucPlaywrightScoped is whether `playwright test`'s arguments name a spec path or filter, a
// `--grep` or `--test-list`, or only list or explain the tests.
func bucPlaywrightScoped(args []string) bool {
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch name, _, _ := strings.Cut(a, "="); {
		case bucPlaywrightScopes[name]:
			return true
		case bucPlaywrightValueOpts[a]:
			i++
		case !strings.HasPrefix(a, "-"):
			return true
		}
	}
	return false
}

// bucNpmSuiteScript is the full-suite script an npm, pnpm or yarn invocation's arguments run, else "".
func bucNpmSuiteScript(args []string) string {
	ran := false
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case bucNpmValueOpts[a]:
			i++
		case strings.HasPrefix(a, "-"):
		case !ran && (a == "run" || a == "run-script"):
			ran = true
		case bucNpmSuiteScripts[a]:
			return a
		default:
			return ""
		}
	}
	return ""
}
