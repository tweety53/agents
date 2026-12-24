package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/tweety53/agents/stats/internal/caller"
	"github.com/tweety53/agents/stats/internal/client"
	"github.com/tweety53/agents/stats/internal/guard/land"
	"github.com/tweety53/agents/stats/internal/records"
	"github.com/tweety53/agents/stats/internal/tasksmd"
)

// locationLineRe is what a non-empty finding -location must carry: a line
// number after a colon (path:12, path:12-20).
var locationLineRe = regexp.MustCompile(`:[0-9]+`)

// commitSHARe is the only -commit a dispatch row stores: a full sha, since
// the store joins rows to commits by it and an abbreviation would join by
// prefix.
var commitSHARe = regexp.MustCompile(`^[0-9a-f]{40}$`)

// validateCommitSHA refuses a non-empty sha that is not 40 lowercase hex.
func validateCommitSHA(flagName, sha string) error {
	if sha != "" && !commitSHARe.MatchString(sha) {
		return fmt.Errorf("%s %q must be a full 40-character sha", flagName, sha)
	}
	return nil
}

// recordEfforts is the closed set `-effort` accepts: the three efforts a flow
// dispatch can carry, plus `default` -- the literal that means no effort was
// set for this dispatch. Checked before the store is ever contacted, for
// the same reason -role is: an unrecognised effort is a caller
// mistake.
var recordEfforts = []string{"low", "medium", "high", "default", "xhigh", "max"}

// recordCauses is the closed set `-cause` accepts on a dispatch end closed `-outcome blocked`; it is
// refused with any other outcome. Checked before the store is contacted.
var recordCauses = []string{"environment", "test-failure", "missing-fixture"}

// recordOutcomes is the closed set `dispatch end -outcome` accepts; a free-text word (`done`,
// `approve`) is refused rather than mapped, and an empty one stays allowed.
var recordOutcomes = []string{"completed", "clean", "fix", "blocked", "aborted", "fallback", "timed-out", "skipped"}

// greenClaimRe and runExitRe judge whether a withdrawal's reason claims a pass and names its run.
var (
	greenClaimRe = regexp.MustCompile(`(?i)\b(green|pass(es|ed|ing)?)\b`)
	runExitRe    = regexp.MustCompile(`(?i)\bexit 0\b`)
)

// validateFindingStatus judges a status before the store is contacted: "open", "fixed", and "withdrawn" or
// "deferred" only with a non-blank reason (the store refuses deferred on any severity but Minor).
// A withdrawn reason claiming a test passes or is already green must name the run: its command and exit 0.
// ponytail: the claim is matched by word (green, pass, passes, passed, passing), so any other use of those
// words must still name an exit; a parser of the claim is the upgrade if that bites.
func validateFindingStatus(status string) error {
	if status == "open" || status == "fixed" {
		return nil
	}
	for _, prefix := range []string{"withdrawn", "deferred"} {
		rest, ok := strings.CutPrefix(status, prefix)
		if !ok {
			continue
		}
		first, _ := utf8.DecodeRuneInString(rest)
		if unicode.IsSpace(first) && strings.TrimSpace(rest) != "" {
			if prefix == "withdrawn" && greenClaimRe.MatchString(rest) && !runExitRe.MatchString(rest) {
				return fmt.Errorf("-status %q claims a test passes but names no run: a withdrawal claiming a test passes names the command and its exit (\"…: <command>, exit 0\")", status)
			}
			return nil
		}
	}
	return fmt.Errorf("-status %q is not one of: open, fixed, withdrawn <reason>, deferred <reason>", status)
}

// validateFindingDeferralSeverity mirrors the store's ErrDeferredNotMinor on the raise verb (severity
// matched case-insensitively), refusing before any network call. `record status` names no severity, so
// only the store can check it there.
func validateFindingDeferralSeverity(severity, status string) error {
	if !strings.HasPrefix(status, "deferred") {
		return nil
	}
	if strings.EqualFold(severity, "minor") {
		return nil
	}
	return fmt.Errorf("-status %q is only valid beside a Minor severity, not %s", status, severity)
}

// validateFindingRef judges a finding's -ref before the store is contacted. F<n> is the only shape a
// panel finding carries; a commit sha or Jira key belongs to `flow self-review finding`, and storing one
// here mints a row no fix can key on.
func validateFindingRef(flagName, ref string) error {
	n, ok := strings.CutPrefix(ref, "F")
	if v, err := strconv.Atoi(n); !ok || err != nil || v < 1 || strconv.Itoa(v) != n {
		return fmt.Errorf("%s %q must be F<n>, n a positive integer", flagName, ref)
	}
	return nil
}

const recordUsage = `usage: flow record dispatch begin [-addr url] [-timeout dur] [-C dir]
                             -change name [-task id] [-request n] -role role
                             -model model -effort level [-agent-id id|none]
                             [-started-at instant]
                             -key key -session-token token
       flow record dispatch end   [-addr url] [-timeout dur] [-C dir]
                             -change name -key key -session-token token
                             [-commit sha] [-outcome outcome] [-cause cause]
                             [-agent-id id] [-ended-at instant]
       flow record finding  [-addr url] [-timeout dur] [-C dir]
                             -change name -ref F<n> [-round n] -slot name
                             -severity sev [-location loc] -status status
                             [-reproducer cmd]
                             [-dispatch-seq n] -note text
                             [-task id]
       flow record finding  [-addr url] [-timeout dur] [-C dir]
                             -change name [-dispatch-seq n]
                             -report panel-report-<round>-<slot>.md
                             (records each finding line of the report as
                             open, under the change's next free refs; one
                             already stored keeps its ref and status; run
                             one report at a time)
       flow record status   [-addr url] [-timeout dur] [-C dir]
                             -change name -ref F<n> -status status
       flow record findings [-addr url] [-timeout dur] [-C dir]
                             -change name
       flow record dispatches [-addr url] [-timeout dur] [-C dir]
                             -change name
       flow record next-round [-addr url] [-timeout dur] [-C dir]
                             -change name
       flow record decision  [-addr url] [-timeout dur] [-C dir]
                             -change name -session-token token -file path
       flow record decisions [-addr url] [-timeout dur] [-C dir]
                             -change name
       flow record pass     [-addr url] [-timeout dur] [-C dir]
                             -change name [-round n] -note text
       flow record request begin [-addr url] [-timeout dur] [-C dir]
                             -change name -n n [-title line] [-brainstorm-reason why]
       flow record request end [-addr url] [-timeout dur] [-C dir]
                             -change name -n n -outcome landed|handed-off|answered|dropped
                             [-commit sha -base sha] [-pr-url url] [-reason why]

-change, where omitted, is the branch (less flow/) of the checkout
holding -C when that checkout carries the change's directory. An explicit
-change always wins.

Every call is one HTTP request to flowd. A store that answers with a
refusal (400/404) exits 1 naming it; a flowd that cannot be reached exits 1
with one loud line and nothing is queued for later. Exit 2 is a caller
mistake -- a missing required flag, an unrecognised -role, a
-session-token carrying a shell substitution, a value that does not parse
-- judged before the store is contacted.

Every subcommand here, and the self-review bundle command, resolves its
store address from FLOW_RECORDS_ADDR when it is set, then FLOW_ADDR: the run
record must outlive an apply worktree. An explicit -addr still wins.

pass carries the review panel's pass log (KAN-331). -round is 0 for the
initial panel's entries and 1..n for a fix round's.

request begin and request end record one /flow-interactive request
(KAN-1061), each an upsert by -change and -n: begin needs -title or
-brainstorm-reason, and an omitted one leaves the stored value. end
-outcome landed requires -commit and -base (answered and dropped take
neither; dropped alone takes -reason, and requires it) and is refused (exit
1), before anything is written, unless the change's checkout -- the
request's worktree, else the one holding .flow/changes/<change>/session -- has -commit on origin/<base> and
-base an ancestor of -commit, and, when check-visual-trigger matches the
files of -base..-commit, the request's latest flow.verify run carrying
-screenshot ended completed. -outcome handed-off, a request whose branch is
pushed for a pull request or a manual landing, has the same checks, except
that -commit must be the tip of origin/<change>-r<n> and not on
origin/<base>, and no screenshot is needed; it alone takes -pr-url, an
http(s) URL.

next-round prints the panel round a run opens next: one more than the
highest -round any pass, finding, mutation or panel reviewer dispatch row
of the change carries, or 0. It comes from the store, so a later run never
reuses an earlier run's round.

findings, dispatches and decisions print the change's rows as a JSON array
on stdout. A change the store has never heard of prints exactly "[]" and
exits 0; a store that cannot answer exits non-zero, never a silent empty
array.

decision carries one run's ` + "`## Decision`" + ` block, read from -file (a path,
or "-" for stdin), so a resumed run recovers the roster and model a stopped
run already chose; one row per -session-token, last write wins.

A dispatch is recorded in TWO calls. "begin" writes the row as the
dispatch starts; "end" closes it as the dispatch finishes. Both are
required: the harvester commits its transcript offset every few seconds
and never re-reads past it, so a row that appears only at close is
invisible to every harvest tick the dispatch ran through, and a row never
closed goes on claiming its successors' tokens.

-key names the dispatch within its run: it is what "end" closes, and what
makes "begin" idempotent: a begin at or after the end of the key's latest row
records a restart as the next attempt, any other returns that row. Each role
has its own key forms, such as task-<id> for an implementer; any other key is
refused with the role's forms listed.

-role is a role of the roles table (flow policy get).

-agent-id is the harness's identifier for the dispatched subagent. It is
optional (KAN-322): the daemon fills an empty one from the parent
transcript. "none" records that the harness exposes none. Given on "end",
it overwrites what "begin" recorded; omitted, it leaves it untouched.

-cause is why an end closed "-outcome blocked", one of: environment,
test-failure, missing-fixture; required with -outcome blocked and refused
with any other (KAN-510).

-session-token must be a literal, unique token -- never a shell
substitution ("$(...)", a backtick, or "$VAR"): the transcript records the
command text before the shell expands it (validateSessionToken, stage.go).

A dispatch's start and end instants are stamped by the daemon at its own
clock (KAN-324); -started-at and -ended-at override them only for a row
recorded after the fact.
`

