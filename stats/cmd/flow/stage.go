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
	"regexp"
	"strings"
	"time"

	"github.com/tweety53/agents/stats/internal/caller"
	"github.com/tweety53/agents/stats/internal/client"
	"github.com/tweety53/agents/stats/internal/stages"
)

// defaultHarness is used when `stage begin` is not told which harness is
// running it (-harness, or the FLOW_HARNESS environment variable).
// stage_runs.harness is NOT NULL (design.md's data model), so this must
// never be empty -- "unknown" is an honest value the harvester and every
// statistics view can filter on, distinct from a harness that genuinely
// wrote no transcript (design.md's own tokens_available flag, task 10).
// This is also the one and only place a stage run's harness is ever
// recorded: `stage end` carries no harness of its own, deliberately --
// see internal/api's ApplyEndStageMark doc comment (task 10's post-commit
// review, finding F1) for why deriving tokens_available from anything an
// end mark supplies, rather than from this recorded value, was unsound.
const defaultHarness = "unknown"

const stageUsage = `usage: flow stage begin [-addr url] [-timeout dur] [-C dir] [-harness name] [-session id] [-request n]
                          -command cmd -stage key [-session-token token] [<change> | -change name | -jira-key KEY]
       flow stage end [-addr url] [-timeout dur] [-C dir] [-request n]
                        -command cmd -stage key -outcome outcome
                        [-fix-rounds n] [-panel-rounds n] [-findings json] [-reason line] [-screenshot path] [<change> | -change name | -jira-key KEY]
       flow stage mark [-addr url] [-timeout dur] [-C dir] [-harness name] [-session id]
                        -command cmd -stages key,key,... [-session-token token] [-no-jira] [-new-session reason]
                        [<change> | -change name | -jira-key KEY]
       flow stage completed [-addr url] [-timeout dur] [-C dir] -stage key <change>

-stage takes a stage KEY, not its prose name -- one of README.md's "The steps a run marks"
table's Key column; an undocumented key is
rejected before it ever reaches the store.

stage completed answers whether the store holds a run of -stage for
<change> that ended completed: exit 0 yes, 1 no, 2 the store cannot be
reached or a usage mistake (KAN-1073: integrate's land step checks
flow.self-review this way).

-request tags a begin with the /flow-interactive request it works on: a
positive integer, refused (exit 2) with any other -command. A begin closes
its session's still-open runs of the same request, and its session's own
still-open runs of any request that has already ended. On an end, -request
closes that request's open run only.

-jira-key records a /flow-plan session against its Jira key before the change
exists; it replaces the <change> argument and is accepted for the plan.session
stage only.

With no change named, the change is the branch (less spectre/) of the
checkout holding -C, when that checkout carries .superpowers/sdd/<name>
or spectre/changes/<name>. With no -harness, $FLOW_HARNESS, else
claude-code under CLAUDECODE=1, else unknown. With no -session-token, the
calling agent's token, cc-<$CLAUDE_CODE_SESSION_ID>-<agent> -- the agent
being -caller-agent, else the one the block-unsafe-commands hook recorded for
the call, else main -- and with no harness session id,
<change>-<UTC time of the mark>.

-session-token, where given, must be a literal, unique token this command
writes -- never a shell substitution ("$(...)", a backtick, or "$VAR"): the
transcript records the command text before the shell expands it, so a
substitution would be recorded identically by every caller and identify
nothing.

This CLI can only reject a substitution shape it can still see -- write
-session-token $T (unquoted or double-quoted) and the calling shell expands
$T to its value before this program ever runs, so the value this program
receives is an ordinary literal and passes every check here, while the
transcript still records the unexpanded "$T" and the mark binds nothing.
There is no fix at this layer: type the literal token itself on the command
line, not a variable holding it.
`

func runStage(ctx context.Context, deps cmdDeps, args []string, getenv func(string) string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "flow: stage: a command is required (flow stage -h for usage)")
		return 2
	}

	switch args[0] {
	case "begin":
		return runStageBegin(ctx, deps, args[1:], getenv, stderr)
	case "end":
		return runStageEnd(ctx, deps, args[1:], getenv, stderr)
	case "mark":
		return runStageMark(ctx, deps, args[1:], getenv, stderr)
	case "completed":
		return runStageCompleted(ctx, deps, args[1:], getenv, stderr)
	case "-h", "-help", "--help":
		fmt.Fprint(stderr, stageUsage)
		return 0
	default:
		stageErr(stderr, args[0], errors.New("unknown stage command"))
		return 2
	}
}

