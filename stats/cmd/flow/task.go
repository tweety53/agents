package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/tweety53/agents/stats/internal/guard/integrate"
)

const taskUsage = `usage: flow task checkout [-C dir] [-base branch] <change> <unit>
       flow task merge [-C dir] <change> t<id>
       flow task merge [-C dir] -route route [-pr-url url|none] <change> r<n>
       flow task clean [-C dir] <change> <unit>

<unit> is t<id>, r<n> or mutation-<round>. -C (default: cwd) is the repo's
change worktree for t<id> and mutation-<round>, the project's main checkout
for r<n>.

checkout creates the unit's worktree, or reuses a t<id> or r<n> one, runs
worktree_setup and prepare-workspace --create in it, and prints
"worktree: <path>" and the workspace variables. -base is for an r<n> in a
repo with no recorded base.

merge t<id> merges a task's branch into the change branch, ticks the task in the
change's tasks.md and cleans up as clean does; it can be run again after a
failure. Exit 3: no Task-Id: <id> commit, or a dirty task worktree, and nothing
was changed. Exit 4: a conflict; the merge was aborted and the task's worktree
and branch were removed, so the task has to be done again.

merge r<n> lands a request: it rebases onto origin/<base>, checks for a clean
tree, tracked scratch files and a green lint list, and pushes. -route, as the
operator named it, is "merge and push", "pull request" or "manual"; the last
two push the request's own branch and leave the base alone. It prints
"commit: <sha>", "base: <sha>" and, for a pull request, "pr: <url>". When gh
cannot open the pull request, run it again with -pr-url; none says there is
no pull request.

clean removes the unit's worktree, branch and workspace. An r<n> that is
dirty, or neither landed nor equal to its pushed branch, is refused.

Exit 0 done, 1 refused or a step failed, 2 usage.
`

func runTask(ctx context.Context, deps cmdDeps, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, taskUsage)
		return 2
	}
	verb := args[0]
	if verb != "checkout" && verb != "merge" && verb != "clean" {
		fmt.Fprintf(stderr, "flow: unknown task command %q\n", verb)
		fmt.Fprint(stderr, taskUsage)
		return 2
	}
	fset := flag.NewFlagSet("flow task "+verb, flag.ContinueOnError)
	fset.SetOutput(stderr)
	fset.Usage = func() { fmt.Fprint(stderr, taskUsage) }
	dir := fset.String("C", "", "the repo's change worktree, or the main checkout for r<n> (default: cwd)")
	base, route, prURL := "", "", ""
	if verb == "checkout" {
		fset.StringVar(&base, "base", "", "the base branch of an r<n> in a repo with no recorded base")
	}
	if verb == "merge" {
		fset.StringVar(&route, "route", "", "how an r<n> lands, as the operator named it")
		fset.StringVar(&prURL, "pr-url", "", "the pull request opened by hand, or none")
	}
	pos, err := parseInterspersed(fset, args[1:])
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	if err != nil {
		return 2 // the flag set printed the error and the usage
	}
	if len(pos) != 2 {
		fmt.Fprintln(stderr, "flow: expected exactly two arguments, the change name and the unit")
		fmt.Fprint(stderr, taskUsage)
		return 2
	}
	d, err := deps.workDir(*dir)
	if err != nil {
		fmt.Fprintf(stderr, "flow: %v\n", err)
		return 1
	}
	env := deps.guardEnv(getenv, d)
	switch verb {
	case "checkout":
		return integrate.TaskCheckout(env, d, pos[0], pos[1], base, stdout, stderr)
	case "merge":
		landing := strings.HasPrefix(pos[1], "r")
		noURL := false
		fset.Visit(func(f *flag.Flag) {
			landing = landing || f.Name == "route" || f.Name == "pr-url"
			noURL = noURL || f.Name == "pr-url" && prURL == ""
		})
		if noURL {
			fmt.Fprintln(stderr, "flow: -pr-url is empty; it takes an http(s) URL or none")
			return 2
		}
		if landing {
			return integrate.TaskLand(env, d, pos[0], pos[1], route, prURL, changeStage(ctx, deps, pos[0], getenv, stdout, stderr), stdout, stderr)
		}
		openPlan := func(worktree, id string) (integrate.TaskPlan, error) {
			return openTaskPlan(ctx, deps, getenv, worktree, pos[0], id)
		}
		return integrate.TaskMerge(env, d, pos[0], pos[1], openPlan, stdout, stderr)
	}
	return integrate.TaskClean(env, d, pos[0], pos[1], stdout, stderr)
}

// changeStage runs `flow stage <args>` on the change's own project, whichever
// repository args' -C names.
func changeStage(ctx context.Context, deps cmdDeps, change string, getenv func(string) string, stdout, stderr io.Writer) func(args ...string) int {
	return func(args ...string) int {
		if deps.Project == "" {
			dir := args[slices.Index(args, "-C")+1]
			dirKey, _, err := deps.projectKey(dir)
			if err != nil {
				fmt.Fprintf(stderr, "flow: resolve project key: %v\n", err)
				return 1
			}
			if deps.Project, err = changeProject(ctx, deps, resolveRecordsAddr(getenv), defaultTimeout, dirKey, change); err != nil {
				return storeUnreachable(stderr, err)
			}
		}
		return runStage(ctx, deps, args, getenv, strings.NewReader(""), stdout, stderr)
	}
}