// runRecord implements `flow record`.
func runRecord(ctx context.Context, deps cmdDeps, args []string, getenv func(string) string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, recordUsage)
		return 2
	}

	switch args[0] {
	case "dispatch":
		return runRecordDispatchVerb(ctx, deps, args[1:], getenv, stdout, stderr)
	case "finding":
		return runRecordFinding(ctx, deps, args[1:], getenv, stdout, stderr)
	case "findings":
		return runRecordFindings(ctx, deps, args[1:], getenv, stdout, stderr)
	case "dispatches":
		return runRecordDispatches(ctx, deps, args[1:], getenv, stdout, stderr)
	case "next-round":
		return runRecordNextRound(ctx, deps, args[1:], getenv, stdout, stderr)
	case "status":
		return runRecordStatus(ctx, deps, args[1:], getenv, stdout, stderr)
	case "decision":
		return runRecordDecision(ctx, deps, args[1:], getenv, stdin, stdout, stderr)
	case "decisions":
		return runRecordDecisions(ctx, deps, args[1:], getenv, stdout, stderr)
	case "pass":
		return runRecordPass(ctx, deps, args[1:], getenv, stdout, stderr)
	case "request":
		return runRecordRequest(ctx, deps, args[1:], getenv, stdout, stderr)
	default:
		fmt.Fprintf(stderr, "flow: unknown record command %q\n", args[0])
		fmt.Fprint(stderr, recordUsage)
		return 2
	}
}

var roleShape = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)

// roleAccepted is whether role is shaped like a role of the roles table; the
// daemon refuses one the table does not hold. "verifier" is never a role: lint
// and test runs are guard runs, not dispatches.
func roleAccepted(role string) bool { return role != "verifier" && roleShape.MatchString(role) }

// recordIdentityFlags is common to every record subcommand. The change is a flag, not a positional
// argument as in `stage begin`: record subcommands take none, so a stray one is a mistyped flag.
type recordIdentityFlags struct {
	addr    string
	timeout time.Duration
	dir     string
	change  string
}

// registerRecordConnFlags registers -addr, -timeout and -C, without -change. The -addr default is
// resolveRecordsAddr (FLOW_RECORDS_ADDR): record rows must outlive an apply worktree's daemon.
// `flow self-review bundle` registers through here too; stage, state and policy use registerRecordsAddrFlag.
func registerRecordConnFlags(fset *flag.FlagSet, f *recordIdentityFlags, getenv func(string) string) {
	registerRecordsAddrFlag(fset, &f.addr, getenv)
	fset.DurationVar(&f.timeout, "timeout", defaultTimeout, "store request timeout")
	fset.StringVar(&f.dir, "C", "", "resolve the project key as if run from this directory (default: cwd)")
}

// registerRecordsAddrFlag holds the one registration of the records
// resolver as an -addr default; every record-family flag set calls it.
func registerRecordsAddrFlag(fset *flag.FlagSet, p *string, getenv func(string) string) {
	fset.StringVar(p, "addr", resolveRecordsAddr(getenv), "flowd base URL")
}

func registerRecordIdentityFlags(fset *flag.FlagSet, f *recordIdentityFlags, getenv func(string) string) {
	registerRecordConnFlags(fset, f, getenv)
	fset.StringVar(&f.change, "change", "", "the change this record belongs to (default: the change the checkout holding -C carries, on its branch)")
}

// finishRecordConnFlags resolves -C to the working directory and refuses a
// stray positional argument -- the checks shared by every record
// subcommand, whether or not it also requires -change.
func finishRecordConnFlags(deps cmdDeps, fset *flag.FlagSet, f *recordIdentityFlags) error {
	if fset.NArg() != 0 {
		return fmt.Errorf("expected no positional arguments")
	}
	dir, err := deps.workDir(f.dir)
	if err != nil {
		return err
	}
	f.dir = dir
	return nil
}

func finishRecordIdentityFlags(deps cmdDeps, fset *flag.FlagSet, f *recordIdentityFlags) error {
	if err := finishRecordConnFlags(deps, fset, f); err != nil {
		return err
	}
	if f.change == "" {
		f.change = inferChange(deps, f.dir)
	}
	if f.change == "" {
		return fmt.Errorf("-change is required outside a checkout carrying the change")
	}
	return nil
}

// parseRecordFlags parses args into fset and finishes the identity flags,
// reporting either failure the one way every record subcommand reports a
// caller mistake: the message, the usage block, exit 2. It returns whether
// parsing succeeded alongside the exit code, since flag.ErrHelp is a
// successful non-continuation rather than a mistake.
func parseRecordFlags(deps cmdDeps, fset *flag.FlagSet, f *recordIdentityFlags, args []string, getenv func(string) string, stderr io.Writer) (ok bool, code int) {
	if err := fset.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return false, 0
		}
		fmt.Fprintf(stderr, "flow: %v\n", err)
		fmt.Fprint(stderr, recordUsage)
		return false, 2
	}
	noteAddrUsage(fset, stderr, f.addr, getenv)
	if err := finishRecordIdentityFlags(deps, fset, f); err != nil {
		fmt.Fprintf(stderr, "flow: %v\n", err)
		fmt.Fprint(stderr, recordUsage)
		return false, 2
	}
	return true, 0
}

// callerToken fills an absent -session-token with the calling agent's
// (internal/caller), so an explicit token wins and, with no harness session,
// the flag stays required.
func callerToken(token *string, getenv func(string) string) {
	if *token == "" {
		*token = caller.Token(getenv)
	}
}

// requireRecordFlags reports the first of flags whose value is empty as the
// caller mistake it is. Each pair is the flag's name and the value the
// caller gave it, in the order the usage block lists them, so a caller
// missing several is told about the first one they would fix.
func requireRecordFlags(stderr io.Writer, pairs ...[2]string) bool {
	for _, p := range pairs {
		if p[1] == "" {
			fmt.Fprintf(stderr, "flow: %s is required\n", p[0])
			fmt.Fprint(stderr, recordUsage)
			return false
		}
	}
	return true
}

