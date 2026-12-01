package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/tweety53/agents/stats/internal/client"
	"github.com/tweety53/agents/stats/internal/fallback"
	"github.com/tweety53/agents/stats/internal/stages"
)

// defaultAddr is flowd's default bind address (internal/config.DefaultHost
// and DefaultPort), named again here rather than imported: cmd/flow does
// not otherwise depend on internal/config, and importing it for one string
// would pull the daemon's own configuration surface into the CLI for no
// reason -- the two are allowed to agree on a string constant without
// sharing a package.
const defaultAddr = "http://127.0.0.1:4173"

// resolveDefaultAddr returns resolveRecordsAddr's fallback:
// FLOW_ADDR when it is set to a non-empty value, defaultAddr otherwise -- mirroring
// how internal/config.FromEnv already treats an empty environment
// variable as unset.
//
// The -addr flag itself already existed and was never the problem: it
// simply was not passed. What was missing was a way to set the address
// once per session instead of remembering it on every single command --
// FLOW_ADDR is that mechanism. An explicit -addr still wins, since the
// flag's default is all this changes.
func resolveDefaultAddr(getenv func(string) string) string {
	if v := getenv("FLOW_ADDR"); v != "" {
		return v
	}
	return defaultAddr
}

// resolveRecordsAddr returns the value the record family's -addr flag
// registrations (registerRecordConnFlags, which `flow self-review bundle`
// shares) take as their default: FLOW_RECORDS_ADDR when it is set to a
// non-empty value, then FLOW_ADDR, then defaultAddr -- the same
// empty-means-unset reading resolveDefaultAddr applies.
//
// The record family gets its own variable because the two addresses legitimately
// differ inside an apply worktree: the workspace resolves FLOW_ADDR to the
// workspace daemon, whose database `flow-guard workspace remove` drops at
// cleanup, while the run record -- dispatches, findings, and everything else
// `flow record` writes and `flow self-review bundle` renders -- has to outlive
// that cleanup, so a deferred self-review bundle is complete regardless of
// worktree cleanup. Declaring the records address in the project's
// `## workspace isolation` table (a no-token `url` row) is what puts
// FLOW_RECORDS_ADDR in a worktree's environment; without the row the record
// family follows FLOW_ADDR, which keeps a main checkout and a session pointed
// at a second daemon (the ui-test stack) exactly where they are today.
func resolveRecordsAddr(getenv func(string) string) string {
	if v := getenv("FLOW_RECORDS_ADDR"); v != "" {
		return v
	}
	return resolveDefaultAddr(getenv)
}

// noteAddrUsage prints one line to stderr naming the environment variable
// that decided the address a command is about to use, but only when that
// address came from the environment rather than from an explicit -addr flag
// on this invocation: fset.Visit only calls back for a flag actually set on
// the command line, so "addr" not appearing there means the value is a
// resolver default. The variable named is the one whose value the address
// equals -- FLOW_RECORDS_ADDR first, since resolveRecordsAddr consults it
// before FLOW_ADDR -- so a verb outside the record family never wears a
// records line for an address the records variable did not decide, and an
// explicit flag silences the note entirely.
//
// This exists because both variables are meant to be exported once per shell
// session or workspace (see README.md's "The UI-test stack"), and an export
// outlives the command that motivated it -- every store-touching `flow`
// command afterwards in that shell silently inherits it, with no other
// signal, since a successful write exits 0 the same way whether it reached
// the live daemon or a test one. Call this after fset.Parse succeeds, once
// per command, so a stray or stale export is visible before its effect is.
func noteAddrUsage(fset *flag.FlagSet, stderr io.Writer, addr string, getenv func(string) string) {
	explicit := false
	fset.Visit(func(fl *flag.Flag) {
		if fl.Name == "addr" {
			explicit = true
		}
	})
	if explicit {
		return
	}
	if v := getenv("FLOW_RECORDS_ADDR"); v != "" && addr == v {
		fmt.Fprintf(stderr, "flow: using FLOW_RECORDS_ADDR=%s\n", v)
		return
	}
	if v := getenv("FLOW_ADDR"); v != "" && addr == v {
		fmt.Fprintf(stderr, "flow: using FLOW_ADDR=%s\n", v)
	}
}

// defaultTimeout bounds how long a call waits for the store. flowd is a
// local daemon, so a short bound is ample. A var only so a test can
// shorten it (shortDefaultTimeout in state_test.go).
var defaultTimeout = 2 * time.Second

// storeUnreachable reports a flowd that could not answer a call: one loud
// line naming the cause and the start command, exit 1. Nothing is queued
// for later -- flowd is a local daemon, every run's kickoff reads the state
// first (skills/flow/SKILL.md, Reading the state), and a run that finds it
// down stops there rather than writing past it. Only a refused connection
// proves nothing reached flowd; a timeout or a 5xx may follow a committed
// write, so that line says to read it back before re-running.
func storeUnreachable(stderr io.Writer, err error) int {
	if errors.Is(err, syscall.ECONNREFUSED) {
		fmt.Fprintf(stderr, "⛔ flow: flowd unreachable -- nothing recorded (%v); start it with `make -C <agents repo>/stats restart` and re-run\n", err)
	} else {
		fmt.Fprintf(stderr, "⛔ flow: flowd unreachable -- outcome unknown, read it back before re-running (%v); if flowd is down, start it with `make -C <agents repo>/stats restart`\n", err)
	}
	return 1
}