// stageErr prints a stage verb's error as the one line every `flow stage`
// error takes, pointing at -h rather than dumping the usage block, which
// drowned the error it followed.
func stageErr(stderr io.Writer, verb string, err error) {
	fmt.Fprintf(stderr, "flow: stage %s: %v (flow stage -h for usage)\n", verb, err)
}

// stageIdentityFlags is common to `stage begin` and `stage end`: the store
// connection, the working directory the project key resolves from, and
// the command/stage identity every mark carries.
type stageIdentityFlags struct {
	addr    string
	timeout time.Duration
	dir     string
	command string
	stage   string
	name    string
	jiraKey string
	change  string
	// dirGiven records an explicit -C; finishStageIdentityFlags fills an
	// absent one with the cwd, which gatePanelFindingsClosed must not take
	// for the change's checkout (kan-1025).
	dirGiven bool
}

func registerStageIdentityFlags(fset *flag.FlagSet, f *stageIdentityFlags, getenv func(string) string) {
	registerRecordsAddrFlag(fset, &f.addr, getenv)
	fset.DurationVar(&f.timeout, "timeout", defaultTimeout, "store request timeout")
	fset.StringVar(&f.dir, "C", "", "resolve the project key as if run from this directory (default: cwd)")
	fset.StringVar(&f.command, "command", "", "the flow command this stage belongs to, e.g. /flow")
	fset.StringVar(&f.stage, "stage", "", "the stage key, exactly as README.md's Level 1 table's Key column documents it -- never its prose name")
	fset.StringVar(&f.change, "change", "", "the change name, in place of the <change> argument (kan-1037)")
	fset.StringVar(&f.jiraKey, "jira-key", "", "record against this Jira key instead of a change name -- /flow-plan's plan.session only")
}

func finishStageIdentityFlags(deps cmdDeps, fset *flag.FlagSet, pos []string, f *stageIdentityFlags) error {
	f.dirGiven = f.dir != ""
	if f.dir == "" {
		wd, err := os.Getwd()
		if err != nil {
			return fmt.Errorf("resolve working directory: %w", err)
		}
		f.dir = wd
	}
	if f.jiraKey == "" && f.change == "" && len(pos) == 0 {
		f.change = inferChange(deps, f.dir)
	}
	switch {
	case f.jiraKey != "" && f.change == "" && len(pos) == 0:
		f.name = ""
	case f.jiraKey == "" && f.change != "" && len(pos) == 0:
		f.name = f.change
	case f.jiraKey == "" && f.change == "" && len(pos) == 1:
		f.name = pos[0]
	default:
		return fmt.Errorf("expected exactly one argument, the change name, or -change or -jira-key with no argument")
	}
	if f.command == "" || f.stage == "" {
		return fmt.Errorf("-command and -stage are both required")
	}
	return nil
}

// resolveHarness returns harnessFlag if set, else FLOW_HARNESS, else
// claude-code where Claude Code's CLAUDECODE=1 is set, else defaultHarness
// -- never empty, since stage_runs.harness is NOT NULL.
func resolveHarness(harnessFlag string, getenv func(string) string) string {
	if harnessFlag != "" {
		return harnessFlag
	}
	if v := getenv("FLOW_HARNESS"); v != "" {
		return v
	}
	if getenv("CLAUDECODE") == "1" {
		return "claude-code"
	}
	return defaultHarness
}

// sessionIDFromEnv returns the harness session id from the environment
// (CLAUDE_CODE_SESSION_ID), or nil when it is unset.
func sessionIDFromEnv(getenv func(string) string) *string {
	if v := getenv("CLAUDE_CODE_SESSION_ID"); v != "" {
		return &v
	}
	return nil
}