// callRecord runs one client call under addr/timeout, recovering from any panic in the client path and
// reporting it as client.ErrUnavailable.
func callRecord[T any](ctx context.Context, deps cmdDeps, addr string, timeout time.Duration, fn func(context.Context, *client.Client) (T, error)) (out T, err error) {
	defer func() {
		if r := recover(); r != nil {
			var zero T
			out, err = zero, fmt.Errorf("%w: recovered panic: %v", client.ErrUnavailable, r)
		}
	}()

	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cl := deps.client(addr, timeout)
	return fn(reqCtx, cl)
}

// classifyRecordWrite turns a record call's error into the exit code: client.ErrRecordRejected (400) and
// client.ErrNotFound (404) are the store refusing; anything else is a flowd that could not answer
// (storeUnreachable). Both exit 1; nothing is queued.
func classifyRecordWrite(err error, kind string, stderr io.Writer) int {
	switch {
	case err == nil:
		return 0
	case errors.Is(err, client.ErrRecordRejected), errors.Is(err, client.ErrNotFound):
		fmt.Fprintf(stderr, "flow: record %s refused: %v\n", kind, err)
		return 1
	default:
		return storeUnreachable(stderr, err)
	}
}

// runRecordDispatchVerb routes `flow record dispatch` to its two halves.
// Neither is optional and neither is a variant of the other: `begin` opens
// the row and `end` closes it, and a run that performs one without the
// other produces a dispatch whose cost is wrong in a specific, silent way
// (runRecordDispatchBegin and runRecordDispatchEnd each say how).
func runRecordDispatchVerb(ctx context.Context, deps cmdDeps, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, recordUsage)
		return 2
	}
	switch args[0] {
	case "begin":
		return runRecordDispatchBegin(ctx, deps, args[1:], getenv, stdout, stderr)
	case "end":
		return runRecordDispatchEnd(ctx, deps, args[1:], getenv, stdout, stderr)
	default:
		fmt.Fprintf(stderr, "flow: unknown record dispatch command %q\n", args[0])
		fmt.Fprint(stderr, recordUsage)
		return 2
	}
}

// harnessAgentID is the id shape Claude Code writes: a<16 hex>.
var harnessAgentID = regexp.MustCompile(`^a[0-9a-f]{16}$`)

// validAgentIDFlag reports whether -agent-id is absent, none or a harness id. A dispatch label passed
// instead blocks the daemon's stamp and leaves the row unmeasured.
func validAgentIDFlag(id string) bool {
	return id == "" || id == "none" || harnessAgentID.MatchString(id)
}

// runRecordDispatchBegin implements `flow record dispatch begin`, sent as the dispatch starts, not at close:
// the harvester never re-reads consumed transcript, so usage before the row exists would be lost or misattributed.
// The daemon stamps startedAt; token figures are attributed later; -model is recorded as given (`unknown (agent-defined)` verbatim).
// -agent-id is optional: omitted, the daemon stamps it from the transcript; an explicit value wins; `none` is sent as absent, never empty.
// -key is required, naming the dispatch within its run so `end` can close it and a repeated begin collides instead of duplicating.
func runRecordDispatchBegin(ctx context.Context, deps cmdDeps, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	fset := flag.NewFlagSet("flow record dispatch begin", flag.ContinueOnError)
	fset.SetOutput(stderr)
	var f recordIdentityFlags
	registerRecordIdentityFlags(fset, &f, getenv)
	task := fset.String("task", "", "the task id from the tasks.md heading, where the role runs against a task")
	request := fset.Int("request", 0, "the /flow-interactive request this dispatch ran for, a positive integer (optional)")
	role := fset.String("role", "", "a role of the roles table (flow policy get) (required)")
	model := fset.String("model", "", "the model this dispatch ran on, as recorded intent -- the literal \"unknown (agent-defined)\" where it cannot be read, never a guess (required)")
	effort := fset.String("effort", "", "the effort this dispatch ran at -- one of: "+strings.Join(recordEfforts, ", ")+" -- recorded, never handshaken, since a model cannot report its own effort")
	agentID := fset.String("agent-id", "", "the harness's own identifier for the dispatched subagent, recorded intent the daemon never overwrites -- optional: omitted, the daemon stamps it from the transcript's launch result; the literal \"none\" records that the harness exposes none")
	key := fset.String("key", "", "one of the role's key forms, such as task-<id> for an implementer -- what the end call closes, and what makes a replayed write land on one row (required)")
	sessionToken := fset.String("session-token", "", "the run's own literal session token, unchanged from the mark that opened the run -- never a shell substitution (default: the calling agent's, as flow stage begin infers it; required where none is inferred)")
	startedAt := fset.String("started-at", "", "a back-filled row's real start instant, RFC 3339 -- optional: omitted, the daemon stamps the moment it writes the row")

	if ok, code := parseRecordFlags(deps, fset, &f, args, getenv, stderr); !ok {
		return code
	}
	callerToken(sessionToken, getenv)
	if *request < 0 {
		fmt.Fprintf(stderr, "flow: -request %d is not a request number: pass the positive /flow-interactive request id, or omit it\n", *request)
		return 2
	}
	if code := requireChangeCheckout(ctx, deps, f.addr, f.timeout, f.dir, f.change, stderr); code != 0 {
		return code
	}
	started, ok := parseBackfillInstant("-started-at", *startedAt, stderr)
	if !ok {
		return 2
	}
	if !requireRecordFlags(stderr,
		[2]string{"-role", *role},
		[2]string{"-model", *model},
		[2]string{"-effort", *effort},
		[2]string{"-key", *key},
		[2]string{"-session-token", *sessionToken},
	) {
		return 2
	}
	if !validAgentIDFlag(*agentID) {
		fmt.Fprintf(stderr, "flow: -agent-id %q is not a harness id -- omit -agent-id and the daemon stamps the launch\n", *agentID)
		return 2
	}
	if *agentID == "none" {
		*agentID = ""
	}
	*model = recordModelAlias(*model)
	if !roleAccepted(*role) {
		fmt.Fprintf(stderr, "flow: -role %q is not a role of the roles table (flow policy get)\n", *role)
		return 2
	}
	if !slices.Contains(recordEfforts, *effort) {
		fmt.Fprintf(stderr, "flow: -effort %q is not one of: %s -- an effort the session does not state is recorded as default, never guessed\n", *effort, strings.Join(recordEfforts, ", "))
		return 2
	}
	if err := validateSessionToken(*sessionToken); err != nil {
		fmt.Fprintf(stderr, "flow: %v\n", err)
		return 2
	}

	projectKey, _, err := deps.projectKey(f.dir)
	if err != nil {
		fmt.Fprintf(stderr, "flow: resolve project key: %v\n", err)
		return 1
	}

	// StartedAt is sent as nothing at all unless backfilled: the daemon
	// stamps it at the moment it writes the row.
	sessionID := ""
	if v := sessionIDFromEnv(getenv); v != nil {
		sessionID = *v
	}
	in := records.Dispatch{
		AgentID:      *agentID,
		Key:          *key,
		TaskID:       *task,
		Role:         *role,
		Model:        *model,
		Effort:       *effort,
		SessionToken: *sessionToken,
		SessionID:    sessionID,
		StartedAt:    started,
	}
	if *request > 0 {
		in.Request = request
	}
	out, callErr := callRecord(ctx, deps, f.addr, f.timeout, func(ctx context.Context, cl *client.Client) (records.Dispatch, error) {
		return cl.RecordDispatch(ctx, projectKey, f.change, in)
	})
	if callErr == nil {
		// The seq is the store's own allocation, and the identifier a
		// rendered record and a finding's -dispatch-seq name this
		// dispatch by, so it is what the caller is told.
		fmt.Fprintf(stdout, "recorded: dispatch %d\n", out.Seq)
	}
	code := classifyRecordWrite(callErr, "dispatch", stderr)
	if code == 0 && *startedAt == "" {
		printLaunchLines(stdout, f.dir, f.change, *role, *key)
	}
	return code
}

// printLaunchLines prints a live row's Agent-call description opening and,
// where the row decides it, its prompt's Role line (decision
// sr3-begin-prints-launch-lines). A task key's opening needs the plan's task
// count, so an unreadable plan omits it.
func printLaunchLines(stdout io.Writer, dir, change, role, key string) {
	if k, err := records.ParseKey(role, key); err == nil && k.Kind == "task" {
		if p, err := planPath(dir, change); err == nil {
			if plan, err := os.ReadFile(p); err == nil {
				fmt.Fprintf(stdout, "description: Task %s/%d\n", k.TaskID, len(tasksmd.Parse(plan)))
			}
		}
	} else {
		fmt.Fprintf(stdout, "description: %s\n", key)
	}
	fmt.Fprintf(stdout, "Role: %s\n", role)
}