// storeFailed reports a failed flowd call: an unavailable store as
// storeUnreachable's line with <what> leading its cause, any other error as
// `flow: <what>: <err>`; exit 1.
func storeFailed(stderr io.Writer, what string, err error) int {
	if errors.Is(err, client.ErrUnavailable) {
		return storeUnreachable(stderr, fmt.Errorf("%s: %w", what, err))
	}
	fmt.Fprintf(stderr, "flow: %s: %v\n", what, err)
	return 1
}

// maxStdinBytes caps how much `state set` reads from stdin -- the same cap
// the daemon itself enforces on a PUT body (internal/api.maxRequestBodyBytes),
// so a caller that would be refused by the daemon anyway fails the same way
// locally instead of buffering an unbounded stream first.
const maxStdinBytes = 1 << 20

const stateUsage = `usage: flow state get     [-addr url] [-timeout dur] [-C dir] <name>
       flow state set     [-addr url] [-timeout dur] [-C dir] <name>
       flow state add-worktree [-addr url] [-timeout dur] [-C dir] <name> <abs-path> <merge-base>
       flow state list    [-addr url] [-timeout dur] [-C dir]
       flow state find    [-addr url] [-timeout dur] [-C dir] <name>
       flow state resolve [-addr url] [-timeout dur] [-C dir]
       flow state dir     [-C dir]

state get resolves <name> as an exact change name first; when the store holds no
change under that exact name, it retries against the resolved project's
candidate set (the same set 'state resolve' prints) for exactly one change
whose name is <name> or starts with "<name>-" -- so a bare Jira key such as
"kan-574" finds "kan-574-step-1-frontend-..." without the caller spelling out
the slug. Exactly one match prints that change's record, same as an exact hit.
Zero matches is the ordinary "no state recorded" miss (exit 1). More than one
match is reported as ambiguous, one candidate per line with its state, and
exits 2 -- the caller must name the change exactly rather than have one
silently guessed.
state set reads the change's whole state as JSON from stdin.
state add-worktree records one worktree in the change's record: it reads the
record (exact name), sets worktrees[<abs-path>] to <merge-base>, keeps every
other field and every peer worktree -- state is never touched -- and writes
it back as state set does. It exits 2 on a relative path or a merge base
that is not a 40-character lowercase hex sha, and 1 when no record, or only
a stage mark's synthetic record, exists yet -- writing nothing in either
case.
state find prints every project's record for one change name as
{"records":[...]} -- records are keyed by project and name together, so
the answer is an array, never one -- each naming its projectKey, name,
state, worktrees, updatedAt and updatedBy.
state list prints every change the store holds for the resolved project
as {"records":[...]}.
state resolve prints the change-name candidate set a caller resolves a
bare change name against, {"candidates":[...]}: every board row whose
state is not FINISHED.
state dir prints the resolved project's state directory as one line --
the same project key state get/state set resolve (-C dir, default: cwd),
with no store contact anywhere on the path. It is the one resolvable
place for that path: a caller passes what it prints to guards and
scripts rather than deriving the location by hand
(skills/flow-contracts/core.md).

Every verb but dir is one HTTP request to flowd: a flowd that cannot be
reached exits 1 with one loud line, and nothing is written anywhere else.
`

func runState(ctx context.Context, args []string, getenv func(string) string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, stateUsage)
		return 2
	}

	switch args[0] {
	case "get":
		return runStateGet(ctx, args[1:], getenv, stdout, stderr)
	case "set":
		return runStateSet(ctx, args[1:], getenv, stdin, stdout, stderr)
	case "add-worktree":
		return runStateAddWorktree(ctx, args[1:], getenv, stderr)
	case "list":
		return runStateList(ctx, args[1:], getenv, stdout, stderr)
	case "find":
		return runStateFind(ctx, args[1:], getenv, stdout, stderr)
	case "resolve":
		return runStateResolve(ctx, args[1:], getenv, stdout, stderr)
	case "dir":
		return runStateDir(args[1:], getenv, stdout, stderr)
	default:
		fmt.Fprintf(stderr, "flow: unknown state command %q\n", args[0])
		fmt.Fprint(stderr, stateUsage)
		return 2
	}
}

// dirFlagUsage is the -C flag's help string, written once: every state verb
// that resolves a project key registers the same flag with the same words,
// and a wording fix lands once instead of once per parser.
const dirFlagUsage = "resolve the project key as if run from this directory (default: cwd)"

// registerDirFlag registers the -C flag every state verb that resolves a
// project key carries, onto dir.
func registerDirFlag(fset *flag.FlagSet, dir *string) {
	fset.StringVar(dir, "C", "", dirFlagUsage)
}

// resolveFlagDir applies what -C's help promises: an unset -C resolves
// through the process's working directory.
func resolveFlagDir(dir string) (string, error) {
	if dir != "" {
		return dir, nil
	}
	wd, err := os.Getwd()
	if err != nil {
		return "", fmt.Errorf("resolve working directory: %w", err)
	}
	return wd, nil
}

// stateFlags is the flag.FlagSet common to `state get` and `state set`, and
// the working directory and identity it resolves. dir is where git is
// asked to resolve the project key from -- exposed as -C, mirroring git's
// own flag, so a test (or an operator working from a script) can point
// resolution somewhere other than the process's actual cwd.
type stateFlags struct {
	addr    string
	timeout time.Duration
	dir     string
	name    string
	// args is every positional argument; name is args[0].
	args []string
}

func parseStateFlags(fset *flag.FlagSet, args []string, getenv func(string) string, stderr io.Writer) (stateFlags, error) {
	return parseStateFlagsN(fset, args, getenv, stderr, 1, "expected exactly one argument, the change name")
}

