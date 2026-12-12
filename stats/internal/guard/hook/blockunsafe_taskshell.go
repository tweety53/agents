package hook

import (
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/tweety53/agents/stats/internal/guard/core"
)

var (
	bucTaskBranchRE = regexp.MustCompile(`.-t\d+$`)
	bucSedInPlaceRE = regexp.MustCompile(`^(-[nErsuz]*i|--in-place)`)
	bucPerlInPlace  = regexp.MustCompile(`^-[pnlaswW0-9]*i`)
	bucScriptWrite  = regexp.MustCompile(`write_text|write_bytes|\.write\(|writeFile|appendFile|fs\.write|` +
		`open\([^)]*,\s*(mode\s*=\s*)?['"][rbt]*[wax+][rwaxbt+]*['"]`)
	bucStdWriteRE   = regexp.MustCompile(`\bstd(out|err)\.write\(`)
	bucScriptRunner = regexp.MustCompile(`^(python[0-9.]*|node|nodejs)$`)
	// bucReadValueOpts are the options of the read commands that take the next word as their value.
	bucReadValueOpts = map[string]map[string]bool{
		"head": bucSet("-n", "-c"), "tail": bucSet("-n", "-c"),
		"grep": bucSet("-A", "-B", "-C", "-m", "-e", "-f", "--include", "--exclude", "--exclude-dir"),
		"rg": bucSet("-A", "-B", "-C", "-m", "-e", "-f", "-g", "-t", "-T", "-j", "-M", "-E", "--glob", "--type",
			"--type-not", "--max-count", "--max-depth", "--threads", "--sort", "--sortr"),
		"sed": bucSet("-e", "-f", "-l"),
	}
)

const bucBulkMarker = "# bulk-transform"

// bucTaskShellDenial is the reason a subagent's Bash call is refused for reading with the shell or
// editing with a script from a task worktree — a linked worktree on `<change>-t<digits>` — else "".
// Each line is cut into simple commands at `&&`, `||`, `;`, `&` and parentheses; a command after a
// `|` is a filter and passes. The directory is the call's cwd moved by `cd`. The worktree test runs
// only once a command looks denied. Any doubt passes.
func bucTaskShellDenial(env core.Env, lines []bucLine, cwd string) string {
	cur := cwd
	bulk := false
	for _, ln := range lines {
		bulk = bulk || strings.Contains(ln.text, bucBulkMarker) || strings.Contains(ln.body, bucBulkMarker)
	}
	for _, ln := range lines {
		var seg []string
		filter := false
		words := bucWords(ln.text)
		for i := 0; i <= len(words); i++ {
			var w string
			if i < len(words) {
				w = words[i]
			}
			switch {
			case i == len(words) || w != "" && strings.Trim(w, "();|&") == "":
				if len(seg) > 0 {
					if len(seg) >= 2 && seg[0] == "cd" {
						cur = bucResolve(env, seg[1], cur)
					} else if !filter {
						if reason, id := bucTaskSegmentDenial(seg, ln, bulk); reason != "" && bucSegmentInTask(env, seg, cur) {
							core.Reason(env, id)
							return reason
						}
					}
				}
				seg = nil
				filter = strings.Contains(w, "|") && !strings.Contains(w, "||")
			case w != "" && strings.Trim(w, "();<>|&") == "":
				if n := len(seg); n > 0 && strings.Trim(seg[n-1], "0123456789") == "" {
					seg = seg[:n-1]
				}
				i++
			default:
				seg = append(seg, w)
			}
		}
	}
	return ""
}

// bucSegmentInTask is whether the command runs in a task worktree: its directory, or any absolute
// path among its words, lies in one.
func bucSegmentInTask(env core.Env, seg []string, cur string) bool {
	if bucInTaskWorktree(env, cur) {
		return true
	}
	for _, w := range seg {
		if filepath.IsAbs(w) && !strings.ContainsAny(w, "$`") && bucInTaskWorktree(env, filepath.Clean(w)) {
			return true
		}
	}
	return false
}