// roundBeyondNext refuses a -round past highestRecordedRound+1, so a mistyped round cannot skew
// next-round. The first two rounds are always within it and read nothing; a failed read refuses nothing.
func roundBeyondNext(ctx context.Context, deps cmdDeps, f recordIdentityFlags, projectKey, kind string, round int, stderr io.Writer) bool {
	if round <= 1 {
		return false
	}
	run, err := callRecord(ctx, deps, f.addr, f.timeout, func(ctx context.Context, cl *client.Client) (records.Run, error) {
		return cl.GetRunRecord(ctx, projectKey, f.change)
	})
	if err != nil {
		return false
	}
	return beyondNextRound(run, kind, round, stderr)
}

// beyondNextRound is roundBeyondNext over a run record already read.
func beyondNextRound(run records.Run, kind string, round int, stderr io.Writer) bool {
	if next := highestRecordedRound(run) + 1; round > max(next, 1) {
		fmt.Fprintf(stderr, "flow: record %s: -round %d is beyond the next round -- the highest round this run allows now is %d\n", kind, round, next)
		return true
	}
	return false
}

// highestRecordedRound is the highest round over run's passes, findings
// and panel reviewer dispatches, -1 for a run with none.
func highestRecordedRound(run records.Run) int {
	top := -1
	for _, p := range run.Passes {
		top = max(top, p.Round)
	}
	for _, f := range run.Findings {
		top = max(top, f.Round)
	}
	for _, d := range run.Dispatches {
		if n, ok := records.PanelDispatchRound(d); ok {
			top = max(top, n)
		}
	}
	return top
}

// runRecordDispatchEnd implements `flow record dispatch end`, sent as the dispatch finishes, carrying
// the commit and outcome; the daemon stamps endedAt. Without it the attribution window never closes and
// the row keeps claiming later dispatches' usage. The row is named by -key and -session-token, not seq.
func runRecordDispatchEnd(ctx context.Context, deps cmdDeps, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	fset := flag.NewFlagSet("flow record dispatch end", flag.ContinueOnError)
	fset.SetOutput(stderr)
	var f recordIdentityFlags
	registerRecordIdentityFlags(fset, &f, getenv)
	key := fset.String("key", "", "the literal label this dispatch's begin call carried (required)")
	sessionToken := fset.String("session-token", "", "the run's own literal session token, unchanged from the mark that opened the run -- never a shell substitution (default: the calling agent's, as flow stage begin infers it; required where none is inferred)")
	commit := fset.String("commit", "", "the commit sha this dispatch produced")
	outcome := fset.String("outcome", "", "how the dispatch ended -- one of: "+strings.Join(recordOutcomes, ", "))
	cause := fset.String("cause", "", "why the outcome is blocked -- one of: "+strings.Join(recordCauses, ", ")+"; required with -outcome blocked, refused with any other outcome")
	agentID := fset.String("agent-id", "", "the harness's own identifier for the dispatched subagent, where begin could not carry it -- optional, and never clears an identifier begin already recorded")
	endedAt := fset.String("ended-at", "", "a back-filled row's real end instant, RFC 3339 -- optional: omitted, the daemon stamps the moment it closes the row")
	request := fset.Int("request", 0, "the /flow-interactive request whose row under -key ends, a positive integer -- optional: omitted, any request's; of a restarted key, the attempt of -agent-id, else the latest")

	if ok, code := parseRecordFlags(deps, fset, &f, args, getenv, stderr); !ok {
		return code
	}
	callerToken(sessionToken, getenv)
	if *request < 0 {
		fmt.Fprintf(stderr, "flow: -request %d is not a request number: pass the positive /flow-interactive request id, or omit it\n", *request)
		return 2
	}
	if code := requireChangeCheckout(ctx, deps, f.addr, f.timeout, f.dir, f.change, stderr); code != 0 {
		return code
	}
	ended, ok := parseBackfillInstant("-ended-at", *endedAt, stderr)
	if !ok {
		return 2
	}
	if err := validateCommitSHA("-commit", *commit); err != nil {
		fmt.Fprintf(stderr, "flow: %v\n", err)
		return 2
	}
	if !requireRecordFlags(stderr,
		[2]string{"-key", *key},
		[2]string{"-session-token", *sessionToken},
	) {
		return 2
	}
	if !checkDispatchEndFields(*outcome, *cause, stderr) {
		return 2
	}
	if err := validateSessionToken(*sessionToken); err != nil {
		fmt.Fprintf(stderr, "flow: %v\n", err)
		return 2
	}
	// "none" reaches the wire as absence, as on begin; on end that means "not given here", which never
	// clears an identifier begin already recorded.
	if !validAgentIDFlag(*agentID) {
		fmt.Fprintf(stderr, "flow: -agent-id %q is not a harness id -- omit -agent-id and the daemon stamps the launch\n", *agentID)
		return 2
	}
	if *agentID == "none" {
		*agentID = ""
	}

	projectKey, _, err := deps.projectKey(f.dir)
	if err != nil {
		fmt.Fprintf(stderr, "flow: resolve project key: %v\n", err)
		return 1
	}

	// EndedAt is sent as nothing at all unless backfilled: the daemon
	// stamps it at the moment it closes the row.
	in := records.DispatchEnd{
		SessionToken: *sessionToken,
		Key:          *key,
		CommitSHA:    *commit,
		Outcome:      *outcome,
		Cause:        *cause,
		AgentID:      *agentID,
		EndedAt:      ended,
	}
	if *request > 0 {
		in.Request = request
	}
	out, callErr := callRecord(ctx, deps, f.addr, f.timeout, func(ctx context.Context, cl *client.Client) (records.Dispatch, error) {
		return cl.EndDispatch(ctx, projectKey, f.change, in)
	})
	if callErr == nil {
		fmt.Fprintf(stdout, "updated: dispatch %d\n", out.Seq)
	}
	return classifyRecordWrite(callErr, "dispatch-end", stderr)
}

// recordModelFamilyRe matches every Claude model spelling: the family, with
// or without the claude- prefix, and any numeric version suffix.
var recordModelFamilyRe = regexp.MustCompile(`^(claude-)?(opus|sonnet|fable|haiku)(-[0-9]+)*$`)

// recordModelAlias maps a Claude model spelling to the family dispatches are recorded under, so one
// family never reads as two. Every other value is kept verbatim. A claude-opus-/claude-sonnet- spelling
// with a non-numeric tail (claude-opus-4-6[1m], a -thinking variant) falls back to the prefix fold.
func recordModelAlias(model string) string {
	if m := recordModelFamilyRe.FindStringSubmatch(model); m != nil {
		return m[2]
	}
	for _, family := range []string{"opus", "sonnet"} {
		if strings.HasPrefix(model, "claude-"+family+"-") {
			return family
		}
	}
	return model
}

// checkDispatchEndFields validates `dispatch end`'s -outcome and -cause.
func checkDispatchEndFields(outcome, cause string, stderr io.Writer) bool {
	if outcome != "" && !slices.Contains(recordOutcomes, outcome) {
		fmt.Fprintf(stderr, "flow: -outcome %q is not one of: %s\n", outcome, strings.Join(recordOutcomes, ", "))
		return false
	}
	if outcome == "blocked" && cause == "" {
		fmt.Fprintf(stderr, "flow: -cause is required when -outcome is blocked -- one of: %s\n", strings.Join(recordCauses, ", "))
		return false
	}
	if cause != "" {
		if outcome != "blocked" {
			fmt.Fprintf(stderr, "flow: -cause is only valid with -outcome blocked, not -outcome %q\n", outcome)
			return false
		}
		if !slices.Contains(recordCauses, cause) {
			fmt.Fprintf(stderr, "flow: -cause %q is not one of: %s\n", cause, strings.Join(recordCauses, ", "))
			return false
		}
	}
	return true
}