// parseInterspersed parses fset over args and returns the positionals in
// order. Flags may follow the positionals too: the flag package stops at the
// first one, so parse again after each. A positional is never a flag — a
// change name, a path or a sha cannot begin with "-".
func parseInterspersed(fset *flag.FlagSet, args []string) ([]string, error) {
	var pos []string
	for {
		if err := fset.Parse(args); err != nil {
			return nil, err
		}
		if fset.NArg() == 0 {
			return pos, nil
		}
		pos = append(pos, fset.Arg(0))
		args = fset.Args()[1:]
	}
}

// parseStateFlagsN is parseStateFlags for a verb taking n positional
// arguments, the first the change name; wrong names the refusal.
func parseStateFlagsN(fset *flag.FlagSet, args []string, getenv func(string) string, stderr io.Writer, n int, wrong string) (stateFlags, error) {
	fset.SetOutput(stderr)
	f := stateFlags{}
	registerRecordsAddrFlag(fset, &f.addr, getenv)
	fset.DurationVar(&f.timeout, "timeout", defaultTimeout, "store request timeout")
	registerDirFlag(fset, &f.dir)
	pos, err := parseInterspersed(fset, args)
	if err != nil {
		return stateFlags{}, err
	}
	noteAddrUsage(fset, stderr, f.addr, getenv)
	if len(pos) != n {
		return stateFlags{}, errors.New(wrong)
	}
	f.args = pos
	f.name = f.args[0]
	dir, err := resolveFlagDir(f.dir)
	if err != nil {
		return stateFlags{}, err
	}
	f.dir = dir
	return f, nil
}

// markSyntheticIfNeeded decodes body as a JSON object and, when its
// "updatedBy" field is exactly stages.SyntheticChangeUpdatedBy, adds
// `"synthetic": true` to the object before re-encoding. This is the
// machine-checkable form a caller (skills/flow/SKILL.md's Reading the
// state) tests instead of comparing "updatedBy" strings itself -- a rule
// enforced by a field a caller can test beats one enforced only by a
// skill's prose (design.md, kan-174, "read state, then mark").
//
// Any decode failure, or a body with no "updatedBy" field at all, passes
// body through completely unchanged -- byte for byte when it is not a
// synthetic record, which is the common case and is what keeps this
// function from disturbing state get's existing pass-through behaviour.
func markSyntheticIfNeeded(body []byte) []byte {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(body, &raw); err != nil {
		return body
	}
	updatedByField, ok := raw["updatedBy"]
	if !ok {
		return body
	}
	var updatedBy string
	if err := json.Unmarshal(updatedByField, &updatedBy); err != nil {
		return body
	}
	if updatedBy != stages.SyntheticChangeUpdatedBy {
		return body
	}
	raw["synthetic"] = json.RawMessage("true")
	out, err := json.Marshal(raw)
	if err != nil {
		return body
	}
	return out
}

// runStateGet implements `flow state get <name>`. It prints the store's
// record to stdout on success; a flowd that cannot answer exits 1
// (storeUnreachable).
//
// An exact-name miss (client.ErrNotFound) is not immediately reported: see
// resolvePrefixCandidate for the one retry this command makes before
// falling back to the plain "no state recorded" miss.
func runStateGet(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	fset := flag.NewFlagSet("flow state get", flag.ContinueOnError)
	f, err := parseStateFlags(fset, args, getenv, stderr)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		fmt.Fprintf(stderr, "flow: %v\n", err)
		fmt.Fprint(stderr, stateUsage)
		return 2
	}

	projectKey, _, err := fallback.ProjectKey(f.dir)
	if err != nil {
		fmt.Fprintf(stderr, "flow: resolve project key: %v\n", err)
		return 1
	}

	body, getErr := getChange(ctx, f.addr, f.timeout, projectKey, f.name)
	switch {
	case getErr == nil:
		_, _ = stdout.Write(markSyntheticIfNeeded(body))
		return 0
	case errors.Is(getErr, client.ErrNotFound):
		resolved, ambiguous, candidates := resolvePrefixCandidate(ctx, f.addr, f.timeout, projectKey, f.name)
		if len(resolved) > 0 {
			if retryBody, retryErr := getChange(ctx, f.addr, f.timeout, projectKey, resolved); retryErr == nil {
				_, _ = stdout.Write(markSyntheticIfNeeded(retryBody))
				return 0
			}
			// The candidate the board just named is gone by the time this
			// retry ran (a race with a delete/rename) -- fall through to
			// the ordinary miss below rather than report a stale name.
		}
		if ambiguous {
			fmt.Fprintf(stderr, "flow: %q matches more than one change for %s -- name it exactly:\n", f.name, projectKey)
			for _, c := range candidates {
				fmt.Fprintf(stderr, "  %s (%s)\n", c.Name, c.State)
			}
			return 2
		}
		fmt.Fprintf(stderr, "flow: no state recorded for %s/%s\n", projectKey, f.name)
		return 1
	default:
		return storeUnreachable(stderr, getErr)
	}
}

// runStateSet implements `flow state set <name>`, reading the whole
// record as JSON from stdin. A successful write to the store exits 0
// silently. A monotonic refusal (the store was reached and correctly said
// no) is reported and exits non-zero, and so is a flowd that cannot answer.
func runStateSet(ctx context.Context, args []string, getenv func(string) string, stdin io.Reader, _, stderr io.Writer) int {
	fset := flag.NewFlagSet("flow state set", flag.ContinueOnError)
	f, err := parseStateFlags(fset, args, getenv, stderr)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		fmt.Fprintf(stderr, "flow: %v\n", err)
		fmt.Fprint(stderr, stateUsage)
		return 2
	}

	body, err := io.ReadAll(io.LimitReader(stdin, maxStdinBytes+1))
	if err != nil {
		fmt.Fprintf(stderr, "flow: read state from stdin: %v\n", err)
		return 1
	}
	if len(body) > maxStdinBytes {
		fmt.Fprintf(stderr, "flow: state on stdin exceeds %d bytes\n", maxStdinBytes)
		return 2
	}
	if !isJSONObject(body) {
		fmt.Fprintln(stderr, "flow: state on stdin must be a JSON object")
		return 2
	}
	return writeState(ctx, f, body, stderr, getenv)
}

