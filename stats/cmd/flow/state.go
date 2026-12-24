package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/tweety53/agents/stats/internal/client"
	"github.com/tweety53/agents/stats/internal/config"
	"github.com/tweety53/agents/stats/internal/stages"
)

// defaultAddr is flowd's default bind address (config.DefaultHost and DefaultPort), repeated so the CLI
// does not depend on internal/config.
const defaultAddr = "http://127.0.0.1:4173"

// resolveDefaultAddr returns FLOW_ADDR when non-empty, else defaultAddr. An explicit -addr still wins.
func resolveDefaultAddr(getenv func(string) string) string {
	if v := getenv("FLOW_ADDR"); v != "" {
		return v
	}
	return defaultAddr
}

// resolveRecordsAddr is the record family's -addr default: FLOW_RECORDS_ADDR, then FLOW_ADDR, then
// defaultAddr, empty meaning unset. The separate variable lets the run record stay in the persistent
// store while FLOW_ADDR points at a second daemon.
func resolveRecordsAddr(getenv func(string) string) string {
	if v := getenv("FLOW_RECORDS_ADDR"); v != "" {
		return v
	}
	return resolveDefaultAddr(getenv)
}

// noteAddrUsage prints one stderr line naming the environment variable that decided the address
// (FLOW_RECORDS_ADDR checked first), silent for an explicit -addr. A stale export would otherwise
// silently redirect later writes. Call it after fset.Parse, once per command.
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

// storeUnreachable reports a flowd that could not answer: one line naming the cause and start command,
// exit 1, nothing queued. Only a refused connection proves nothing reached flowd; after a timeout or 5xx
// the write may have committed, so the line says to read it back first.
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
       flow state dir     [-C dir]

state get resolves <name> as an exact change name first; when the store holds no
change under that exact name, it retries against the resolved project's
changes (FINISHED included) for exactly one change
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
state list prints the resolved project's open (non-FINISHED) changes
as {"records":[...]}; state get <name> finds a FINISHED one.
state dir prints the resolved project's state directory as one line --
the same project key state get/state set resolve (-C dir, default: cwd),
with no store contact anywhere on the path. It is the one resolvable
place for that path: a caller passes what it prints to guards and
scripts rather than deriving the location by hand.

