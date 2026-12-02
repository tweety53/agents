package plans

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/tweety53/agents/stats/internal/guard/core"
	"github.com/tweety53/agents/stats/internal/guard/gitops"
)

// flow-guard write-panel-diff — write one review-panel diff (skills/flow/review-panel.md).
//
// Usage:
//
//	flow-guard write-panel-diff final      <canonical-wt> <wt> <merge-base> [<wt> <merge-base>...]
//	flow-guard write-panel-diff late-fix   <canonical-wt> <wt> <fix-start-sha> [...]
//	flow-guard write-panel-diff fix-round <N> <canonical-wt> <wt> <fix-base> [...]
//
// Writes final-review.diff | late-fix.diff | fix-round-<N>.diff into
// <canonical-wt>/.superpowers/sdd/ atomically (a temp file renamed over the
// target) and prints its path. A `final` write also removes any late-fix.diff:
// a full pass 1 makes it stale, and a slot must never read it in its place.
//
// The diff is sectioned per worktree, in argument order, each section opened by
//
//	# worktree: <wt> — merge base <sha>
//
// naming the worktree's own second argument. final-review.diff alone opens with
//
//	# final-review.diff — working tree vs merge-base, unstaged changes included
//
// Each section is that worktree's `git diff --irreversible-delete` over:
//
//	final       git diff <merge-base>          (the working tree: staged and unstaged)
//	late-fix    git diff <fix-start-sha>       (the working tree)
//	fix-round   git diff <fix-base>..HEAD
//
// so a deleted file shows as its header alone; its old body is
// `git show <sha>:<path>`, the sha its section's header names.
//
// A worktree whose own .flow/project.md declares `## panel diff exclude`
// has every path one of that fence's globs matches left out: each git diff
// ends `-- . ':(glob,exclude)<glob>'...` (skills/flow-contracts/core.md).
//
// Exit 0 written; 2 cannot answer — a usage error, a worktree that is no
// directory or no git worktree, a sha that does not resolve in it, or a git
// failure — with nothing written.
func init() {
	core.Registry["write-panel-diff"] = writePanelDiff
}

const wpdUsage = "usage: flow-guard write-panel-diff final <canonical-wt> <wt> <merge-base> [<wt> <merge-base>...]\n" +
	"       flow-guard write-panel-diff late-fix <canonical-wt> <wt> <fix-start-sha> [<wt> <fix-start-sha>...]\n" +
	"       flow-guard write-panel-diff fix-round <N> <canonical-wt> <wt> <fix-base> [<wt> <fix-base>...]\n"

var wpdNumber = regexp.MustCompile(`^[0-9]+$`)

func writePanelDiff(args []string, env core.Env, stdout, stderr io.Writer) int {
	usage := func() int {
		fmt.Fprint(stderr, wpdUsage)
		core.Reason(env, "usage")
		return 2
	}
	if len(args) == 0 {
		return usage()
	}
	kind, args := args[0], args[1:]
	var file string
	switch kind {
	case "final":
		file = "final-review.diff"
	case "late-fix":
		file = "late-fix.diff"
	case "fix-round":
		if len(args) == 0 || !wpdNumber.MatchString(args[0]) {
			return usage()
		}
		file, args = "fix-round-"+args[0]+".diff", args[1:]
	default:
		return usage()
	}
	if len(args) < 3 || (len(args)-1)%2 != 0 {
		return usage()
	}
	canon, rest := args[0], args[1:]
	if !core.IsDir(core.Abs(env, canon)) {
		fmt.Fprintf(stderr, "write-panel-diff: %s is not a directory — cannot determine anything\n", canon)
		core.Reason(env, "not-a-directory")
		return 2
	}
	gitBin, ok := core.ResolveGit(env, "write-panel-diff", stderr)
	if !ok {
		core.Reason(env, "git-unresolved")
		return 2
	}

	var diff bytes.Buffer
	if kind == "final" {
		diff.WriteString("# final-review.diff — working tree vs merge-base, unstaged changes included\n")
	}
	for i := 0; i < len(rest); i += 2 {
		wt, base := rest[i], rest[i+1]
		if !wpdValid(env, wt, base, gitBin, stderr) {
			core.Reason(env, "invalid-worktree")
			return 2
		}
		// The range each kind reads, as the prose recipes spelled it.
		var rng []string
		switch kind {
		case "final", "late-fix":
			rng = []string{base}
		case "fix-round":
			rng = []string{base + "..HEAD"}
		}
		out, err := panelGit(env, gitBin, wt, append(append([]string{"diff", "--irreversible-delete"}, rng...), wpdExcludes(core.Abs(env, wt))...)...).Output()
		if err != nil {
			fmt.Fprintf(stderr, "write-panel-diff: git diff %v failed in %s\n", rng, wt)
			core.Reason(env, "git-diff-failed")
			return 2
		}
		fmt.Fprintf(&diff, "# worktree: %s — merge base %s\n", wt, base)
		diff.Write(out)
	}

	dir := core.Abs(env, canon) + "/.superpowers/sdd"
	path := canon + "/.superpowers/sdd/" + file
	if err := os.MkdirAll(dir, 0o755); err != nil {
		fmt.Fprintf(stderr, "write-panel-diff: %v\n", err)
		core.Reason(env, "cannot-write-diff")
		return 2
	}
	if err := wpdWriteAtomic(filepath.Join(dir, file), diff.Bytes()); err != nil {
		fmt.Fprintf(stderr, "write-panel-diff: %v\n", err)
		core.Reason(env, "cannot-write-diff")
		return 2
	}
	// A final write opens a full pass 1, so a late-fix.diff left by an
	// earlier run is stale by construction: removed, so no slot can read it
	// in place of final-review.diff.
	if kind == "final" {
		if err := os.Remove(filepath.Join(dir, "late-fix.diff")); err != nil && !errors.Is(err, fs.ErrNotExist) {
			fmt.Fprintf(stderr, "write-panel-diff: %v\n", err)
			core.Reason(env, "cannot-write-diff")
			return 2
		}
	}
	fmt.Fprintln(stdout, path)
	return 0
}