// writeState is state set's write tail, shared with state add-worktree:
// stamp, validate, put.
func writeState(ctx context.Context, f stateFlags, body []byte, stderr io.Writer, getenv func(string) string) int {
	// Stamp before anything reads body, so the one clock read is what
	// reaches the store.
	body, err := stampUpdatedAt(body)
	if err != nil {
		fmt.Fprintf(stderr, "flow: stamp updatedAt: %v\n", err)
		return 1
	}

	// Before anything is written -- see validateWorktreeMergeBases.
	if err := validateWorktreeMergeBases(body); err != nil {
		fmt.Fprintf(stderr, "flow: %v\n", err)
		return 2
	}

	projectKey, mainCheckout, err := fallback.ProjectKey(f.dir)
	if err != nil {
		fmt.Fprintf(stderr, "flow: resolve project key: %v\n", err)
		return 1
	}

	putErr := putChange(ctx, f.addr, f.timeout, projectKey, f.name, mainCheckout, body)
	switch {
	case putErr == nil:
		return 0
	case errors.Is(putErr, client.ErrRefused):
		fmt.Fprintf(stderr, "flow: state set refused: %v\n", putErr)
		return 1
	default:
		return storeUnreachable(stderr, putErr)
	}
}

// runStateAddWorktree implements `flow state add-worktree <name> <abs-path>
// <merge-base>`: read the change's record, set worktrees[<abs-path>] to
// <merge-base>, write it back through writeState. The merge is over the raw
// JSON object, so every other field -- state included -- and every peer
// worktree reaches the write unchanged. Both arguments are validated before
// anything is read, and a missing or synthetic-only record is refused
// before anything is written: a worktree is recorded only onto a change
// whose STARTED write has happened.
func runStateAddWorktree(ctx context.Context, args []string, getenv func(string) string, stderr io.Writer) int {
	fset := flag.NewFlagSet("flow state add-worktree", flag.ContinueOnError)
	f, err := parseStateFlagsN(fset, args, getenv, stderr, 3,
		"expected three arguments: the change name, the worktree's absolute path and its merge base")
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		fmt.Fprintf(stderr, "flow: %v\n", err)
		fmt.Fprint(stderr, stateUsage)
		return 2
	}
	path, mergeBase := f.args[1], f.args[2]
	if !filepath.IsAbs(path) {
		fmt.Fprintf(stderr, "flow: worktree path %q is not absolute\n", path)
		return 2
	}
	if !mergeBasePattern.MatchString(mergeBase) {
		fmt.Fprintf(stderr, "flow: merge base %q is not a 40-character lowercase hex sha\n", mergeBase)
		return 2
	}

	projectKey, _, err := fallback.ProjectKey(f.dir)
	if err != nil {
		fmt.Fprintf(stderr, "flow: resolve project key: %v\n", err)
		return 1
	}
	body, getErr := getChange(ctx, f.addr, f.timeout, projectKey, f.name)
	switch {
	case getErr == nil:
	case errors.Is(getErr, client.ErrNotFound):
		body = nil
	default:
		return storeUnreachable(stderr, getErr)
	}
	var record map[string]json.RawMessage
	if len(body) == 0 || json.Unmarshal(body, &record) != nil || record == nil {
		fmt.Fprintf(stderr, "flow: no state recorded for %s/%s -- write STARTED before adding a worktree\n", projectKey, f.name)
		return 1
	}
	var updatedBy string
	_ = json.Unmarshal(record["updatedBy"], &updatedBy)
	if updatedBy == stages.SyntheticChangeUpdatedBy {
		fmt.Fprintf(stderr, "flow: only a synthetic record for %s/%s -- write STARTED before adding a worktree\n", projectKey, f.name)
		return 1
	}

	var worktrees map[string]json.RawMessage
	if err := json.Unmarshal(record["worktrees"], &worktrees); err != nil || worktrees == nil {
		worktrees = map[string]json.RawMessage{}
	}
	worktrees[path], _ = json.Marshal(mergeBase)
	record["worktrees"], _ = json.Marshal(worktrees)
	merged, err := json.Marshal(record)
	if err != nil {
		fmt.Fprintf(stderr, "flow: encode merged state: %v\n", err)
		return 1
	}
	return writeState(ctx, f, merged, stderr, getenv)
}

// stateListFlags is parseStateFlags' sibling for `state list`, which takes
// no positional argument (there is no single change to name) -- kept as
// its own small parser rather than stretching parseStateFlags' "exactly
// one argument" rule to accept zero, which would silently loosen `state
// get`/`state set`'s own argument checking along with it.
type stateListFlags struct {
	addr    string
	timeout time.Duration
	dir     string
}