// parseBackfillInstant reads -started-at or -ended-at: empty is the zero instant (the daemon stamps its
// own clock), anything else must be RFC 3339. The flags back-fill a row recorded after its dispatch ran;
// the daemon keeps a supplied instant.
func parseBackfillInstant(flagName, v string, stderr io.Writer) (time.Time, bool) {
	if v == "" {
		return time.Time{}, true
	}
	t, err := time.Parse(time.RFC3339, v)
	if err != nil {
		fmt.Fprintf(stderr, "flow: %s %q is not an RFC 3339 instant\n", flagName, v)
		return time.Time{}, false
	}
	return t, true
}

// runRecordFinding implements `flow record finding`: one finding from its
// flags, or with -report every finding of one panel report. A ref is unique per
// change, so recording the same ref twice replaces the row: "recorded:" says the
// write inserted, "updated:" that it replaced.
func runRecordFinding(ctx context.Context, deps cmdDeps, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	var unlinked []string
	code := recordFindings(ctx, deps, args, getenv, stdout, stderr, &unlinked)
	warnUnlinkedFindings(stderr, unlinked)
	return code
}

// warnUnlinkedFindings prints the one warning line naming every finding the
// store linked to no dispatch: neither a -dispatch-seq nor the panel
// dispatch its round and slot name resolved one, so the Reviewers pages
// count it nowhere.
func warnUnlinkedFindings(stderr io.Writer, refs []string) {
	if len(refs) > 0 {
		fmt.Fprintf(stderr, "flow: warning: no single dispatch raised %s -- no panel-<round>-<slot> dispatch of that round and slot, or several; pass -dispatch-seq to link it\n", strings.Join(refs, ", "))
	}
}

// recordFindings parses `flow record finding`, appending to unlinked every ref
// the store linked to no dispatch.
func recordFindings(ctx context.Context, deps cmdDeps, args []string, getenv func(string) string, stdout, stderr io.Writer, unlinked *[]string) int {
	fset := flag.NewFlagSet("flow record finding", flag.ContinueOnError)
	fset.SetOutput(stderr)
	var f recordIdentityFlags
	registerRecordIdentityFlags(fset, &f, getenv)
	ref := fset.String("ref", "", "the finding's reference, F<n>, unique per change (required)")
	// 0 is the initial panel and a meaningful value, so -round carries no
	// "not given" sentinel: a finding raised without one is a finding the
	// initial panel raised.
	round := fset.Int("round", 0, "the round that raised it: 0 for the initial panel, 1..n for a fix round")
	slot := fset.String("slot", "", "the panel slot that raised it (required)")
	severity := fset.String("severity", "", "the finding's severity (required)")
	location := fset.String("location", "", "where the finding is, e.g. path:line")
	status := fset.String("status", "", "one of: open, fixed, withdrawn <reason> (required)")
	reproducer := fset.String("reproducer", "", "how to see the defect -- a command where one exists (optional)")
	note := fset.String("note", "", "the finding itself, in the slot's own words (required)")
	// A dispatch's seq starts at 1, so 0 is an unambiguous "not given":
	// a finding no single dispatch raised leaves dispatch_id NULL, which
	// is legitimate rather than a missing value.
	dispatchSeq := fset.Int("dispatch-seq", 0, "the seq of the dispatch that raised it; omitted, the store links the one panel dispatch whose key names this round and slot")
	task := fset.String("task", "", "the task id from the tasks.md heading whose commit the finding falls in -- omitted where it spans tasks or falls in none (optional)")
	report := fset.String("report", "", "a panel-report-<round>-<slot>.md whose findings to record, in place of the single-finding flags")

	if ok, code := parseRecordFlags(deps, fset, &f, args, getenv, stderr); !ok {
		return code
	}
	var single []string
	reportGiven := false
	fset.Visit(func(fl *flag.Flag) {
		switch fl.Name {
		case "report":
			reportGiven = true
		case "addr", "timeout", "C", "change", "dispatch-seq":
		default:
			single = append(single, "-"+fl.Name)
		}
	})
	if reportGiven && len(single) > 0 {
		fmt.Fprintf(stderr, "flow: %s cannot be combined with -report, which reads them from the report\n", strings.Join(single, ", "))
		return 2
	}
	if code := requireChangeCheckout(ctx, deps, f.addr, f.timeout, f.dir, f.change, stderr); code != 0 {
		return code
	}
	if reportGiven {
		return recordReport(ctx, deps, f, deps.path(*report), *dispatchSeq, stdout, stderr, unlinked)
	}
	if !requireRecordFlags(stderr,
		[2]string{"-ref", *ref},
		[2]string{"-slot", *slot},
		[2]string{"-severity", *severity},
		[2]string{"-status", *status},
		[2]string{"-note", *note},
	) {
		return 2
	}
	if *location != "" && !locationLineRe.MatchString(*location) {
		fmt.Fprintf(stderr, "flow: -location %q must name a file:line (e.g. stats/cmd/flow/record.go:1360)\n", *location)
		return 2
	}
	if err := validateFindingRef("-ref", *ref); err != nil {
		fmt.Fprintf(stderr, "flow: %v\n", err)
		return 2
	}
	if err := validateFindingStatus(*status); err != nil {
		fmt.Fprintf(stderr, "flow: %v\n", err)
		return 2
	}
	if err := validateFindingDeferralSeverity(*severity, *status); err != nil {
		fmt.Fprintf(stderr, "flow: %v\n", err)
		return 2
	}

	projectKey, _, err := deps.projectKey(f.dir)
	if err != nil {
		fmt.Fprintf(stderr, "flow: resolve project key: %v\n", err)
		return 1
	}

	if roundBeyondNext(ctx, deps, f, projectKey, "finding", *round, stderr) {
		return 2
	}
	if *location != "" && locationBeyondFile("-location", *location, mutationRoots(ctx, deps, f, projectKey), stderr) {
		return 2
	}

	in := records.Finding{
		Ref:        *ref,
		Round:      *round,
		Slot:       *slot,
		Severity:   *severity,
		Location:   *location,
		Note:       *note,
		Status:     *status,
		Reproducer: *reproducer,
		TaskID:     *task,
	}
	if *dispatchSeq > 0 {
		in.DispatchSeq = dispatchSeq
	}

	return postFinding(ctx, deps, f, projectKey, in, stdout, stderr, unlinked)
}

// postFinding writes one finding and prints its outcome.
func postFinding(ctx context.Context, deps cmdDeps, f recordIdentityFlags, projectKey string, in records.Finding, stdout, stderr io.Writer, unlinked *[]string) int {
	var linked bool
	created, callErr := callRecord(ctx, deps, f.addr, f.timeout, func(ctx context.Context, cl *client.Client) (bool, error) {
		got, created, err := cl.RecordFinding(ctx, projectKey, f.change, in)
		linked = got.DispatchSeq != nil
		return created, err
	})
	if callErr == nil {
		if !linked {
			*unlinked = append(*unlinked, in.Ref)
		}
		if created {
			fmt.Fprintf(stdout, "recorded: %s\n", in.Ref)
		} else {
			fmt.Fprintf(stdout, "updated: %s\n", in.Ref)
		}
	}
	return classifyRecordWrite(callErr, "finding", stderr)
}

// locationBeyondFile refuses a location whose line no worktree's copy of the
// file has; what names it in the message.
func locationBeyondFile(what, location string, roots []string, stderr io.Writer) bool {
	path, line, lines, beyond := findingLineBeyondFile(location, roots)
	if beyond {
		fmt.Fprintf(stderr, "flow: %s %q: line %d is past the last line (%d) of %s in every worktree of the change -- cite a line of the file under review, never of final-review.diff or another diff\n", what, location, line, lines, path)
	}
	return beyond
}

