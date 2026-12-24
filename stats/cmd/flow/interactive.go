package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/tweety53/agents/stats/internal/guard/core"
	"github.com/tweety53/agents/stats/internal/guard/gitops"
)

const interactiveUsage = `usage: flow interactive close [-addr url] [-timeout dur] [-C main-checkout] <name>
`

// runInteractive routes `flow interactive`.
func runInteractive(ctx context.Context, deps cmdDeps, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, interactiveUsage)
		return 2
	}
	switch args[0] {
	case "close":
		return runInteractiveClose(ctx, deps, args[1:], getenv, stdout, stderr)
	default:
		fmt.Fprint(stderr, interactiveUsage)
		return 2
	}
}

// runInteractiveClose saves the session's change files, stops worktree
// processes, removes the session worktree and local/remote branch, and marks
// the change FINISHED.
func runInteractiveClose(ctx context.Context, deps cmdDeps, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	fset := flag.NewFlagSet("flow interactive close", flag.ContinueOnError)
	fset.SetOutput(stderr)
	var addr string
	registerRecordsAddrFlag(fset, &addr, getenv)
	timeout := fset.Duration("timeout", defaultTimeout, "store request timeout")
	mainDir := fset.String("C", "", "main checkout directory (default: cwd)")
	if err := fset.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		fmt.Fprint(stderr, interactiveUsage)
		return 2
	}
	if fset.NArg() != 1 {
		fmt.Fprint(stderr, interactiveUsage)
		return 2
	}
	name := fset.Arg(0)
	d, err := deps.workDir(*mainDir)
	if err != nil {
		fmt.Fprintf(stderr, "flow: %v\n", err)
		return 2
	}
	*mainDir = d
	physical, err := filepath.EvalSymlinks(*mainDir)
	if err != nil {
		physical = *mainDir
	}
	wt := filepath.Join(core.SiblingRoot(physical), name)
	if fi, err := os.Stat(wt); err == nil && fi.IsDir() {
		if code := runChange(ctx, deps, []string{"save", "-addr", addr, "-timeout", timeout.String(), "-C", wt, name}, getenv, io.Discard, stderr); code != 0 {
			return code
		}
		gitops.StopProcesses(deps.guardEnv(getenv, *mainDir), []string{wt}, io.Discard)
		if out, err := deps.gitCombined(*mainDir, "worktree", "remove", wt); err != nil {
			fmt.Fprintf(stderr, "flow: interactive close: git worktree remove %s: %v: %s\n", wt, err, strings.TrimSpace(out))
			return 1
		}
	}
	_, _ = deps.gitCombined(*mainDir, "branch", "-D", name)
	_, _ = deps.gitCombined(*mainDir, "push", "origin", "--delete", name)

	var getBuf strings.Builder
	if code := runStateGet(ctx, deps, []string{"-addr", addr, "-timeout", timeout.String(), "-C", *mainDir, name}, getenv, &getBuf, stderr); code != 0 {
		return code
	}
	var rec map[string]any
	if err := json.Unmarshal([]byte(getBuf.String()), &rec); err != nil {
		fmt.Fprintf(stderr, "flow: interactive close: parse state: %v\n", err)
		return 1
	}
	rec["state"] = "FINISHED"
	rec["updatedBy"] = "/flow-interactive close"
	delete(rec, "synthetic")
	body, err := json.Marshal(rec)
	if err != nil {
		fmt.Fprintf(stderr, "flow: interactive close: marshal state: %v\n", err)
		return 1
	}
	if code := runStateSet(ctx, deps, []string{"-addr", addr, "-timeout", timeout.String(), "-C", *mainDir, name}, getenv, strings.NewReader(string(body)), stdout, stderr); code != 0 {
		return code
	}
	fmt.Fprintln(stdout, string(body))
	return 0
}