func parseStateListFlags(fset *flag.FlagSet, args []string, getenv func(string) string, stderr io.Writer) (stateListFlags, error) {
	fset.SetOutput(stderr)
	f := stateListFlags{}
	registerRecordsAddrFlag(fset, &f.addr, getenv)
	fset.DurationVar(&f.timeout, "timeout", defaultTimeout, "store request timeout")
	registerDirFlag(fset, &f.dir)
	if err := fset.Parse(args); err != nil {
		return stateListFlags{}, err
	}
	noteAddrUsage(fset, stderr, f.addr, getenv)
	if fset.NArg() != 0 {
		return stateListFlags{}, fmt.Errorf("%s takes no positional arguments", strings.TrimPrefix(fset.Name(), "flow "))
	}
	dir, err := resolveFlagDir(f.dir)
	if err != nil {
		return stateListFlags{}, err
	}
	f.dir = dir
	return f, nil
}

// stateListRecord is one row of `state list`'s output, a store board row.
type stateListRecord struct {
	Name      string `json:"name"`
	State     string `json:"state,omitempty"`
	UpdatedAt string `json:"updatedAt,omitempty"`
	UpdatedBy string `json:"updatedBy,omitempty"`
}

// stateListOutput is the one JSON object `state list` prints to stdout.
type stateListOutput struct {
	Records []stateListRecord `json:"records"`
}

// runStateList implements `flow state list`: every change the store holds
// for the resolved project. A flowd that cannot answer exits 1
// (storeUnreachable).
func runStateList(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	fset := flag.NewFlagSet("flow state list", flag.ContinueOnError)
	f, err := parseStateListFlags(fset, args, getenv, stderr)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		fmt.Fprintf(stderr, "flow: %v\n", err)
		fmt.Fprint(stderr, stateUsage)
		return 2
	}

	projectKey, _, err := fallback.ProjectKey(f.dir)
	if err != nil {
		fmt.Fprintf(stderr, "flow: resolve project key: %v\n", err)
		return 1
	}

	rows, listErr := listStateBoard(ctx, f.addr, f.timeout, projectKey)
	if listErr == nil {
		return writeStateListOutput(stdout, stderr, stateListOutput{Records: toStateListRecords(rows)})
	}

	return storeUnreachable(stderr, listErr)
}

// writeStateListOutput encodes out as one line of JSON to stdout. A
// marshal failure here would mean stateListOutput itself cannot be
// encoded -- not a store or filesystem failure -- so it is reported and
// this exits 1 rather than silently printing nothing and claiming 0.
func writeStateListOutput(stdout, stderr io.Writer, out stateListOutput) int {
	encoded, err := json.Marshal(out)
	if err != nil {
		fmt.Fprintf(stderr, "flow: state list: encode output: %v\n", err)
		return 1
	}
	_, _ = stdout.Write(encoded)
	fmt.Fprintln(stdout)
	return 0
}

// --- state find ---

// stateFindRecord is one record of `state find`'s output: the fields the
// state-record plan resolution (stats/internal/guard/plans/changeplan.go)
// reads -- projectKey and worktrees above all.
type stateFindRecord struct {
	ProjectKey string          `json:"projectKey"`
	Name       string          `json:"name"`
	State      string          `json:"state,omitempty"`
	Worktrees  json.RawMessage `json:"worktrees,omitempty"`
	UpdatedAt  string          `json:"updatedAt,omitempty"`
	UpdatedBy  string          `json:"updatedBy,omitempty"`
}

// stateFindOutput is the one JSON object `state find` prints to stdout.
type stateFindOutput struct {
	Records []stateFindRecord `json:"records"`
}

// parseStateFindFlags mirrors parseStateListFlags but requires exactly one
// positional argument, the change name.
func parseStateFindFlags(fset *flag.FlagSet, args []string, getenv func(string) string, stderr io.Writer) (stateListFlags, string, error) {
	fset.SetOutput(stderr)
	f := stateListFlags{}
	registerRecordsAddrFlag(fset, &f.addr, getenv)
	fset.DurationVar(&f.timeout, "timeout", defaultTimeout, "store request timeout")
	registerDirFlag(fset, &f.dir)
	if err := fset.Parse(args); err != nil {
		return stateListFlags{}, "", err
	}
	noteAddrUsage(fset, stderr, f.addr, getenv)
	if fset.NArg() != 1 {
		return stateListFlags{}, "", fmt.Errorf("state find takes exactly one argument, the change name")
	}
	dir, err := resolveFlagDir(f.dir)
	if err != nil {
		return stateListFlags{}, "", err
	}
	f.dir = dir
	return f, fset.Arg(0), nil
}

// runStateFind implements `flow state find <name>`: every project's record
// for one change name, the cross-project lookup the guards' last-resort
// plan resolution reads. Records are keyed by project and name together,
// so the answer is an array, never one row.
func runStateFind(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	fset := flag.NewFlagSet("flow state find", flag.ContinueOnError)
	f, name, err := parseStateFindFlags(fset, args, getenv, stderr)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		fmt.Fprintf(stderr, "flow: %v\n", err)
		fmt.Fprint(stderr, stateUsage)
		return 2
	}

	records, findErr := findState(ctx, f.addr, f.timeout, name)
	if findErr == nil {
		return writeStateFindOutput(stdout, stderr, stateFindOutput{Records: toStateFindRecords(records)})
	}

	return storeUnreachable(stderr, findErr)
}

// toStateFindRecords unpacks the client's decoded records into the
// command's own output shape -- a one-to-one field copy, kept as its own
// small function so runStateFind's success branch reads as one line (the
// same shape toStateListRecords gives runStateList).
func toStateFindRecords(rows []client.StateChange) []stateFindRecord {
	records := make([]stateFindRecord, len(rows))
	for i, r := range rows {
		records[i] = stateFindRecord{
			ProjectKey: r.ProjectKey,
			Name:       r.Name,
			State:      r.State,
			Worktrees:  r.Worktrees,
			UpdatedAt:  r.UpdatedAt,
			UpdatedBy:  r.UpdatedBy,
		}
	}
	return records
}