// sessionTokenShellVarPattern matches a "$" immediately followed by a shell
// variable-name character ($VAR, $HOME, $_x) -- the third of the three
// substitution shapes validateSessionToken rejects. It deliberately does not
// match a bare "$" or "$$" (a PID expansion) on their own: design.md and
// tasks.md name exactly three shapes ("$(", a backtick, and "$" followed
// by a name), and this is the pattern for the third.
//
// internal/api/stages.go's validateSessionTokenShape carries the identical
// pattern and the identical reasoning, server side -- see its own doc
// comment for why the two are not shared code.
var sessionTokenShellVarPattern = regexp.MustCompile(`\$[A-Za-z_]`)

// validateSessionToken rejects a sessionToken that cannot identify anything: one
// carrying a shell-substitution shape a caller's own shell would expand
// before the transcript is ever written.
//
// Why each shape is rejected: `tool_use.input.command` -- what a later
// harvest cycle (KAN-172, task 2) reads a transcript for -- records the
// command text exactly as it was handed to the tool, before the shell
// ever expands it. A sessionToken built from `$(...)`, a backtick, or `$VAR`
// therefore lands in every calling session's transcript as the identical,
// unexpanded literal, and discriminates nothing between them -- design.md's
// "the sessionToken is a literal, never a shell substitution".
//
// This is the CLI-side half of the check; internal/api's
// validateSessionTokenShape is the server-side half, run again on every mark
// as defence in depth, exactly as stages.Validate
// is checked in both places for an undocumented stage key.
//
// A KNOWN, UNCLOSEABLE GAP (tasks.md task 1b): this check, and its
// server-side twin, both operate on the string this process's own argv
// carries -- and argv is populated by the calling shell *after* it has
// already expanded any `$VAR`. A caller who writes `-session-token $T`
// hands this function the literal value of $T, indistinguishable here
// from a token the caller typed by hand; the transcript records the
// command exactly as typed, i.e. still carrying `$T`, so the token this
// function saw and validated never appears in any transcript at all. Nothing
// observable at this layer -- not argv, not the environment, not the
// process tree -- carries the pre-expansion command text, so no check
// here can catch this shape: rejecting it would require rejecting every
// ordinary literal too, which is exactly the false-negative-over-false-
// positive trade this file's own package doc (tasks.md's "Global
// Constraints") forbids inverting.
//
// The actual defence against this shape lives downstream, not here:
// internal/harvest's Watcher already treats a token that never matches
// any transcript as a run to give up on after a bounded number of
// resolution cycles, logging a warning rather than binding it silently
// (Watcher.resolveSessionTokens's `case 0` branch, gated by
// maxSessionTokenResolutionCycles) -- the same bounded-give-up path a
// token from `$(...)`, a backtick, or `$VAR` written *without* the shell
// getting to expand it (e.g. inside single quotes) already falls into if
// this function's three rejections above were ever bypassed. That
// warning is the only place in this system able to observe "this
// specific token was recorded here but is absent everywhere it should
// appear" -- the CLI, by construction, only ever sees one command's
// worth of already-expanded argv and can never compare it against a
// transcript.
func validateSessionToken(sessionToken string) error {
	switch {
	case strings.Contains(sessionToken, "$("):
		return fmt.Errorf("-session-token %q contains a command substitution \"$(...)\" -- "+
			"the transcript records the command text before the shell expands it, "+
			"so this value would be recorded identically by every caller and identify nothing; "+
			"write a literal token instead", sessionToken)
	case strings.Contains(sessionToken, "`"):
		return fmt.Errorf("-session-token %q contains a backtick -- backtick command substitution is expanded by "+
			"the shell after the transcript already recorded the unexpanded text, "+
			"so this value would be recorded identically by every caller and identify nothing; "+
			"write a literal token instead", sessionToken)
	case sessionTokenShellVarPattern.MatchString(sessionToken):
		return fmt.Errorf("-session-token %q contains a shell variable reference ($VAR) -- "+
			"the transcript records the command text before the shell expands it, "+
			"so this value would be recorded identically by every caller and identify nothing; "+
			"write a literal token instead", sessionToken)
	}
	return nil
}

// defaultSessionToken is the token a mark given no -session-token carries:
// the calling agent's (internal/caller) under a harness session, else the
// change name (or the -jira-key mark's name) and the mark's UTC time
// to the second.
func defaultSessionToken(f stageIdentityFlags, getenv func(string) string) string {
	if t := caller.Token(getenv); t != "" {
		return t
	}
	return markName(f) + "-" + time.Now().UTC().Format("20060102T150405Z")
}

