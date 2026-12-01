// Command flow is the thin CLI every flow skill shells out to for state,
// stage marks and run records. It knows only flowd's HTTP API
// (internal/client) -- never SQL, never the daemon's internals. Every call
// is a plain HTTP request: a flowd that cannot be reached fails the call
// loudly (storeUnreachable, state.go) and nothing is queued for later.
package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/tweety53/agents/stats/internal/caller"
)

const usage = `usage: flow [-caller-agent <agent id>] <command> [arguments]

-caller-agent names the subagent making the call outright; without it, the
agent the block-unsafe-commands hook recorded for the call. A -session-token
left out is that agent's (flow stage -h).

commands:
  state get <name>    print the change's current state
  state set <name>    write the change's whole state, reading it from stdin
  state add-worktree <name> <abs-path> <merge-base>  merge one worktree into the change's record
  state list          enumerate every change the store holds for this project
  state resolve       print the change-name candidate set: source, complete, candidates, unreadable
  state dir           print the resolved project's state directory (one line, no store contact)
  stage begin <name>  record the start of one documented pipeline stage
  stage end <name>    record the end, outcome and metrics of a stage
  stage mark <name>   mark begin then end completed for each -stages key, in order
  record dispatch     record one subagent dispatch of a change's run record
  record finding      record one review-panel finding, or replace it
  record status       set one recorded finding's status
  record findings     print a change's findings as a JSON array
  record render       render a change's run record from the store
  record decision     record one run's dynamic decision, or replace it
  record decisions    print a change's recorded decisions as a JSON array
  interactive land     land a /flow-interactive request: rebase, check, push (see: flow interactive)
  policy get|grants|grant|revoke  read role pairs, manage operator grants (see: flow policy)
  tasks tick <change> <task-id>  flip a task's checkbox and its steps' checkboxes
  change save <name>   keep a change's tasks.md, self-review bundle and run reports in flowd (see: flow change)
  change file <name> <path>  print one saved file of a change
  self-review bundle   print a finished change's self-review context bundle (see: flow self-review)
  setup <harness> [project-dir] [--register-hooks]  the installer ./setup.sh builds and runs (global | claude-code | antigravity)
`

// handledSignals is the one list of signals this CLI treats as termination
// requests: main's NotifyContext consumes it and runStageWrap observes it
// (stage.go), so it is written once here and never copied -- a signal added
// to main only would desync the wrapper's 128+signal exit mapping.
var handledSignals = []os.Signal{os.Interrupt, syscall.SIGTERM}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), handledSignals...)
	defer stop()

	os.Exit(run(ctx, caller.Export(os.Args[1:]), os.Getenv, os.Stdin, os.Stdout, os.Stderr))
}

// run is the whole of main's logic, factored out so tests can drive it
// directly with in-memory streams and a cancellable context -- no
// subprocess needed, per go-cli's "testable main" pattern.
func run(ctx context.Context, args []string, getenv func(string) string, stdin io.Reader, stdout, stderr io.Writer) int {
	if rest, agent := caller.Strip(args); agent != "" {
		outer := getenv
		args, getenv = rest, func(k string) string {
			if k == caller.AgentEnv {
				return agent
			}
			return outer(k)
		}
	}
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}

	switch args[0] {
	case "state":
		return runState(ctx, args[1:], getenv, stdin, stdout, stderr)
	case "stage":
		return runStage(ctx, args[1:], getenv, stdin, stdout, stderr)
	case "record":
		return runRecord(ctx, args[1:], getenv, stdin, stdout, stderr)
	case "policy":
		return runPolicy(ctx, args[1:], getenv, stdout, stderr)
	case "tasks":
		return runTasks(ctx, args[1:], getenv, stdout, stderr)
	case "change":
		return runChange(ctx, args[1:], getenv, stdout, stderr)
	case "self-review":
		return runSelfReview(ctx, args[1:], getenv, stdout, stderr)
	case "setup":
		return runSetup(args[1:], getenv, stdout, stderr)
	case "interactive":
		return runInteractive(ctx, args[1:], getenv, stdout, stderr)
	default:
		fmt.Fprintf(stderr, "flow: unknown command %q\n", args[0])
		fmt.Fprint(stderr, usage)
		return 2
	}
}