// writeStateFindOutput encodes out as one line of JSON to stdout, mirroring
// writeStateListOutput.
func writeStateFindOutput(stdout, stderr io.Writer, out stateFindOutput) int {
	encoded, err := json.Marshal(out)
	if err != nil {
		fmt.Fprintf(stderr, "flow: state find: encode output: %v\n", err)
		return 1
	}
	_, _ = stdout.Write(encoded)
	fmt.Fprintln(stdout)
	return 0
}

// findState calls the store's GET /api/v1/changes/find endpoint under
// addr/timeout, recovering from any panic in the client path and reporting
// it as client.ErrUnavailable -- the same guarantee listStateBoard provides.
func findState(ctx context.Context, addr string, timeout time.Duration, name string) (records []client.StateChange, err error) {
	defer func() {
		if r := recover(); r != nil {
			records, err = nil, fmt.Errorf("%w: recovered panic: %v", client.ErrUnavailable, r)
		}
	}()

	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cl := client.New(addr, &http.Client{Timeout: timeout})
	return cl.FindState(reqCtx, name)
}

// stateResolveOutput is the one JSON object `state resolve` prints to
// stdout: the change-name candidate set a caller resolves a bare name
// against, always an array, never null.
type stateResolveOutput struct {
	Candidates []stateListRecord `json:"candidates"`
}

// runStateResolve implements `flow state resolve`: `state list`'s rows,
// FINISHED dropped (resolveCandidates).
func runStateResolve(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	fset := flag.NewFlagSet("flow state resolve", flag.ContinueOnError)
	f, err := parseStateListFlags(fset, args, getenv, stderr)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		fmt.Fprintf(stderr, "flow: %v\n", err)
		fmt.Fprint(stderr, stateUsage)
		return 2
	}

	projectKey, _, err := fallback.ProjectKey(f.dir)
	if err != nil {
		fmt.Fprintf(stderr, "flow: resolve project key: %v\n", err)
		return 1
	}

	rows, listErr := listStateBoard(ctx, f.addr, f.timeout, projectKey)
	if listErr == nil {
		return writeStateResolveOutput(stdout, stderr, stateResolveOutput{Candidates: resolveCandidates(toStateListRecords(rows))})
	}

	return storeUnreachable(stderr, listErr)
}

// resolveCandidates turns the store's board rows into the change-name
// candidate set: every name once, FINISHED rows dropped.
func resolveCandidates(rows []stateListRecord) (cands []stateListRecord) {
	seen := map[string]bool{}
	for _, r := range rows {
		if r.State != "FINISHED" && !seen[r.Name] {
			seen[r.Name] = true
			cands = append(cands, r)
		}
	}
	return cands
}

// writeStateResolveOutput encodes out as one line of JSON to stdout,
// Candidates normalised to an empty slice so the JSON never carries null.
func writeStateResolveOutput(stdout, stderr io.Writer, out stateResolveOutput) int {
	if out.Candidates == nil {
		out.Candidates = []stateListRecord{}
	}
	encoded, err := json.Marshal(out)
	if err != nil {
		fmt.Fprintf(stderr, "flow: state resolve: encode output: %v\n", err)
		return 1
	}
	_, _ = stdout.Write(encoded)
	fmt.Fprintln(stdout)
	return 0
}

// toStateListRecords converts the store's own row shape into this
// command's output shape -- a one-to-one field copy, kept as its own
// small function so runStateList's success branch reads as one line.
func toStateListRecords(rows []client.StateBoardRow) []stateListRecord {
	records := make([]stateListRecord, len(rows))
	for i, r := range rows {
		records[i] = stateListRecord{Name: r.Name, State: r.State, UpdatedAt: r.UpdatedAt, UpdatedBy: r.UpdatedBy}
	}
	return records
}

// listStateBoard calls the store's GET /api/v1/stats/state-board endpoint
// under addr/timeout, recovering from any panic in the client path and
// reporting it as client.ErrUnavailable -- the same guarantee
// getChange/putChange's own recover provides.
func listStateBoard(ctx context.Context, addr string, timeout time.Duration, projectKey string) (rows []client.StateBoardRow, err error) {
	defer func() {
		if r := recover(); r != nil {
			rows, err = nil, fmt.Errorf("%w: recovered panic: %v", client.ErrUnavailable, r)
		}
	}()

	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cl := client.New(addr, &http.Client{Timeout: timeout})
	return cl.ListStateBoard(reqCtx, projectKey)
}

// isJSONObject reports whether body is valid JSON whose top-level value is
// a JSON object -- true for `{}` and `{"state":"IN_PROGRESS"}`, false for
// `null`, `[]`, `"x"`, `42`, and for anything that is not valid JSON at
// all. `state set` requires this, not merely json.Valid: a bare JSON
// `null` satisfies json.Valid, decodes successfully into a nil
// map[string]json.RawMessage (encoding/json's documented behaviour for
// null into a map -- not a decode error), and previously reached
// withMainCheckoutPath, which then panicked assigning into that nil map.
// Rejecting a non-object body here, before the store call, is what stops
// that record from ever being treated as storable.
func isJSONObject(body []byte) bool {
	var v any
	if err := json.Unmarshal(body, &v); err != nil {
		return false
	}
	_, ok := v.(map[string]any)
	return ok
}

