// Command flow-guard runs the flow guards. Each is called as
// `flow-guard <name> [arguments]`, the binary `setup.sh global` builds from
// the main checkout into ~/.local/bin (installGuardBinary,
// stats/cmd/flow/setup.go). The guards live in
// internal/guard and its subpackages, one file each, registered by name in
// guard.Registry; each guard's Go file's leading comment is its canonical
// contract — arguments, environment overrides, verdict lines, the
// stdout/stderr split and exit codes. This command only dispatches to them.
//
// Exit 2 on a missing or unregistered guard name: a usage error, never read
// as a guard's answer. Past the name, a failure of this command is the named
// guard's own cannot-answer code (guard.CannotAnswer).
package main

import (
	"fmt"
	"io"
	"os"
	"time"

	"github.com/tweety53/agents/stats/internal/caller"
	"github.com/tweety53/agents/stats/internal/guard"
	"github.com/tweety53/agents/stats/internal/guard/core"
	"github.com/tweety53/agents/stats/internal/records"
)

const usage = "usage: flow-guard <name> [arguments]\n\nruns guard <name>; its contract is the leading comment of its Go file under stats/internal/guard/\n"

// registry is guard.Registry, named here so telemetry.go's dispatched and
// run read the same map.
var registry = guard.Registry

// builtRepoRoot is the checkout setup.sh global built this binary from, set
// with -ldflags -X; it is exported as FLOW_GUARD_REPO_ROOT, over any inherited
// value, for the guards that read their skills and prompts from it.
var builtRepoRoot string

func main() {
	exportBuiltRoot()
	os.Args = append(os.Args[:1], callerArgs(os.Args[1:])...)
	os.Exit(runAndRecord(os.Args[1:], os.Stdout, os.Stderr, os.Getenv, workingDir))
}

// exportBuiltRoot sets FLOW_GUARD_REPO_ROOT to builtRepoRoot when one was baked in.
func exportBuiltRoot() {
	if builtRepoRoot != "" {
		_ = os.Setenv("FLOW_GUARD_REPO_ROOT", builtRepoRoot)
	}
}

// callerArgs is args less a `-caller-agent <id>` right after the guard name,
// the agent exported to this process and its children (internal/caller).
func callerArgs(args []string) []string {
	if len(args) == 0 {
		return args
	}
	return append([]string{args[0]}, caller.Export(args[1:])...)
}

// runAndRecord runs the guard args name and records the run's telemetry.
func runAndRecord(args []string, stdout, stderr io.Writer, getenv func(string) string, workingDir func() string) int {
	start := time.Now()
	reasons := &core.Reasons{}
	code := run(args, reasons, stdout, stderr)
	if name, ok := dispatched(args); ok {
		if dir := workingDir(); dir != "" {
			wt := guardWorktree(args, dir)
			if !gitCheckout(wt) {
				wt = dir // an argument that is no git checkout: record under the cwd
			}
			recordRun(getenv, wt, name, code, reasons.IDs(), reasons.Headless(), reasons.Change(), reasons.Wait(), time.Since(start))
		}
	}
	return code
}

// run dispatches args to its guard, recording the guard's reason ids into
// reasons.
func run(args []string, reasons *core.Reasons, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}
	fn, ok := registry[args[0]]
	if !ok {
		fmt.Fprintf(stderr, "flow-guard: unknown guard %s\n", args[0])
		return 2
	}
	cwd, err := os.Getwd()
	if err != nil {
		fmt.Fprintf(stderr, "flow-guard: cannot read the working directory: %v\n", err)
		core.Reason(core.Env{Reasons: reasons}, "cannot-read-working-dir")
		return core.CannotAnswer(args[0])
	}
	return fn(args[1:], core.Env{Getenv: os.Getenv, LookupEnv: os.LookupEnv, Dir: cwd, Stdin: os.Stdin, Reasons: reasons, Nest: nester(os.Getenv), SlotGate: true, HookRuns: records.HookRunsPath(os.Getenv)}, stdout, stderr)
}

// nester is core.Env.Nest: a guard a driving guard runs in process, recorded
// as its own run, as runAndRecord records a dispatched one.
func nester(getenv func(string) string) func(string, core.Func, []string, core.Env, io.Writer, io.Writer) int {
	return func(name string, fn core.Func, args []string, env core.Env, stdout, stderr io.Writer) int {
		start := time.Now()
		reasons := &core.Reasons{}
		env.Reasons = reasons
		code := fn(args, env, stdout, stderr)
		wt := guardWorktree(append([]string{name}, args...), env.Dir)
		if !gitCheckout(wt) {
			wt = env.Dir
		}
		recordRun(getenv, wt, name, code, reasons.IDs(), reasons.Headless(), reasons.Change(), reasons.Wait(), time.Since(start))
		return code
	}
}
