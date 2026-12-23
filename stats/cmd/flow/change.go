package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/tweety53/agents/stats/internal/client"
)

const changeUsage = `usage: flow change save [-addr url] [-timeout dur] [-C dir] <name>
       flow change file [-addr url] [-timeout dur] [-C dir] <name> <path>

save keeps the files of a change that outlive its worktree in flowd
(KAN-1073): tasks.md, plan.md and self-review-context.md under
<wt>/.flow/changes/<name>/, <wt> the git worktree -C names (default: cwd). Each is optional: a
change holding none saves nothing and exits 0. It also keeps every *-report-*.md and
visual-manifest-*.json under .flow/changes/<name>/ of that worktree and of every
other worktree the change's record names, each as
reports.<repository>.<file>; one that cannot be read or saved is skipped. The plan stage runs it once the plan is decided, so a
live change whose worktree loses its plan still shows its tasks; every
/flow* cleanup runs it once more, before the worktrees are removed. A second save replaces the bodies.

file prints one saved file's body on stdout; exit 1 when flowd holds none.

Both exit 2 when flowd cannot be reached, and on a usage mistake.
`

// changeSavedFiles are the files of a change's directory that outlive its
// worktree, each saved under its own name.
// remove-change-worktrees' save gate mirrors this list.
var changeSavedFiles = []string{"tasks.md", "plan.md", "self-review-context.md"}

// runChange implements `flow change save|file`.
func runChange(ctx context.Context, deps cmdDeps, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, changeUsage)
		return 2
	}
	var want int
	switch args[0] {
	case "save":
		want = 1
	case "file":
		want = 2
	default:
		fmt.Fprintf(stderr, "flow: unknown change command %q\n", args[0])
		fmt.Fprint(stderr, changeUsage)
		return 2
	}

	fset := flag.NewFlagSet("flow change "+args[0], flag.ContinueOnError)
	fset.SetOutput(stderr)
	var f recordIdentityFlags
	registerRecordConnFlags(fset, &f, getenv)
	if err := fset.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		fmt.Fprint(stderr, changeUsage)
		return 2
	}
	noteAddrUsage(fset, stderr, f.addr, getenv)
	if fset.NArg() != want {
		fmt.Fprintf(stderr, "flow: change %s takes %d argument(s), got %d\n", args[0], want, fset.NArg())
		fmt.Fprint(stderr, changeUsage)
		return 2
	}
	name := fset.Arg(0)
	dir, err := deps.workDir(f.dir)
	if err != nil {
		fmt.Fprintf(stderr, "flow: %v\n", err)
		return 1
	}
	f.dir = dir
	projectKey, _, err := deps.projectKey(f.dir)
	if err != nil {
		fmt.Fprintf(stderr, "flow: resolve project key: %v\n", err)
		return 1
	}

	if args[0] == "file" {
		body, err := callRecord(ctx, deps, f.addr, f.timeout, func(ctx context.Context, cl *client.Client) (string, error) {
			return cl.GetChangeFile(ctx, projectKey, name, fset.Arg(1))
		})
		if code := changeCallExit(err, "file", stderr); code != 0 {
			return code
		}
		_, _ = io.WriteString(stdout, body)
		return 0
	}

	wt, err := deps.gitRoot(f.dir)
	if err != nil {
		fmt.Fprintf(stderr, "flow: change save: %s is not inside a git worktree: %v\n", f.dir, err)
		return 1
	}
	// A missing file is skipped, while one that exists but cannot be read exits 1.
	var files, bodies []string
	for _, file := range changeSavedFiles {
		b, err := os.ReadFile(filepath.Join(changeRoot(wt, name), file))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			fmt.Fprintf(stderr, "flow: change save: %v\n", err)
			return 1
		}
		files = append(files, file)
		bodies = append(bodies, string(b))
	}
	reports, reportBodies := changeReports(ctx, deps, f, projectKey, name, wt)
	files, bodies = append(files, reports...), append(bodies, reportBodies...)
	for i, file := range files {
		_, err := callRecord(ctx, deps, f.addr, f.timeout, func(ctx context.Context, cl *client.Client) (struct{}, error) {
			return struct{}{}, cl.PutChangeFile(ctx, projectKey, name, file, bodies[i])
		})
		if code := changeCallExit(err, "save", stderr); code != 0 && !strings.HasPrefix(file, "reports.") {
			return code
		}
	}
	return 0
}

// changeCallExit maps one flowd call's error onto the command's exit code:
// a store answer refusing or not holding the record is 1, an unreachable
// store 2.
func changeCallExit(err error, verb string, stderr io.Writer) int {
	switch {
	case err == nil:
		return 0
	case errors.Is(err, client.ErrNotFound), errors.Is(err, client.ErrRecordRejected):
		fmt.Fprintf(stderr, "flow: change %s: %v\n", verb, err)
		return 1
	default:
		storeUnreachable(stderr, err)
		return 2
	}
}

// changeReports reads every dispatch report and measure manifest the run
// left under .flow/changes/<name>/ of wt and of every other worktree the
// change's record names, each by its saved path reports.<repository>.<file>,
// <repository> the worktree's main checkout's basename. Reports are evidence,
// never a gate: a record that cannot be read leaves wt alone, a worktree or
// file that cannot be read is skipped, and a report flowd refuses is named
// on stderr and leaves the save's exit alone.
func changeReports(ctx context.Context, deps cmdDeps, f recordIdentityFlags, projectKey, name, wt string) (files, bodies []string) {
	dirs := []string{wt}
	var record struct {
		Worktrees map[string]json.RawMessage `json:"worktrees"`
	}
	if body, err := getChange(ctx, deps, f.addr, f.timeout, projectKey, name); err == nil && json.Unmarshal(body, &record) == nil {
		others := slices.Sorted(maps.Keys(record.Worktrees))
		dirs = append(dirs, slices.DeleteFunc(others, func(d string) bool { return d == wt })...)
	}
	for _, dir := range dirs {
		_, main, err := deps.projectKey(dir)
		if err != nil {
			continue
		}
		for _, pattern := range []string{"*-report-*.md", "visual-manifest-*.json"} {
			matches, _ := filepath.Glob(filepath.Join(changeRoot(dir, name), pattern))
			for _, m := range matches {
				b, err := os.ReadFile(m)
				if err != nil {
					continue
				}
				saved := "reports." + filepath.Base(main) + "." + filepath.Base(m)
				files, bodies = append(files, saved), append(bodies, string(b))
			}
		}
	}
	return files, bodies
}