// resolvePrefixCandidate is `state get`'s one retry on an exact-name miss.
// name is a change name in full already the common case, but a caller
// holding only a bare Jira key (change names are always "<key>-<slug>",
// never the bare key) misses every exact lookup by construction -- this is
// the gap kan-574's manual re-sweep hit: a bare "kan-574" read as "no
// state, create a new change" when "kan-574-step-1-..." already existed at
// STARTED. Matching here, once, is cheaper than every caller re-deriving
// the same candidate set by hand.
//
// It lists the resolved project's board (the same call `state resolve`
// makes) and keeps every row whose Name equals name or has the "name-"
// prefix -- FINISHED rows included, deliberately not resolveCandidates'
// filtered set: a caller landing here by way of an exact-name miss needs to
// know a FINISHED change already exists under that key just as much as an
// open one, so it can report "already done" instead of quietly proposing a
// duplicate.
//
// Exactly one match returns its name, ambiguous false, nil candidates --
// the one shape the caller retries getChange against. Zero matches returns
// "", false, nil: the ordinary miss the caller already knows how to report.
// More than one match returns "", true, and the full match list, so the
// caller can print every candidate rather than guess.
//
// A board it cannot list -- store unreachable, timeout, any other failure
// -- returns "", false, nil: this retry only runs against a live board.
// A guessed candidate set could silently resolve a bare key to the wrong change, or
// falsely claim zero matches when the true board holds more than one --
// either is worse than the plain "no state" miss this retry would
// otherwise replace, so a listStateBoard failure here is silent and the
// caller falls back to that miss.
func resolvePrefixCandidate(ctx context.Context, addr string, timeout time.Duration, projectKey, name string) (resolved string, ambiguous bool, candidates []client.StateBoardRow) {
	rows, err := listStateBoard(ctx, addr, timeout, projectKey)
	if err != nil {
		return "", false, nil
	}

	prefix := name + "-"
	var matches []client.StateBoardRow
	for _, r := range rows {
		if r.Name == name || strings.HasPrefix(r.Name, prefix) {
			matches = append(matches, r)
		}
	}

	switch len(matches) {
	case 0:
		return "", false, nil
	case 1:
		return matches[0].Name, false, nil
	default:
		return "", true, matches
	}
}

// getChange calls the store's GET endpoint under addr/timeout, recovering
// from any panic in the client path and reporting it as
// client.ErrUnavailable.
func getChange(ctx context.Context, addr string, timeout time.Duration, projectKey, name string) (body []byte, err error) {
	defer func() {
		if r := recover(); r != nil {
			body, err = nil, fmt.Errorf("%w: recovered panic: %v", client.ErrUnavailable, r)
		}
	}()

	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cl := client.New(addr, &http.Client{Timeout: timeout})
	return cl.GetChange(reqCtx, projectKey, name)
}

// putChange calls the store's PUT endpoint under addr/timeout, injecting
// mainCheckoutPath so the store can bootstrap the project row on its first
// write. Its recover covers two distinct things, both correctly folded
// into the same ErrUnavailable signal: a panic in the client
// path proper (the same guarantee getChange's recover provides), and a
// panic inside withMainCheckoutPath's own body encoding, e.g. a JSON value
// that decodes without error but is not a map -- runStateSet's
// isJSONObject check now rejects that case before putChange is ever
// called, so this recover is a second, cheaper line of defence for that
// specific bug rather than the only one.
func putChange(ctx context.Context, addr string, timeout time.Duration, projectKey, name, mainCheckout string, body []byte) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("%w: recovered panic: %v", client.ErrUnavailable, r)
		}
	}()

	reqBody, err := withMainCheckoutPath(body, mainCheckout)
	if err != nil {
		return fmt.Errorf("%w: %v", client.ErrUnavailable, err)
	}

	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cl := client.New(addr, &http.Client{Timeout: timeout})
	return cl.PutChange(reqCtx, projectKey, name, reqBody)
}

// stampUpdatedAt returns body with its "updatedAt" field set to this
// process's own clock, at full precision, overwriting whatever value the
// body carried. Every other field is left untouched.
//
// The field is CLI-owned (skills/flow-contracts/core.md): a
// caller supplies it or not, and either way this value is the one that
// reaches the store.
// That single ownership is the whole fix for KAN-284. The store orders a
// same-state write by this instant, and it was being fed two clocks at
// two precisions -- a skill's `date -u +%Y-%m-%dT%H:%M:%SZ`, truncated to
// the second, against a stage mark's synthetic bootstrap at nanosecond
// precision. A truncated instant compares as earlier than any sub-second
// instant inside the same second, so a write that followed a bootstrap in
// the same second was refused as moving state backwards -- which blocks a
// fix run, whose writes never move the state by design. With one writer
// at one precision the store's strict `>` is satisfied by every live
// write, so the monotonic rule needs no change.
//
// body is expected to already be a JSON object -- runStateSet's
// isJSONObject check enforces that before this is ever called. The nil
// check below is the same second, cheap guard withMainCheckoutPath
// carries, and matters slightly more here: this call site sits outside
// putChange's recover, so a nil-map assignment would take the process
// down.
func stampUpdatedAt(body []byte) ([]byte, error) {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, fmt.Errorf("decode state as a JSON object: %w", err)
	}
	if raw == nil {
		raw = map[string]json.RawMessage{}
	}
	stamped, err := json.Marshal(formatUpdatedAt(time.Now()))
	if err != nil {
		return nil, fmt.Errorf("encode updatedAt: %w", err)
	}
	raw["updatedAt"] = stamped
	out, err := json.Marshal(raw)
	if err != nil {
		return nil, fmt.Errorf("encode stamped state: %w", err)
	}
	return out, nil
}