// warnNoOpenStageRun prints the KAN-700 diagnosis on a stage end the store
// answered with no open stage run: the store was reached and gave a
// definitive answer, so the failure is a bookkeeping slip -- the begin was
// never recorded, or another session closed the run -- and the message
// names it instead of the store-unreachable line an outage gets.
func warnNoOpenStageRun(stderr io.Writer, name, stage string) {
	fmt.Fprintf(stderr, "⚠ flow: no open stage run for %s/%s — was `stage begin` recorded?\n", name, stage)
}

// runStageBegin implements `flow stage begin`. It validates the stage
// key against internal/stages' documented table -- README.md's Level 1
// table, transcribed there -- before ever contacting the store: an
// undocumented stage key is a defect in the caller, not a store failure,
// so it is reported and exits 2 (a usage error). A refusal exits 1, and so
// does a flowd that cannot be reached (storeUnreachable).
func runStageBegin(ctx context.Context, deps cmdDeps, args []string, getenv func(string) string, stderr io.Writer) int {
	fset := flag.NewFlagSet("flow stage begin", flag.ContinueOnError)
	fset.SetOutput(io.Discard)
	var f stageIdentityFlags
	registerStageIdentityFlags(fset, &f, getenv)
	harnessFlag := fset.String("harness", "", "the harness running this mark (default: $FLOW_HARNESS, else \"claude-code\" under CLAUDECODE=1, else \"unknown\")")
	sessionFlag := fset.String("session", "", "the harness session id, if known; defaults to CLAUDE_CODE_SESSION_ID when set")
	sessionTokenFlag := fset.String("session-token", "", "a literal, unique token this run generates once and passes unchanged on every mark it makes -- never a shell substitution -- so the daemon can later bind every stage run carrying it to the session that made it (optional: defaults to <change>-<UTC start time>)")
	requestFlag := fset.Int("request", 0, "the /flow-interactive request this run works on, a positive integer (only with -command /flow-interactive)")
	pos, err := parseInterspersed(fset, args)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprint(stderr, stageUsage)
			return 0
		}
		stageErr(stderr, "begin", err)
		return 2
	}
	noteAddrUsage(fset, stderr, f.addr, getenv)
	if err := finishStageIdentityFlags(deps, fset, pos, &f); err != nil {
		stageErr(stderr, "begin", err)
		return 2
	}
	request, err := requestFromFlag(fset, f.command, *requestFlag)
	if err != nil {
		stageErr(stderr, "begin", err)
		return 2
	}
	if *sessionTokenFlag == "" {
		*sessionTokenFlag = defaultSessionToken(f, getenv)
	}
	if err := validateSessionToken(*sessionTokenFlag); err != nil {
		stageErr(stderr, "begin", err)
		return 2
	}

	if err := stages.Validate(stages.Command(f.command), f.stage); err != nil {
		stageErr(stderr, "begin", err)
		return 2
	}
	projectKey, mainCheckout, err := deps.projectKey(f.dir)
	if err != nil {
		fmt.Fprintf(stderr, "flow: resolve project key: %v\n", err)
		return 1
	}

	// The transcript records a mark's command text before the shell expands
	// it, so a token written as -session-token $TOKEN is never found by the
	// harvester's search (internal/harvest's sessionTokensInMark). A row
	// born with its session_id already set skips that search entirely
	// (store.UnresolvedSessionTokens selects session_id IS NULL): binding
	// from CLAUDE_CODE_SESSION_ID here, when the caller did not pass
	// -session, makes the mark self-attributing on that harness. The token
	// search remains the fallback for a mark made where it is unset.
	var sessionID *string
	switch {
	case *sessionFlag != "":
		sessionID = sessionFlag
	default:
		sessionID = sessionIDFromEnv(getenv)
	}
	req := client.BeginStageRequest{
		ProjectKey:       projectKey,
		MainCheckoutPath: mainCheckout,
		ChangeName:       f.name,
		Harness:          resolveHarness(*harnessFlag, getenv),
		SessionID:        sessionID,
		SessionToken:     *sessionTokenFlag,
		Command:          f.command,
		Stage:            f.stage,
		StartedAt:        time.Now(),
		JiraKey:          f.jiraKey,
		Request:          request,
	}

	result, beginErr := beginStage(ctx, deps, f.addr, f.timeout, req)
	switch {
	case beginErr == nil:
		warnSupersededRuns(stderr, result)
		return 0
	case errors.Is(beginErr, client.ErrUndocumentedStage), errors.Is(beginErr, client.ErrStageMarkRejected), errors.Is(beginErr, client.ErrRefused):
		// The store was reached and answered "no" -- either the same
		// mistake this CLI's own stages.Validate call above should have
		// already caught (ErrUndocumentedStage), or some other rejection
		// of the request (ErrStageMarkRejected, e.g. a missing required
		// field). Report it and exit non-zero either way: this is the
		// store answering correctly.
		fmt.Fprintf(stderr, "flow: stage begin refused: %v\n", beginErr)
		return 1
	default:
		return storeUnreachable(stderr, beginErr)
	}
}