// wpdExcludes is the pathspec tail that leaves out of a worktree's panel
// diff every path a glob of its own .flow/project.md's `## panel diff
// exclude` fence matches -- `-- . ':(glob,exclude)<glob>'...` -- or nil when
// the worktree declares none.
func wpdExcludes(wt string) []string {
	globs := gitops.Fenced(core.ProjectSection(filepath.Join(wt, ".flow", "project.md"), "panel diff exclude"))
	if len(globs) == 0 {
		return nil
	}
	tail := []string{"--", "."}
	for _, g := range globs {
		tail = append(tail, ":(glob,exclude)"+strings.TrimSpace(g))
	}
	return tail
}

// wpdWriteAtomic writes body to a temp file beside path and renames it over
// path, so a reader never sees a half-written diff.
func wpdWriteAtomic(path string, body []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	// CreateTemp's 0600 would differ from the recipe's `>` redirection.
	err = f.Chmod(0o644)
	if err == nil {
		_, err = f.Write(body)
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(f.Name(), path)
	}
	if err != nil {
		_ = os.Remove(f.Name())
	}
	return err
}

// wpdValid is true when worktree is a directory, a git worktree, and
// mergebase resolves to a commit inside it; false, with stderr naming the
// failed check, otherwise.
func wpdValid(env core.Env, worktree, mergebase, gitBin string, stderr io.Writer) bool {
	const prog = "write-panel-diff"
	switch {
	case worktree == "" || mergebase == "":
		fmt.Fprint(stderr, wpdUsage)
	case !core.IsDir(core.Abs(env, worktree)):
		fmt.Fprintf(stderr, "%s: %s is not a directory — cannot determine anything\n", prog, worktree)
	case panelGit(env, gitBin, worktree, "rev-parse", "--git-dir").Run() != nil:
		fmt.Fprintf(stderr, "%s: %s is not a git worktree — cannot determine anything\n", prog, worktree)
	// --end-of-options: a merge base shaped like an option is read as a
	// revision, fails to resolve, and is reported as such.
	case panelGit(env, gitBin, worktree, "rev-parse", "--verify", "--end-of-options", mergebase+"^{commit}").Run() != nil:
		fmt.Fprintf(stderr, "%s: merge base '%s' does not resolve in %s\n", prog, mergebase, worktree)
	default:
		return true
	}
	return false
}

// panelGit runs gitBin -C worktree args from env's directory, its stderr
// discarded, as the library's `2>/dev/null` calls do. core.quotePath=false
// prints a non-ASCII path as itself, not as a quoted octal escape.
func panelGit(env core.Env, gitBin, worktree string, args ...string) *exec.Cmd {
	cmd := exec.Command(gitBin, append([]string{"-C", worktree, "-c", "core.quotePath=false"}, args...)...)
	cmd.Dir = env.Dir
	// GIT_CONFIG_GLOBAL is forwarded from env: a
	// no-op in production, the tests' /dev/null under test.
	if env.LookupEnv != nil {
		if v, ok := env.LookupEnv("GIT_CONFIG_GLOBAL"); ok {
			cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+v)
		}
	}
	return cmd
}