// recordReport records every finding of the panel report at path as open. The
// whole report is judged before the first write. A finding the store already
// holds for the report's round and slot, by location and text, is left as it is,
// so a re-run adds only what an earlier one did not write. It assumes one
// recorder per change at a time: two would take the same next free ref.
func recordReport(ctx context.Context, deps cmdDeps, f recordIdentityFlags, path string, dispatchSeq int, stdout, stderr io.Writer, unlinked *[]string) int {
	report, err := land.ReadPanelReport(path)
	if err != nil {
		fmt.Fprintf(stderr, "flow: -report %v\n", err)
		return 2
	}
	projectKey, _, err := deps.projectKey(f.dir)
	if err != nil {
		fmt.Fprintf(stderr, "flow: resolve project key: %v\n", err)
		return 1
	}
	if len(report.Findings) == 0 {
		fmt.Fprintln(stdout, "no findings")
		return 0
	}
	roots := mutationRoots(ctx, deps, f, projectKey)
	for _, r := range report.Findings {
		if !locationLineRe.MatchString(r.Location) {
			fmt.Fprintf(stderr, "flow: -report %s: location %q must name a file:line\n", path, r.Location)
			return 2
		}
		if locationBeyondFile("-report "+path+": location", r.Location, roots, stderr) {
			return 2
		}
	}
	run, err := callRecord(ctx, deps, f.addr, f.timeout, func(ctx context.Context, cl *client.Client) (records.Run, error) {
		return cl.GetRunRecord(ctx, projectKey, f.change)
	})
	if err != nil && !errors.Is(err, client.ErrNotFound) {
		return storeFailed(stderr, "finding -report "+path, err)
	}
	if beyondNextRound(run, "finding", report.Round, stderr) {
		return 2
	}

	next := nextFindingRef(run)
	stored := run.Findings
	for _, r := range report.Findings {
		// Each stored row answers for one report line, so two identical lines
		// stay two findings, as the report's counts declare.
		if i := slices.IndexFunc(stored, func(s records.Finding) bool {
			return s.Round == report.Round && s.Slot == report.Slot && s.Location == r.Location && s.Note == r.Defect
		}); i >= 0 {
			fmt.Fprintf(stdout, "kept: %s\n", stored[i].Ref)
			stored = slices.Concat(stored[:i], stored[i+1:])
			continue
		}
		in := records.Finding{
			Ref:        fmt.Sprintf("F%d", next),
			Round:      report.Round,
			Slot:       report.Slot,
			Severity:   r.Severity,
			Location:   r.Location,
			Note:       r.Defect,
			Status:     "open",
			Reproducer: r.Reproducer,
			TaskID:     r.TaskID,
		}
		if dispatchSeq > 0 {
			in.DispatchSeq = &dispatchSeq
		}
		if code := postFinding(ctx, deps, f, projectKey, in, stdout, stderr, unlinked); code != 0 {
			fmt.Fprintf(stderr, "flow: -report %s: stopped at %s; re-run to record the rest\n", path, in.Ref)
			return code
		}
		next++
	}
	return 0
}

// runRecordStatus implements `flow record status`: the one column a fix
// rewrites about a finding it has resolved, and nothing else.
func runRecordStatus(ctx context.Context, deps cmdDeps, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	fset := flag.NewFlagSet("flow record status", flag.ContinueOnError)
	fset.SetOutput(stderr)
	var f recordIdentityFlags
	registerRecordIdentityFlags(fset, &f, getenv)
	ref := fset.String("ref", "", "the finding's reference, F<n> (required)")
	status := fset.String("status", "", "one of: open, fixed, withdrawn <reason> (required)")

	if ok, code := parseRecordFlags(deps, fset, &f, args, getenv, stderr); !ok {
		return code
	}
	if code := requireChangeCheckout(ctx, deps, f.addr, f.timeout, f.dir, f.change, stderr); code != 0 {
		return code
	}
	if !requireRecordFlags(stderr, [2]string{"-ref", *ref}, [2]string{"-status", *status}) {
		return 2
	}
	if err := validateFindingStatus(*status); err != nil {
		fmt.Fprintf(stderr, "flow: %v\n", err)
		return 2
	}

	projectKey, _, err := deps.projectKey(f.dir)
	if err != nil {
		fmt.Fprintf(stderr, "flow: resolve project key: %v\n", err)
		return 1
	}

	_, callErr := callRecord(ctx, deps, f.addr, f.timeout, func(ctx context.Context, cl *client.Client) (struct{}, error) {
		return struct{}{}, cl.SetFindingStatus(ctx, projectKey, f.change, *ref, *status)
	})
	if callErr == nil {
		fmt.Fprintf(stdout, "updated: %s\n", *ref)
	}
	return classifyRecordWrite(callErr, "status", stderr)
}

// runRecordFindings implements `flow record findings`: it prints one change's Run.Findings alone as a
// JSON array, for guards. A store it could not reach is reported on stderr with a non-zero exit, never
// rendered as "no findings".
func runRecordFindings(ctx context.Context, deps cmdDeps, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	fset := flag.NewFlagSet("flow record findings", flag.ContinueOnError)
	fset.SetOutput(stderr)
	var f recordIdentityFlags
	registerRecordIdentityFlags(fset, &f, getenv)

	if ok, code := parseRecordFlags(deps, fset, &f, args, getenv, stderr); !ok {
		return code
	}

	projectKey, _, err := deps.projectKey(f.dir)
	if err != nil {
		fmt.Fprintf(stderr, "flow: resolve project key: %v\n", err)
		return 1
	}

	findings, callErr := readFindings(ctx, deps, f, projectKey)
	if callErr != nil {
		return storeFailed(stderr, "findings", callErr)
	}

	body, err := json.Marshal(findings)
	if err != nil {
		fmt.Fprintf(stderr, "flow: encode findings: %v\n", err)
		return 1
	}
	fmt.Fprintln(stdout, string(body))
	return 0
}

// readFindings reads projectKey's findings for f.change from the store,
// for the findings verb. A change the store has never heard
// of (404) is no findings -- "no rows" is a fact, not a failure, exactly as
// runRecordRender treats it as MISSING rather than an error. The result is
// never nil, so it marshals as "[]".
func readFindings(ctx context.Context, deps cmdDeps, f recordIdentityFlags, projectKey string) ([]records.Finding, error) {
	run, err := callRecord(ctx, deps, f.addr, f.timeout, func(ctx context.Context, cl *client.Client) (records.Run, error) {
		return cl.GetRunRecord(ctx, projectKey, f.change)
	})
	if err != nil && !errors.Is(err, client.ErrNotFound) {
		return nil, err
	}
	if run.Findings == nil || err != nil {
		return []records.Finding{}, nil
	}
	return run.Findings, nil
}

// runRecordDispatches implements `flow record dispatches`: Run.Dispatches alone as a JSON array, for
// guards. A store it could not reach exits non-zero, never rendered as an empty array.
func runRecordDispatches(ctx context.Context, deps cmdDeps, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	return runRecordRunRows(ctx, deps, "dispatches", args, getenv, stdout, stderr, func(r records.Run) any {
		if r.Dispatches == nil {
			return []records.Dispatch{}
		}
		return r.Dispatches
	})
}

// runRecordRunRows is a read verb printing one kind of the change's run
// record rows as a JSON array: a change the store has never heard of is
// `[]`, any other failed read exits 1 with nothing on stdout.
func runRecordRunRows(ctx context.Context, deps cmdDeps, verb string, args []string, getenv func(string) string, stdout, stderr io.Writer, rows func(records.Run) any) int {
	fset := flag.NewFlagSet("flow record "+verb, flag.ContinueOnError)
	fset.SetOutput(stderr)
	var f recordIdentityFlags
	registerRecordIdentityFlags(fset, &f, getenv)

	if ok, code := parseRecordFlags(deps, fset, &f, args, getenv, stderr); !ok {
		return code
	}

	projectKey, _, err := deps.projectKey(f.dir)
	if err != nil {
		fmt.Fprintf(stderr, "flow: resolve project key: %v\n", err)
		return 1
	}

	run, callErr := callRecord(ctx, deps, f.addr, f.timeout, func(ctx context.Context, cl *client.Client) (records.Run, error) {
		return cl.GetRunRecord(ctx, projectKey, f.change)
	})
	switch {
	case callErr == nil:
	case errors.Is(callErr, client.ErrNotFound):
		// The store was reached and has never heard of this change --
		// "no rows" is a fact, not a failure, and prints as an empty
		// array below exactly as the findings verb treats it.
		run = records.Run{Change: f.change}
	default:
		return storeFailed(stderr, verb, callErr)
	}

	body, err := json.Marshal(rows(run))
	if err != nil {
		fmt.Fprintf(stderr, "flow: encode %s: %v\n", verb, err)
		return 1
	}
	fmt.Fprintln(stdout, string(body))
	return 0
}