// requestFromFlag is the -request a begin or end was given: nil when absent,
// an error when given with a command other than /flow-interactive or as a
// non-positive number.
func requestFromFlag(fset *flag.FlagSet, command string, n int) (*int, error) {
	given := false
	fset.Visit(func(fl *flag.Flag) { given = given || fl.Name == "request" })
	if !given {
		return nil, nil
	}
	if command != string(stages.FlowInteractive) {
		return nil, fmt.Errorf("-request is only valid with -command %s, not %s", stages.FlowInteractive, command)
	}
	if n <= 0 {
		return nil, fmt.Errorf("-request must be a positive integer, got %d", n)
	}
	return &n, nil
}

// markName returns the name a stage mark is reported under: f.name when
// set, else a synthetic "plan-<jira key, lowercased>" name for a -jira-key
// mark, which carries no change name of its own.
func markName(f stageIdentityFlags) string {
	if f.name != "" {
		return f.name
	}
	return "plan-" + strings.ToLower(f.jiraKey)
}

// warnSupersededRuns prints the daemon's supersession report (KAN-618):
// a begin that landed while this session's earlier stage run was still
// open is a marking slip -- that run's end mark never landed -- and the
// superseded rows it leaves read as gaps in the work unless the write
// itself names them. A warning, never a refusal: the run is recorded
// exactly as asked.
func warnSupersededRuns(stderr io.Writer, result client.BeginStageResult) {
	if len(result.Superseded) == 0 {
		return
	}
	units := "s"
	if len(result.Superseded) == 1 {
		units = ""
	}
	fmt.Fprintf(stderr, "flow: warning: this stage begin superseded %d still-open run%s of the same session (the end mark never landed):\n", len(result.Superseded), units)
	for _, r := range result.Superseded {
		fmt.Fprintf(stderr, "  %s %s attempt %d (stage run %d)\n", r.Command, r.Stage, r.Attempt, r.ID)
	}
}

// beginStage calls the store's stage-begin endpoint under addr/timeout,
// recovering from any panic in the client path and reporting it as
// client.ErrUnavailable.
func beginStage(ctx context.Context, deps cmdDeps, addr string, timeout time.Duration, req client.BeginStageRequest) (result client.BeginStageResult, err error) {
	defer func() {
		if r := recover(); r != nil {
			result, err = client.BeginStageResult{}, fmt.Errorf("%w: recovered panic: %v", client.ErrUnavailable, r)
		}
	}()

	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cl := deps.client(addr, timeout)
	return cl.BeginStage(reqCtx, req)
}