Every verb but dir is one HTTP request to flowd: a flowd that cannot be
reached exits 1 with one loud line, and nothing is written anywhere else.
`

func runState(ctx context.Context, deps cmdDeps, args []string, getenv func(string) string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, stateUsage)
		return 2
	}

	switch args[0] {
	case "get":
		return runStateGet(ctx, deps, args[1:], getenv, stdout, stderr)
	case "set":
		return runStateSet(ctx, deps, args[1:], getenv, stdin, stdout, stderr)
	case "add-worktree":
		return runStateAddWorktree(ctx, deps, args[1:], getenv, stderr)
	case "list":
		return runStateList(ctx, deps, args[1:], getenv, stdout, stderr)
	case "find":
		return runStateFind(ctx, deps, args[1:], getenv, stdout, stderr)
	case "dir":
		return runStateDir(deps, args[1:], getenv, stdout, stderr)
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

func parseStateFlags(deps cmdDeps, fset *flag.FlagSet, args []string, getenv func(string) string, stderr io.Writer) (stateFlags, error) {
	return parseStateFlagsN(deps, fset, args, getenv, stderr, 1, "expected exactly one argument, the change name")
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
func parseStateFlagsN(deps cmdDeps, fset *flag.FlagSet, args []string, getenv func(string) string, stderr io.Writer, n int, wrong string) (stateFlags, error) {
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
	dir, err := deps.workDir(f.dir)
	if err != nil {
		return stateFlags{}, err
	}
	f.dir = dir
	return f, nil
}

// markSyntheticIfNeeded adds `"synthetic": true` when body's "updatedBy" is
// stages.SyntheticChangeUpdatedBy, so callers test a field rather than compare strings. Otherwise, decode
// failure included, body passes through byte for byte.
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

// runStateGet implements `flow state get <name>`, printing the store's record; an unreachable flowd
// exits 1. An exact-name miss is first retried through resolvePrefixCandidate.
func runStateGet(ctx context.Context, deps cmdDeps, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	fset := flag.NewFlagSet("flow state get", flag.ContinueOnError)
	f, err := parseStateFlags(deps, fset, args, getenv, stderr)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		fmt.Fprintf(stderr, "flow: %v\n", err)
		fmt.Fprint(stderr, stateUsage)
		return 2
	}

	projectKey, _, err := deps.projectKey(f.dir)
	if err != nil {
		fmt.Fprintf(stderr, "flow: resolve project key: %v\n", err)
		return 1
	}

	body, getErr := getChange(ctx, deps, f.addr, f.timeout, projectKey, f.name)
	switch {
	case getErr == nil:
		_, _ = stdout.Write(markSyntheticIfNeeded(body))
		return 0
	case errors.Is(getErr, client.ErrNotFound):
		resolved, ambiguous, candidates := resolvePrefixCandidate(ctx, deps, f.addr, f.timeout, projectKey, f.name)
		if len(resolved) > 0 {
			if retryBody, retryErr := getChange(ctx, deps, f.addr, f.timeout, projectKey, resolved); retryErr == nil {
				_, _ = stdout.Write(markSyntheticIfNeeded(retryBody))
				return 0
			}
			// The candidate the store just named is gone by the time this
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
func runStateSet(ctx context.Context, deps cmdDeps, args []string, getenv func(string) string, stdin io.Reader, _, stderr io.Writer) int {
	fset := flag.NewFlagSet("flow state set", flag.ContinueOnError)
	f, err := parseStateFlags(deps, fset, args, getenv, stderr)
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
	return writeState(ctx, deps, f, body, stderr, getenv)
}

// writeState is state set's write tail, shared with state add-worktree:
// stamp, validate, put.
func writeState(ctx context.Context, deps cmdDeps, f stateFlags, body []byte, stderr io.Writer, getenv func(string) string) int {
	// Stamp before anything reads body, so the one clock read is what
	// reaches the store.
	body, err := stampUpdatedAt(body)
	if err != nil {
		fmt.Fprintf(stderr, "flow: stamp updatedAt: %v\n", err)
		return 1
	}

	// Merge bases are validated before anything is written.
	if err := validateWorktreeMergeBases(body); err != nil {
		fmt.Fprintf(stderr, "flow: %v\n", err)
		return 2
	}

	projectKey, mainCheckout, err := deps.projectKey(f.dir)
	if err != nil {
		fmt.Fprintf(stderr, "flow: resolve project key: %v\n", err)
		return 1
	}

	putErr := putChange(ctx, deps, f.addr, f.timeout, projectKey, f.name, mainCheckout, body)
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

// runStateAddWorktree implements `flow state add-worktree <name> <abs-path> <merge-base>`: it sets
// worktrees[<abs-path>] over the raw JSON, keeping every other field. Arguments are validated before any
// read, and a missing or synthetic-only record is refused before any write.
func runStateAddWorktree(ctx context.Context, deps cmdDeps, args []string, getenv func(string) string, stderr io.Writer) int {
	fset := flag.NewFlagSet("flow state add-worktree", flag.ContinueOnError)
	f, err := parseStateFlagsN(deps, fset, args, getenv, stderr, 3,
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

	projectKey, _, err := deps.projectKey(f.dir)
	if err != nil {
		fmt.Fprintf(stderr, "flow: resolve project key: %v\n", err)
		return 1
	}
	body, getErr := getChange(ctx, deps, f.addr, f.timeout, projectKey, f.name)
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
	return writeState(ctx, deps, f, merged, stderr, getenv)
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

func parseStateListFlags(deps cmdDeps, fset *flag.FlagSet, args []string, getenv func(string) string, stderr io.Writer) (stateListFlags, error) {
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
	dir, err := deps.workDir(f.dir)
	if err != nil {
		return stateListFlags{}, err
	}
	f.dir = dir
	return f, nil
}

// stateListRecord is one row of `state list`'s output, a store change head.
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

// runStateList implements `flow state list`: the resolved project's open
// (non-FINISHED) changes -- no caller enumerates finished history, and
// `state get` resolves a FINISHED one by name. A flowd that cannot answer exits 1
// (storeUnreachable).
func runStateList(ctx context.Context, deps cmdDeps, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	fset := flag.NewFlagSet("flow state list", flag.ContinueOnError)
	f, err := parseStateListFlags(deps, fset, args, getenv, stderr)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		fmt.Fprintf(stderr, "flow: %v\n", err)
		fmt.Fprint(stderr, stateUsage)
		return 2
	}

	projectKey, _, err := deps.projectKey(f.dir)
	if err != nil {
		fmt.Fprintf(stderr, "flow: resolve project key: %v\n", err)
		return 1
	}

	rows, listErr := listChangeHeads(ctx, deps, f.addr, f.timeout, projectKey, "")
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

// stateFindRecord is one record of `state find`'s output: the fields that
// say which project holds the change, its state and its worktrees.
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
func parseStateFindFlags(deps cmdDeps, fset *flag.FlagSet, args []string, getenv func(string) string, stderr io.Writer) (stateListFlags, string, error) {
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
	dir, err := deps.workDir(f.dir)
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
func runStateFind(ctx context.Context, deps cmdDeps, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	fset := flag.NewFlagSet("flow state find", flag.ContinueOnError)
	f, name, err := parseStateFindFlags(deps, fset, args, getenv, stderr)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		fmt.Fprintf(stderr, "flow: %v\n", err)
		fmt.Fprint(stderr, stateUsage)
		return 2
	}

	records, findErr := findState(ctx, deps, f.addr, f.timeout, name)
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
// it as client.ErrUnavailable -- the same guarantee listChangeHeads provides.
func findState(ctx context.Context, deps cmdDeps, addr string, timeout time.Duration, name string) (records []client.StateChange, err error) {
	defer func() {
		if r := recover(); r != nil {
			records, err = nil, fmt.Errorf("%w: recovered panic: %v", client.ErrUnavailable, r)
		}
	}()

	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cl := deps.client(addr, timeout)
	return cl.FindState(reqCtx, name)
}

// toStateListRecords converts the store's own row shape into this
// command's output shape -- a one-to-one field copy, kept as its own
// small function so runStateList's success branch reads as one line.
func toStateListRecords(rows []client.ChangeHead) []stateListRecord {
	records := make([]stateListRecord, len(rows))
	for i, r := range rows {
		records[i] = stateListRecord{Name: r.Name, State: r.State, UpdatedAt: r.UpdatedAt, UpdatedBy: r.UpdatedBy}
	}
	return records
}

// listChangeHeads calls the store's GET /api/v1/changes/heads endpoint
// under addr/timeout -- projectKey's open changes with prefix "", else every
// change named prefix or "<prefix>-..." -- recovering from any panic in the
// client path and reporting it as client.ErrUnavailable -- the same
// guarantee getChange/putChange's own recover provides.
func listChangeHeads(ctx context.Context, deps cmdDeps, addr string, timeout time.Duration, projectKey, prefix string) (rows []client.ChangeHead, err error) {
	defer func() {
		if r := recover(); r != nil {
			rows, err = nil, fmt.Errorf("%w: recovered panic: %v", client.ErrUnavailable, r)
		}
	}()

	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cl := deps.client(addr, timeout)
	if prefix == "" {
		return cl.ListOpenChanges(reqCtx, projectKey)
	}
	return cl.ListChangesByPrefix(reqCtx, projectKey, prefix)
}

// isJSONObject reports whether body is a JSON object. `state set` needs more than json.Valid: `null`
// decodes into a nil map, and assigning into it panics.
func isJSONObject(body []byte) bool {
	var v any
	if err := json.Unmarshal(body, &v); err != nil {
		return false
	}
	_, ok := v.(map[string]any)
	return ok
}

// resolvePrefixCandidate is `state get`'s one retry on an exact-name miss, for a caller holding a bare
// Jira key: it lists the project's changes equal to name or prefixed "name-", FINISHED ones included.
// One match returns its name; none returns "", false, nil; several return "", true and the full list.
// A store it cannot ask returns the plain miss, never a guessed candidate set.
func resolvePrefixCandidate(ctx context.Context, deps cmdDeps, addr string, timeout time.Duration, projectKey, name string) (resolved string, ambiguous bool, candidates []client.ChangeHead) {
	rows, err := listChangeHeads(ctx, deps, addr, timeout, projectKey, name)
	if err != nil {
		return "", false, nil
	}

	prefix := name + "-"
	var matches []client.ChangeHead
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
func getChange(ctx context.Context, deps cmdDeps, addr string, timeout time.Duration, projectKey, name string) (body []byte, err error) {
	defer func() {
		if r := recover(); r != nil {
			body, err = nil, fmt.Errorf("%w: recovered panic: %v", client.ErrUnavailable, r)
		}
	}()

	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cl := deps.client(addr, timeout)
	return cl.GetChange(reqCtx, projectKey, name)
}

// putChange calls the store's PUT endpoint under addr/timeout, injecting mainCheckoutPath so the first
// write bootstraps the project row. It recovers panics in the client path and in the body encoding as
// ErrUnavailable.
func putChange(ctx context.Context, deps cmdDeps, addr string, timeout time.Duration, projectKey, name, mainCheckout string, body []byte) (err error) {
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

	cl := deps.client(addr, timeout)
	return cl.PutChange(reqCtx, projectKey, name, reqBody)
}

// stampUpdatedAt returns body with "updatedAt" set to this process's clock at full precision, overwriting
// the caller's. The field is CLI-owned: the store orders same-state writes by strict `>`, and a
// second-truncated instant compares earlier than a sub-second one, refusing a later write.
// body must be a JSON object; the nil check matters as this call sits outside putChange's recover.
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

// formatUpdatedAt renders "updatedAt": UTC at full precision (time.RFC3339Nano, as toDTO emits).
// Truncating to seconds would break the store's ordering of same-state writes.
func formatUpdatedAt(at time.Time) string {
	return at.UTC().Format(time.RFC3339Nano)
}

// mergeBasePattern is the only shape a recorded merge base may take: a
// 40-character lowercase hexadecimal sha, exactly as git prints one.
// Uppercase is excluded deliberately rather than folded -- every producer
// in the pipeline is `git merge-base`, which emits lowercase, so an
// uppercase value is a hand-edit and worth reporting as one.
var mergeBasePattern = regexp.MustCompile(`^[0-9a-f]{40}$`)

// validateWorktreeMergeBases reports the first `worktrees` value that is neither null (no merge base
// recorded) nor a sha, so runStateSet exits 2 before writing; it would otherwise surface only at
// integrate-change prepare. Paths are sorted so the same one is named every run; *string separates
// null from "".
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

// withMainCheckoutPath adds the transport-only "mainCheckoutPath" field, never part of the change record,
// leaving the rest untouched. body is already a JSON object; the nil check guards a `null` body, which
// decodes into a nil map.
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

// runStateDir implements `flow state dir`: it prints config.StateRoot joined with the project key of -C
// dir (default cwd) and contacts no store. A flag or argument problem exits 2; a -C target that cannot be
// resolved (not a git repository, git missing) prints one `flow:` line and exits 1, never a path.
func runStateDir(deps cmdDeps, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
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
	where, err := deps.workDir(dir)
	if err != nil {
		fmt.Fprintf(stderr, "flow: %v\n", err)
		fmt.Fprint(stderr, stateUsage)
		return 2
	}
	projectKey, _, err := deps.projectKey(where)
	if err != nil {
		fmt.Fprintf(stderr, "flow: resolve project key: %v\n", err)
		return 1
	}
	fmt.Fprintln(stdout, filepath.Join(config.StateRoot(getenv), projectKey))
	return 0
}