// runRecordNextRound implements `flow record next-round`: one more than the
// highest round any pass, finding, mutation or panel dispatch row of the change
// carries, or 0 for a change with none -- the round a panel run opens with, read from the
// store so a later run cannot reuse an earlier run's round.
func runRecordNextRound(ctx context.Context, deps cmdDeps, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	run, code, ok := readNextRecord(ctx, deps, "next-round", args, getenv, stderr)
	if !ok {
		return code
	}

	fmt.Fprintln(stdout, highestRecordedRound(run)+1)
	return 0
}

// nextFindingRef is one more than the highest F<n> any finding row of run
// carries, or 1 for a run with none.
func nextFindingRef(run records.Run) int {
	next := 1
	for _, f := range run.Findings {
		if n, err := strconv.Atoi(strings.TrimPrefix(f.Ref, "F")); err == nil {
			next = max(next, n+1)
		}
	}
	return next
}

// readNextRecord reads the change's run record for next-round:
// a change the store has never heard of is an empty record, any other
// failed read exits 1 with nothing on stdout.
func readNextRecord(ctx context.Context, deps cmdDeps, name string, args []string, getenv func(string) string, stderr io.Writer) (records.Run, int, bool) {
	fset := flag.NewFlagSet("flow record "+name, flag.ContinueOnError)
	fset.SetOutput(stderr)
	var f recordIdentityFlags
	registerRecordIdentityFlags(fset, &f, getenv)

	if ok, code := parseRecordFlags(deps, fset, &f, args, getenv, stderr); !ok {
		return records.Run{}, code, false
	}

	projectKey, _, err := deps.projectKey(f.dir)
	if err != nil {
		fmt.Fprintf(stderr, "flow: resolve project key: %v\n", err)
		return records.Run{}, 1, false
	}

	run, callErr := callRecord(ctx, deps, f.addr, f.timeout, func(ctx context.Context, cl *client.Client) (records.Run, error) {
		return cl.GetRunRecord(ctx, projectKey, f.change)
	})
	if callErr != nil && !errors.Is(callErr, client.ErrNotFound) {
		return records.Run{}, storeFailed(stderr, name, callErr), false
	}
	return run, 0, true
}

// runRecordDecision implements `flow record decision`: one run's decision, once per -session-token, so
// a resumed run reads it back. -file is the whole JSON body, a path or "-" for stdin. Token and body
// (json.Valid, parseDecision) are validated before the store is contacted.
func runRecordDecision(ctx context.Context, deps cmdDeps, args []string, getenv func(string) string, stdin io.Reader, stdout, stderr io.Writer) int {
	fset := flag.NewFlagSet("flow record decision", flag.ContinueOnError)
	fset.SetOutput(stderr)
	var f recordIdentityFlags
	registerRecordIdentityFlags(fset, &f, getenv)
	sessionToken := fset.String("session-token", "", "the run's own literal session token, unchanged from the mark that opened the run -- never a shell substitution (default: the calling agent's, as flow stage begin infers it; required where none is inferred)")
	file := fset.String("file", "", "path to the decision JSON body, or \"-\" to read it from stdin (required)")

	if ok, code := parseRecordFlags(deps, fset, &f, args, getenv, stderr); !ok {
		return code
	}
	callerToken(sessionToken, getenv)
	if !requireRecordFlags(stderr,
		[2]string{"-session-token", *sessionToken},
		[2]string{"-file", *file},
	) {
		return 2
	}
	if err := validateSessionToken(*sessionToken); err != nil {
		fmt.Fprintf(stderr, "flow: %v\n", err)
		return 2
	}

	var body []byte
	var err error
	if *file == "-" {
		body, err = io.ReadAll(stdin)
	} else {
		body, err = os.ReadFile(deps.path(*file))
	}
	if err != nil {
		fmt.Fprintf(stderr, "flow: read -file %q: %v\n", *file, err)
		return 2
	}
	if !json.Valid(body) {
		fmt.Fprintln(stderr, "flow: -file body must be valid JSON")
		return 2
	}

	projectKey, _, err := deps.projectKey(f.dir)
	if err != nil {
		fmt.Fprintf(stderr, "flow: resolve project key: %v\n", err)
		return 1
	}

	if err := parseDecision(body); err != nil {
		fmt.Fprintf(stderr, "flow: -file: %v\n", err)
		return 2
	}
	in := records.Decision{SessionToken: *sessionToken, Decision: json.RawMessage(body)}
	out, callErr := callRecord(ctx, deps, f.addr, f.timeout, func(ctx context.Context, cl *client.Client) (records.Decision, error) {
		d, _, err := cl.RecordDecision(ctx, projectKey, f.change, in)
		return d, err
	})
	if callErr == nil {
		fmt.Fprintf(stdout, "recorded: decision %d\n", out.ID)
	}
	return classifyRecordWrite(callErr, "decision", stderr)
}

// runRecordDecisions implements `flow record decisions`: a change's recorded decisions, newest first,
// as a JSON array, so a resumed run recovers its choice. An unreachable store exits non-zero; an unknown
// change is just an empty list, with no ErrNotFound case.
func runRecordDecisions(ctx context.Context, deps cmdDeps, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	fset := flag.NewFlagSet("flow record decisions", flag.ContinueOnError)
	fset.SetOutput(stderr)
	var f recordIdentityFlags
	registerRecordIdentityFlags(fset, &f, getenv)

	if ok, code := parseRecordFlags(deps, fset, &f, args, getenv, stderr); !ok {
		return code
	}

	projectKey, _, err := deps.projectKey(f.dir)
	if err != nil {
		fmt.Fprintf(stderr, "flow: resolve project key: %v\n", err)
		return 1
	}

	out, callErr := callRecord(ctx, deps, f.addr, f.timeout, func(ctx context.Context, cl *client.Client) ([]records.Decision, error) {
		return cl.ListDecisions(ctx, projectKey, f.change)
	})
	if callErr != nil {
		return storeFailed(stderr, "decisions", callErr)
	}
	if out == nil {
		out = []records.Decision{}
	}
	body, err := json.Marshal(out)
	if err != nil {
		fmt.Fprintf(stderr, "flow: encode decisions: %v\n", err)
		return 1
	}
	fmt.Fprintln(stdout, string(body))
	return 0
}

// runRecordPass implements `flow record pass`: one append-only pass-log entry. There is no key or
// dedup, so a replayed write at worst duplicates a line.
func runRecordPass(ctx context.Context, deps cmdDeps, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	fset := flag.NewFlagSet("flow record pass", flag.ContinueOnError)
	fset.SetOutput(stderr)
	var f recordIdentityFlags
	registerRecordIdentityFlags(fset, &f, getenv)
	// 0 is the initial panel and a meaningful value, so -round carries no
	// "not given" sentinel, exactly as `flow record finding`'s -round does.
	round := fset.Int("round", 0, "the round the entry belongs to: 0 for the initial panel, 1..n for a fix round")
	note := fset.String("note", "", "the pass-log line itself, verbatim (required)")

	if ok, code := parseRecordFlags(deps, fset, &f, args, getenv, stderr); !ok {
		return code
	}
	if code := requireChangeCheckout(ctx, deps, f.addr, f.timeout, f.dir, f.change, stderr); code != 0 {
		return code
	}
	if !requireRecordFlags(stderr, [2]string{"-note", *note}) {
		return 2
	}
	// A one-word note is a placeholder, never a pass-log line.
	if len(strings.Fields(*note)) < 2 {
		fmt.Fprintf(stderr, "flow: record pass: -note %q is one word — a pass-log line says what happened, in two words at least\n", *note)
		return 2
	}
	// The `dispatched:` line is rendered from the panel dispatch rows: a hand copy can only contradict
	// the row it describes.
	if strings.HasPrefix(strings.TrimSpace(*note), "dispatched:") {
		fmt.Fprintln(stderr, "flow: record pass: -note opens with dispatched: -- that line is rendered from each panel-<round>-<slot> key's `flow record dispatch begin` row, never written by hand; drop it from -note")
		return 2
	}
	projectKey, _, err := deps.projectKey(f.dir)
	if err != nil {
		fmt.Fprintf(stderr, "flow: resolve project key: %v\n", err)
		return 1
	}

	if roundBeyondNext(ctx, deps, f, projectKey, "pass", *round, stderr) {
		return 2
	}

	in := records.Pass{Round: *round, Note: *note}
	out, callErr := callRecord(ctx, deps, f.addr, f.timeout, func(ctx context.Context, cl *client.Client) (records.Pass, error) {
		return cl.RecordPass(ctx, projectKey, f.change, in)
	})
	if callErr == nil {
		fmt.Fprintf(stdout, "recorded: pass %d\n", out.ID)
	}
	return classifyRecordWrite(callErr, "pass", stderr)
}