// runStageEnd implements `flow stage end`. It resolves no stage run id
// itself -- the daemon finds the currently open run for
// (project, change, command, stage), exactly as design.md's own example
// (`flow stage end --change ... --outcome completed`) never names one
// either. Its exits mirror runStageBegin's; a definitive "no open stage
// run" answer exits 1 too.
func runStageEnd(ctx context.Context, deps cmdDeps, args []string, getenv func(string) string, stderr io.Writer) int {
	fset := flag.NewFlagSet("flow stage end", flag.ContinueOnError)
	fset.SetOutput(io.Discard)
	var f stageIdentityFlags
	registerStageIdentityFlags(fset, &f, getenv)
	outcome := fset.String("outcome", "", "the stage's outcome, e.g. completed")
	fixRounds := fset.Int("fix-rounds", -1, "metrics.fix_rounds, if this stage tracked fix rounds")
	panelRounds := fset.Int("panel-rounds", -1, "metrics.panel_rounds, if this stage ran a review panel")
	findings := fset.String("findings", "", "metrics.findings_by_severity, as a JSON object")
	reason := fset.String("reason", "", "metrics.reason, why the stage ended as it did -- one line, for a failed outcome")
	screenshot := fset.String("screenshot", "", "metrics.screenshot, the screenshot a UI check read -- an existing file, recorded as its absolute path")
	requestFlag := fset.Int("request", 0, "close only this /flow-interactive request's open run, a positive integer (only with -command /flow-interactive)")
	pos, err := parseInterspersed(fset, args)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprint(stderr, stageUsage)
			return 0
		}
		stageErr(stderr, "end", err)
		return 2
	}
	noteAddrUsage(fset, stderr, f.addr, getenv)
	if err := finishStageIdentityFlags(deps, fset, pos, &f); err != nil {
		stageErr(stderr, "end", err)
		return 2
	}
	if *outcome == "" {
		stageErr(stderr, "end", errors.New("-outcome is required"))
		return 2
	}
	request, err := requestFromFlag(fset, f.command, *requestFlag)
	if err != nil {
		stageErr(stderr, "end", err)
		return 2
	}

	if err := stages.Validate(stages.Command(f.command), f.stage); err != nil {
		stageErr(stderr, "end", err)
		return 2
	}

	if *screenshot != "" {
		shot := *screenshot
		if !filepath.IsAbs(shot) {
			shot = filepath.Join(f.dir, shot) // relative to -C, as every other path here
		}
		abs, err := filepath.Abs(shot)
		if err == nil {
			var fi os.FileInfo
			if fi, err = os.Stat(abs); err == nil && !fi.Mode().IsRegular() {
				err = errors.New("not a regular file")
			}
		}
		if err != nil {
			stageErr(stderr, "end", fmt.Errorf("-screenshot %s: %w", *screenshot, err))
			return 2
		}
		*screenshot = abs
	}

	metrics, err := buildEndMetrics(*fixRounds, *panelRounds, *findings, *reason, *screenshot)
	if err != nil {
		stageErr(stderr, "end", err)
		return 2
	}

	projectKey, _, err := deps.projectKey(f.dir)
	if err != nil {
		fmt.Fprintf(stderr, "flow: resolve project key: %v\n", err)
		return 1
	}

	req := client.EndStageRequest{
		ProjectKey: projectKey,
		ChangeName: f.name,
		Command:    f.command,
		Stage:      f.stage,
		EndedAt:    time.Now(),
		Outcome:    *outcome,
		Metrics:    metrics,
		JiraKey:    f.jiraKey,
		// The caller's own token, the one its begin defaulted to, so the
		// store closes this caller's run and not another session's in the
		// same stage; empty outside a harness session.
		SessionToken: caller.Token(getenv),
		Request:      request,
	}

	_, endErr := endStage(ctx, deps, f.addr, f.timeout, req)
	switch {
	case endErr == nil:
		return 0
	case errors.Is(endErr, client.ErrUndocumentedStage), errors.Is(endErr, client.ErrStageMarkRejected), errors.Is(endErr, client.ErrRefused):
		fmt.Fprintf(stderr, "flow: stage end refused: %v\n", endErr)
		return 1
	case errors.Is(endErr, client.ErrNotFound):
		// The store was reached and answered definitively: no open
		// stage run matches. That is a bookkeeping slip, not an
		// outage -- name the missing begin (KAN-700).
		// It exits 1: an end that closes nothing is not a success, and
		// a zero exit let the slip go unnoticed (KAN-1132).
		warnNoOpenStageRun(stderr, markName(f), f.stage)
		return 1
	default:
		return storeUnreachable(stderr, endErr)
	}
}