// bucInTaskWorktree is whether dir lies in a linked worktree on a `<change>-t<digits>` branch.
func bucInTaskWorktree(env core.Env, dir string) bool {
	_, git := bucGitAt(env, dir)
	if git == nil {
		return false
	}
	gitDir := git("rev-parse", "--path-format=absolute", "--absolute-git-dir")
	if gitDir == "" || gitDir == git("rev-parse", "--path-format=absolute", "--git-common-dir") {
		return false
	}
	return bucTaskBranchRE.MatchString(git("branch", "--show-current"))
}

// bucTaskSegmentDenial is the reason one simple command (not a pipe filter) reads with the shell or
// edits with a script, with the reason id, else "". bulk is whether the call carries the
// `# bulk-transform` marker.
func bucTaskSegmentDenial(seg []string, ln bucLine, bulk bool) (string, string) {
	for len(seg) > 0 && strings.Contains(seg[0], "=") && !strings.HasPrefix(seg[0], "-") {
		seg = seg[1:]
	}
	if len(seg) == 0 {
		return "", ""
	}
	cmd, args := filepath.Base(seg[0]), seg[1:]
	switch {
	case cmd == "sed" && hasFlag(args, bucSedInPlaceRE) || cmd == "perl" && hasFlag(args, bucPerlInPlace):
		if !bulk {
			return bucScriptEditReason, "task-worktree-script-edit"
		}
	case bucScriptRunner.MatchString(cmd):
		scripted := strings.Contains(ln.text, "<<") || slices.ContainsFunc(args, func(a string) bool { return a == "-c" || a == "-e" || a == "-p" || a == "-" })
		if scripted && !bulk && bucScriptWrite.MatchString(bucStdWriteRE.ReplaceAllString(ln.text+"\n"+ln.body, "")) {
			return bucScriptEditReason, "task-worktree-script-edit"
		}
	case bucReadsFiles(cmd, args):
		return bucShellReadReason, "task-worktree-shell-read"
	}
	return "", ""
}

// hasFlag is whether any option word of args matches re.
func hasFlag(args []string, re *regexp.Regexp) bool {
	return slices.ContainsFunc(args, re.MatchString)
}

// bucReadsFiles is whether cmd with args reads a file or directory operand.
func bucReadsFiles(cmd string, args []string) bool {
	var operands []string
	patternFlag := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--":
			operands = append(operands, args[i+1:]...)
			i = len(args)
		case strings.HasPrefix(a, "-") && a != "-":
			if bucReadValueOpts[cmd][a] {
				patternFlag = patternFlag || a == "-e" || a == "-f"
				i++
			} else if cmd == "find" && !bucSet("-H", "-L", "-P")[a] {
				i = len(args) // find's expression starts here; operands before it are the paths
			}
		case cmd == "find" && (a == "!" || a == "("):
			i = len(args)
		default:
			operands = append(operands, a)
		}
	}
	switch cmd {
	case "cat", "head", "tail", "find":
		return len(operands) >= 1
	case "grep", "rg", "sed":
		if patternFlag {
			return len(operands) >= 1
		}
		return len(operands) >= 2
	}
	return false
}

const bucShellReadReason = "Blocked (task-worktree-shell-read): shell reads (`cat`, `head`, `tail`, `grep`, `rg`, `find`, `sed -n`) " +
	"on files are not allowed in a task worktree. Use `Read` (with `offset`/`limit`), `Grep` and `Glob` with " +
	"absolute worktree paths — they take absolute paths directly, so no `cd` is needed. A pipe filter " +
	"(`./gradlew … | grep …`), `git`, `ls`, `wc`, `jq` and build tools stay allowed."

const bucScriptEditReason = "Blocked (task-worktree-script-edit): `sed -i`, `perl -i` and python/node scripts that write files " +
	"are not allowed for code edits in a task worktree. Use `Edit` / `Write`. For a genuine bulk or regex " +
	"transform, put the literal marker `" + bucBulkMarker + "` in the command (the script body) to let it through."