// requireChangeCheckout refuses a run-record write for a change no checkout of dir's repository carries,
// so a write from the wrong repository is not filed under another project. Accepted: any worktree holding
// .flow/changes/<change> or on branch flow/<change>, or a flowd record of the change under dir's project
// (a landed change). It returns 0 accepted, 2 refused, 1 flowd unreachable for that lookup.
func requireChangeCheckout(ctx context.Context, deps cmdDeps, addr string, timeout time.Duration, dir, change string, stderr io.Writer) int {
	if change == "" || change == "archive" || change == "." || strings.Contains(change, "..") || strings.ContainsAny(change, `/\\`) {
		fmt.Fprintf(stderr, "flow: %q is not a change name -- refused\n", change)
		return 2
	}
	carrying, err := changeCheckouts(deps, dir, change)
	if err != nil {
		fmt.Fprintf(stderr, "flow: list the checkouts of %s: %v\n", dir, err)
		return 2
	}
	if len(carrying) > 0 {
		return 0
	}
	if projectKey, _, err := deps.projectKey(dir); err == nil {
		_, err := callRecord(ctx, deps, addr, timeout, func(ctx context.Context, cl *client.Client) ([]byte, error) {
			return cl.GetChange(ctx, projectKey, change)
		})
		if err == nil {
			return 0
		}
		if errors.Is(err, client.ErrUnavailable) {
			return storeFailed(stderr, "look up change "+change, err)
		}
	}
	fmt.Fprintf(stderr, "flow: no checkout of the repository holding %s carries change %q (.flow/changes/, branch flow/%s or a flowd change record) -- refused, so the row is not filed under the wrong project; pass -C <the change's canonical worktree>\n", dir, change, change)
	return 2
}

// changeRoot is change's scratch directory in worktree wt.
func changeRoot(wt, change string) string { return filepath.Join(wt, ".flow", "changes", change) }

// hasChangeRoot reports whether wt holds change's scratch directory.
func hasChangeRoot(wt, change string) bool {
	fi, err := os.Stat(changeRoot(wt, change))
	return err == nil && fi.IsDir()
}

// changeCheckouts are the worktrees of dir's repository that hold change
// under .flow/changes/ or are checked out on branch refs/heads/flow/<change>,
// in `git worktree list` order, each once.
func changeCheckouts(deps cmdDeps, dir, change string) (carrying []string, err error) {
	out, err := deps.git(dir, "worktree", "list", "--porcelain")
	if err != nil {
		return nil, err
	}
	var wt string
	for line := range strings.Lines(out) {
		line = strings.TrimRight(line, "\n")
		if line == "branch refs/heads/flow/"+change && wt != "" && !slices.Contains(carrying, wt) {
			carrying = append(carrying, wt)
			continue
		}
		next, ok := strings.CutPrefix(line, "worktree ")
		if !ok {
			continue
		}
		wt = next
		if hasChangeRoot(wt, change) {
			carrying = append(carrying, wt)
		}
	}
	return carrying, nil
}

// findingLineBeyondFile judges a finding's file:line (path before the first :<digits>). A relative path
// joins each root; an absolute one is read as given. beyond only when some root holds path as a regular
// file and every holding root has fewer than line lines; an unheld path is not judged. lines is the longest.
func findingLineBeyondFile(location string, roots []string) (path string, line, lines int, beyond bool) {
	loc := locationLineRe.FindStringIndex(location)
	if loc == nil {
		return "", 0, 0, false
	}
	path = location[:loc[0]]
	line, _ = strconv.Atoi(location[loc[0]+1 : loc[1]])
	candidates := []string{path}
	if !filepath.IsAbs(path) {
		candidates = nil
		for _, r := range roots {
			candidates = append(candidates, filepath.Join(r, path))
		}
	}
	held := false
	for _, c := range candidates {
		if fi, err := os.Stat(c); err != nil || !fi.Mode().IsRegular() {
			continue
		}
		b, err := os.ReadFile(c)
		if err != nil {
			continue
		}
		held = true
		n := bytes.Count(b, []byte("\n"))
		if len(b) > 0 && b[len(b)-1] != '\n' {
			n++
		}
		if n >= line {
			return path, line, n, false
		}
		lines = max(lines, n)
	}
	return path, line, lines, held
}

// mutationRoots is the -C repository's top level plus every key of the
// worktrees map in the change's state record.
func mutationRoots(ctx context.Context, deps cmdDeps, f recordIdentityFlags, projectKey string) []string {
	var roots []string
	if top, err := deps.gitRoot(f.dir); err == nil {
		roots = append(roots, top)
	}
	body, err := getChange(ctx, deps, f.addr, f.timeout, projectKey, f.change)
	if err != nil {
		return roots
	}
	var state struct {
		Worktrees map[string]any `json:"worktrees"`
	}
	if json.Unmarshal(body, &state) != nil {
		return roots
	}
	peers := slices.Sorted(maps.Keys(state.Worktrees))
	return append(roots, peers...)
}

// parseDecision checks only what a consumer of a recorded decision.json
// reads: every task names its id and paths (one implementer dispatch per task),
// every panel entry is one slot or a kept decision's two-slot bundle, and
// visual.verify is one of its three words.
func parseDecision(body []byte) error {
	var d struct {
		Tasks []struct {
			ID    string   `json:"id"`
			Paths []string `json:"paths"`
		} `json:"tasks"`
		Panel []struct {
			Slots []string `json:"slots"`
		} `json:"panel"`
		Visual *struct {
			Verify string `json:"verify"`
		} `json:"visual"`
	}
	if err := json.Unmarshal(body, &d); err != nil {
		return fmt.Errorf("not a decision: %v", err)
	}
	if len(d.Tasks) == 0 {
		return errors.New("tasks is empty: the decision lists every task")
	}
	for i, t := range d.Tasks {
		if strings.TrimSpace(t.ID) == "" || len(t.Paths) == 0 {
			return fmt.Errorf("tasks[%d] names no id or no paths", i)
		}
		for _, p := range t.Paths {
			if c := path.Clean(strings.TrimSpace(p)); c == "." || c == ".." || path.IsAbs(c) || strings.HasPrefix(c, "../") {
				return fmt.Errorf("tasks[%d] names path %q, which is no file or directory", i, p)
			}
		}
	}
	for i, b := range d.Panel {
		if len(b.Slots) < 1 || len(b.Slots) > 2 {
			return fmt.Errorf("panel[%d] holds %d slots, want one or two", i, len(b.Slots))
		}
	}
	if d.Visual == nil || !slices.Contains([]string{"required", "skipped", "not configured"}, d.Visual.Verify) {
		got := ""
		if d.Visual != nil {
			got = d.Visual.Verify
		}
		return fmt.Errorf("visual.verify %q is not one of required, skipped, not configured", got)
	}
	return nil
}

// inferChange is the change a call that names none works on: the branch of dir's checkout, less a
// `flow/` prefix, when that checkout carries .flow/changes/<name>; "" anywhere else. An explicit flag
// wins, and an empty result is reported by the caller's "required" check.
var executorBranch = regexp.MustCompile(`^(.+)-r[0-9]+$`)

func inferChange(deps cmdDeps, dir string) string {
	git := func(a ...string) string {
		out, err := deps.git(dir, a...)
		if err != nil {
			return ""
		}
		return strings.TrimSpace(out)
	}
	top, branch := git("rev-parse", "--show-toplevel"), git("symbolic-ref", "--short", "-q", "HEAD")
	name := strings.TrimPrefix(branch, "flow/")
	if top == "" || name == "" || strings.Contains(name, "/") {
		return ""
	}
	if hasChangeRoot(top, name) {
		return name
	}
	// A parallel executor's branch is <name>-r<n>, in a checkout carrying
	// .flow/changes/<name>/.
	if m := executorBranch.FindStringSubmatch(name); m != nil && hasChangeRoot(top, m[1]) {
		return m[1]
	}
	return ""
}