// buildEndMetrics assembles the metrics patch `stage end`'s own flags
// describe -- fix_rounds and panel_rounds only when their flag was
// explicitly given (a negative sentinel default distinguishes "not
// given" from "given as 0", since 0 fix rounds is a real, meaningful
// value design.md's own metrics table documents), and
// findings_by_severity only when -findings was given, validated as JSON
// before it is ever sent. Returns nil (no metrics call at all) when none
// of its flags were given -- MergeMetrics requires a non-nil patch
// (store.ErrNilMetricsPatch), and an empty PATCH would be a wasted round
// trip for a `stage end` that only carries an outcome.
//
// This deliberately carries no harness parameter, and never has:
// tokens_available -- whether this stage run's token metrics can ever be
// harvested -- is derived server-side, from the harness `stage begin`
// already recorded on the row, not from anything an end mark supplies.
// See internal/api's ApplyEndStageMark and its withTokensUnavailable
// helper for where that now lives, and their doc comments for why (task
// 10's post-commit review, finding F1): an end mark carrying its own,
// separately-resolved harness could disagree with the one actually
// recorded at begin, and design.md's own canonical
// `flow stage end --change ... --outcome completed` example never
// passes -harness at all, so a claude-code run ended without it would
// have been marked unavailable despite being genuinely measured.
func buildEndMetrics(fixRounds, panelRounds int, findings, reason, screenshot string) (json.RawMessage, error) {
	patch := map[string]json.RawMessage{}
	if fixRounds >= 0 {
		patch["fix_rounds"] = json.RawMessage(fmt.Sprintf("%d", fixRounds))
	}
	if panelRounds >= 0 {
		patch["panel_rounds"] = json.RawMessage(fmt.Sprintf("%d", panelRounds))
	}
	if findings != "" {
		if !json.Valid([]byte(findings)) {
			return nil, fmt.Errorf("-findings must be valid JSON, got %q", findings)
		}
		patch["findings_by_severity"] = json.RawMessage(findings)
	}
	if reason != "" {
		r, err := json.Marshal(reason)
		if err != nil {
			return nil, fmt.Errorf("encode reason: %w", err)
		}
		patch["reason"] = r
	}
	if screenshot != "" {
		r, err := json.Marshal(screenshot)
		if err != nil {
			return nil, fmt.Errorf("encode screenshot: %w", err)
		}
		patch["screenshot"] = r
	}
	if len(patch) == 0 {
		return nil, nil
	}
	out, err := json.Marshal(patch)
	if err != nil {
		return nil, fmt.Errorf("encode metrics: %w", err)
	}
	return out, nil
}

// endStage calls the store's stage-end endpoint under addr/timeout,
// recovering from any panic in the client path exactly as beginStage does.
func endStage(ctx context.Context, deps cmdDeps, addr string, timeout time.Duration, req client.EndStageRequest) (result client.BeginStageResult, err error) {
	defer func() {
		if r := recover(); r != nil {
			result, err = client.BeginStageResult{}, fmt.Errorf("%w: recovered panic: %v", client.ErrUnavailable, r)
		}
	}()

	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cl := deps.client(addr, timeout)
	return cl.EndStage(reqCtx, req)
}

