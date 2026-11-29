// Command flow is the thin CLI every flow skill shells out to for
// state. `state get`/`state set` know only HTTP (internal/client) and the
// on-disk fallback format (internal/fallback) -- never SQL, never the
// daemon's internals -- so that fallback path is testable with the daemon
// absent, exactly as design.md's "Boundaries" section requires.
//
// `journal flush` (journal.go) is the one deliberate exception: an
// explicit, on-demand operator command to reconcile the journal right now,
// not a pipeline write on the hot path, so it talks to internal/store and
// internal/reconcile directly rather than through flowd's HTTP API.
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
  stage wrap <name>   mark begin, run the work named after --, mark end
  stage mark <name>   mark begin then end completed for each -stages key, in order
  stage keys          print every documented stage key, one per line
  record dispatch     record one subagent dispatch of a change's run record
  record finding      record one review-panel finding, or replace it
  record status       set one recorded finding's status
  record findings     print a change's findings as a JSON array
  record render       render a change's run record from the store
  record journal-count  count a change's record writes still pending in the journal
  record cost-status  print how many of a change's dispatches carry no cost figure, and why
  record handoff-lines  print the handoff's Records and Costs lines
  record decision     record one run's dynamic decision, or replace it
  record decisions    print a change's recorded decisions as a JSON array
  interactive land     land a /flow-interactive request: rebase, check, push (see: flow interactive)
  decision render     print the ## Decision block for a decision.json (see: flow decision)
  journal flush        replay every pending journal entry into the store
  policy get|grants|grant|revoke  read role pairs, manage operator grants (see: flow policy)
  pricing reprice      price every stage run and dispatch since a date again (see: flow pricing)
  tasks tick <change> <task-id>  flip a task's checkbox and its steps' checkboxes
  tasks count <change> record one observation of a plan's task count
  hazard add/remove    record, or retire, one per-project hazard (see: flow hazard)
  hazards              print a project's hazards as a JSON array
  suite record/list    time a command and record its runtime; read recorded suite runtimes (see: flow suite)
  spec record/list     mark a spec file as run; read the per-spec last-run inventory (see: flow spec)
  change save <name>   keep a change's tasks.md, self-review bundle and run reports in flowd (see: flow change)
  change file <name> <path>  print one saved file of a change
  self-review bundle   print a finished change's self-review context bundle (see: flow self-review)
  confidence tags|record  list the confidence-estimate tags in use; file one estimate below 100% (see: flow confidence)
  jira transition      move an issue to a pipeline position via flowd (see: flow jira)
  workspace-id <name>  print a change's workspace id, derived from its name
  stats bottlenecks    rank where the last N changes spent wall-clock time (see: flow stats)
  stats trace <change> print a change as Chrome trace JSON for Perfetto (see: flow stats)
  setup <harness> [project-dir] [--register-hooks]  the installer ./setup.sh builds and runs (claude-code | global | antigravity | skills <harness>)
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
	case "decision":
		return runDecision(ctx, args[1:], stdout, stderr)
	case "hazard":
		return runHazard(ctx, args[1:], getenv, stdout, stderr)
	case "hazards":
		return runHazards(ctx, args[1:], getenv, stdout, stderr)
	case "suite":
		return runSuite(ctx, args[1:], getenv, stdout, stderr)
	case "spec":
		return runSpec(ctx, args[1:], getenv, stdout, stderr)
	case "journal":
		return runJournal(ctx, args[1:], getenv, stdout, stderr)
	case "policy":
		return runPolicy(ctx, args[1:], getenv, stdout, stderr)
	case "pricing":
		return runPricing(ctx, args[1:], getenv, stdout, stderr)
	case "tasks":
		return runTasks(ctx, args[1:], getenv, stdout, stderr)
	case "change":
		return runChange(ctx, args[1:], getenv, stdout, stderr)
	case "self-review":
		return runSelfReview(ctx, args[1:], getenv, stdout, stderr)
	case "confidence":
		return runConfidence(ctx, args[1:], getenv, stdout, stderr)
	case "jira":
		return runJira(ctx, args[1:], getenv, stdout, stderr)
	case "workspace-id":
		return runWorkspaceID(ctx, args[1:], stdout, stderr)
	case "stats":
		return runStats(ctx, args[1:], getenv, stdout, stderr)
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