// formatUpdatedAt renders at as the "updatedAt" field's wire value: UTC,
// at full precision. It is stampUpdatedAt's format step, named separately
// so the format can be asserted against a fixed instant instead of
// against whatever the clock happens to read
// (TestStateSetStampIsFinerThanSecondPrecision).
//
// time.RFC3339Nano is the format toDTO already emits the field in, so the
// value a `state get` prints and the value a `state set` sends are the
// same shape. Narrowing it to time.RFC3339 would truncate to the second
// and reintroduce the collision described on stampUpdatedAt.
func formatUpdatedAt(at time.Time) string {
	return at.UTC().Format(time.RFC3339Nano)
}

// mergeBasePattern is the only shape a recorded merge base may take: a
// 40-character lowercase hexadecimal sha, exactly as git prints one.
// Uppercase is excluded deliberately rather than folded -- every producer
// in the pipeline is `git merge-base`, which emits lowercase, so an
// uppercase value is a hand-edit and worth reporting as one.
var mergeBasePattern = regexp.MustCompile(`^[0-9a-f]{40}$`)

// validateWorktreeMergeBases reports the first `worktrees` value that is
// neither JSON null nor a sha, naming the worktree path it was recorded
// against and the value itself. `null` is legal and means *no merge base
// recorded* (skills/flow-contracts/core.md), which is what a
// worktree registered before its base is known carries.
//
// Its caller in runStateSet exits 2 before anything is written: a
// malformed merge base is a caller mistake that would otherwise surface
// only when flow-guard check-finish-preflight refuses at the finish gate
// (KAN-265).
//
// The paths are sorted so that a body carrying several bad values names
// the same one on every run. Decoding into *string is what separates a
// JSON null (nil) from the empty string (non-nil, empty), which are
// different answers: the first is legal, the second is not.
func validateWorktreeMergeBases(body []byte) error {
	var raw struct {
		Worktrees map[string]*string `json:"worktrees"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return fmt.Errorf("decode worktrees: %w", err)
	}
	paths := make([]string, 0, len(raw.Worktrees))
	for path := range raw.Worktrees {
		paths = append(paths, path)
	}
	slices.Sort(paths)
	for _, path := range paths {
		mergeBase := raw.Worktrees[path]
		if mergeBase == nil {
			continue
		}
		if !mergeBasePattern.MatchString(*mergeBase) {
			return fmt.Errorf("worktree %s: merge base %q is neither null nor a 40-character lowercase hex sha", path, *mergeBase)
		}
	}
	return nil
}

// withMainCheckoutPath returns body with a "mainCheckoutPath" field added,
// leaving every field body already carries untouched. This field is
// transport-only: it is never part of the on-disk state file's shape (see
// skills/flow-contracts/core.md), which is exactly why it is
// injected into the wire request here rather than being something the
// caller of `state set` has to know to include.
//
// body is expected to already be a JSON object -- runStateSet's
// isJSONObject check enforces that before this is ever called. The nil
// check below is a second, cheap guard rather than the enforcement point:
// encoding/json decodes a JSON `null` into a nil map with no error (this
// is documented encoding/json behaviour, not a bug in the decode), and
// without the guard, assigning into that nil map on the next line would
// panic -- which putChange's recover would still catch, but silently
// writing the literal bytes `null` to disk as if it were a real record is
// the actual defect isJSONObject exists to prevent at the boundary.
func withMainCheckoutPath(body []byte, mainCheckout string) ([]byte, error) {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, fmt.Errorf("decode state as a JSON object: %w", err)
	}
	if raw == nil {
		raw = map[string]json.RawMessage{}
	}
	encodedPath, err := json.Marshal(mainCheckout)
	if err != nil {
		return nil, fmt.Errorf("encode main checkout path: %w", err)
	}
	raw["mainCheckoutPath"] = encodedPath
	out, err := json.Marshal(raw)
	if err != nil {
		return nil, fmt.Errorf("encode request body: %w", err)
	}
	return out, nil
}

// runStateDir implements `flow state dir`. It prints the resolved
// project's state directory -- fallback.StateRoot joined with the project
// key fallback.ProjectKey derives from -C dir (default: cwd) -- as one
// line to stdout, and contacts no store: the whole point of the command
// is to be the one resolvable place for a path every caller would
// otherwise guess (skills/flow-contracts/core.md). A flag or
// argument problem is a usage error, exit 2 -- the working-directory
// resolution included, the same course the sibling verbs' parsers take
// for the same failure -- while a resolution failure of the -C target
// itself (not a git repository, git missing) is one `flow:` line on
// stderr and exit 1, the same course runStateResolve takes for its own
// ProjectKey call -- an unresolvable directory never prints a path that
// only looks resolved.
func runStateDir(args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	fset := flag.NewFlagSet("flow state dir", flag.ContinueOnError)
	fset.SetOutput(stderr)
	var dir string
	registerDirFlag(fset, &dir)
	if err := fset.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		fmt.Fprintf(stderr, "flow: %v\n", err)
		fmt.Fprint(stderr, stateUsage)
		return 2
	}
	if fset.NArg() != 0 {
		fmt.Fprintf(stderr, "flow: state dir takes no positional arguments\n")
		fmt.Fprint(stderr, stateUsage)
		return 2
	}
	where, err := resolveFlagDir(dir)
	if err != nil {
		fmt.Fprintf(stderr, "flow: %v\n", err)
		fmt.Fprint(stderr, stateUsage)
		return 2
	}
	projectKey, _, err := fallback.ProjectKey(where)
	if err != nil {
		fmt.Fprintf(stderr, "flow: resolve project key: %v\n", err)
		return 1
	}
	fmt.Fprintln(stdout, filepath.Join(fallback.StateRoot(getenv), projectKey))
	return 0
}