// runStageMark implements `flow stage mark`: for each -stages key in order,
// a `stage begin` then a `stage end -outcome completed` -- the marks of a
// stage the caller has nothing to run for. Every key is validated before
// any store call, so one bad key leaves no earlier key half-marked; every
// other flag is checked by the first begin, still before any store call.
// Each half runs through runStageBegin/runStageEnd themselves, so the
// exits and the refusals are theirs; the
// first nonzero exit stops the run and is returned.
func runStageMark(ctx context.Context, deps cmdDeps, args []string, getenv func(string) string, stderr io.Writer) int {
	fset := flag.NewFlagSet("flow stage mark", flag.ContinueOnError)
	fset.SetOutput(io.Discard)
	var f stageIdentityFlags
	registerStageIdentityFlags(fset, &f, getenv)
	stagesFlag := fset.String("stages", "", "comma-separated stage keys, each marked begin then end completed, in order")
	fset.String("harness", "", "the harness running this mark (default: $FLOW_HARNESS, else \"claude-code\" under CLAUDECODE=1, else \"unknown\")")
	fset.String("session", "", "the harness session id, if known; defaults to CLAUDE_CODE_SESSION_ID when set")
	fset.String("session-token", "", "a literal, unique token this run generates once and passes unchanged on every mark it makes (optional: defaults to <change>-<UTC start time>)")
	noJira := fset.Bool("no-jira", false, "/flow-interactive session start: the operator chose no Jira issue")
	newSession := fset.String("new-session", "", "/flow-interactive session start: why the operator chose a new session over the idle open one")
	pos, err := parseInterspersed(fset, args)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprint(stderr, stageUsage)
			return 0
		}
		stageErr(stderr, "mark", err)
		return 2
	}
	noteAddrUsage(fset, stderr, f.addr, getenv)
	if *stagesFlag == "" || f.stage != "" {
		stageErr(stderr, "mark", errors.New("takes -stages, never -stage"))
		return 2
	}
	// The session-start choices block-unsafe-commands' interactive start gate asks for, recorded
	// as the end reason of every key marked.
	var choices []string
	if *noJira {
		choices = append(choices, "no jira")
	}
	if *newSession != "" {
		choices = append(choices, "new session: "+strings.Join(strings.Fields(*newSession), " "))
	}
	if len(choices) > 0 && f.command != "/flow-interactive" {
		stageErr(stderr, "mark", errors.New("-no-jira and -new-session belong to -command /flow-interactive only"))
		return 2
	}
	keys := strings.Split(*stagesFlag, ",")
	for _, key := range keys {
		if err := stages.Validate(stages.Command(f.command), key); err != nil {
			stageErr(stderr, "mark", err)
			return 2
		}
	}

	// The halves get this call's explicit flags back, plus the resolved
	// -addr so neither repeats the FLOW_ADDR note printed above.
	beginArgs := []string{"-addr=" + f.addr}
	endArgs := []string{"-addr=" + f.addr, "-outcome=" + stages.OutcomeCompleted}
	if len(choices) > 0 {
		endArgs = append(endArgs, "-reason="+strings.Join(choices, "; "))
	}
	fset.Visit(func(fl *flag.Flag) {
		arg := "-" + fl.Name + "=" + fl.Value.String()
		switch fl.Name {
		case "addr", "stages", "no-jira", "new-session":
		case "harness", "session", "session-token":
			beginArgs = append(beginArgs, arg)
		default:
			beginArgs = append(beginArgs, arg)
			endArgs = append(endArgs, arg)
		}
	})
	for _, key := range keys {
		stage := []string{"-stage=" + key}
		if rc := runStageBegin(ctx, deps, append(append(stage, beginArgs...), pos...), getenv, stderr); rc != 0 {
			return rc
		}
		if rc := runStageEnd(ctx, deps, append(append(stage, endArgs...), pos...), getenv, stderr); rc != 0 {
			return rc
		}
	}
	return 0
}

// runStageCompleted is `flow stage completed`: exit 0 when the change holds
// a completed run of -stage, 1 when it does not, 2 when flowd cannot answer.
func runStageCompleted(ctx context.Context, deps cmdDeps, args []string, getenv func(string) string, stderr io.Writer) int {
	fset := flag.NewFlagSet("flow stage completed", flag.ContinueOnError)
	fset.SetOutput(io.Discard)
	var addr string
	registerRecordsAddrFlag(fset, &addr, getenv)
	timeout := fset.Duration("timeout", defaultTimeout, "store request timeout")
	dir := fset.String("C", ".", "the change's repository")
	stage := fset.String("stage", "", "a stage key")
	pos, err := parseInterspersed(fset, args)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprint(stderr, stageUsage)
			return 0
		}
		stageErr(stderr, "completed", err)
		return 2
	}
	if len(pos) != 1 || *stage == "" {
		stageErr(stderr, "completed", errors.New("takes -stage and one <change>"))
		return 2
	}
	projectKey, _, err := deps.projectKey(*dir)
	if err != nil {
		stageErr(stderr, "completed", fmt.Errorf("resolve project key: %w", err))
		return 2
	}
	done, err := callRecord(ctx, deps, addr, *timeout, func(ctx context.Context, cl *client.Client) (bool, error) {
		return cl.StageCompleted(ctx, projectKey, pos[0], *stage)
	})
	if errors.Is(err, client.ErrUnavailable) {
		// Exit 2, not storeUnreachable's 1: exit 1 here means "not completed".
		storeFailed(stderr, "stage completed", err)
		return 2
	}
	if err != nil {
		stageErr(stderr, "completed", err)
		return 2
	}
	if !done {
		return 1
	}
	return 0
}
