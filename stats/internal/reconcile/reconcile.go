// Package reconcile replays the CLI's write-ahead journal
// (internal/fallback) into the store (internal/store): at daemon startup,
// on every healthy ping of Watch's ticker, and on demand via
// `flow journal flush`. It consumes task 5's journal format and task 2's
// change repository directly -- it does not go through internal/api's HTTP
// surface -- but decodes a journal entry's Body with the exact same
// api.DecodeChangeBody the PUT handler uses, so a body the live API would
// accept is exactly a body replay accepts. Task 8's stage-mark journal
// (a sibling "*.journal.stage" file per change, deliberately not mixed
// into the same "*.journal" stream -- see cmd/flow/stage.go's
// stageJournalPath doc comment) is replayed the same way, through
// api.ApplyBeginStageMark/ApplyEndStageMark rather than a second
// implementation of what a mark does. A third sibling file, the run-record
// journal ("*.journal.record", cmd/flow/record.go's recordJournalPath),
// is walked by the same loop and decoded by a third decoder -- see
// replayRecordFile.
//
// Nothing here reconstructs the monotonic-write rule: internal/store's
// PutChange already refuses a write that would move a record backwards, in
// either the pipeline-state dimension or, at the same state, the
// UpdatedAt dimension (store.PutChange's own doc comment). Replay's job is
// narrower -- feed every pending entry to that guard, in file order, and
// retire each one once the store has reached a *definitive* outcome for it:
// accepted, or refused for a reason that will not change on retry
// (api.IsDefinitiveChangeOutcome), which folds together a genuinely
// superseded write and a benign duplicate retry (see
// internal/api/changes.go's put doc comment for why reconciliation must not
// need to tell those two apart) alongside a refusal whose cause lives in
// the entry's own content -- an invalid state, an unresolvable project
// bootstrap -- and a body that fails to decode at all. A stage-mark entry's
// equivalent guard is api.IsDefinitiveMarkOutcome -- see its own doc
// comment for what counts as definitive for a mark, and
// isDefinitiveRecordOutcome for what counts as definitive for a record
// write.
package reconcile

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/tweety53/agents/stats/internal/api"
	"github.com/tweety53/agents/stats/internal/client"
	"github.com/tweety53/agents/stats/internal/fallback"
	"github.com/tweety53/agents/stats/internal/records"
	"github.com/tweety53/agents/stats/internal/store"
)

// ChangeStore is the store dependency Reconciler needs for the state
// journal: exactly the one method it calls, defined here at the consumer
// per go-interface-design's "define interfaces at the consumer" -- a fake
// satisfying it needs no database.
type ChangeStore interface {
	PutChange(ctx context.Context, c store.Change) error
}

// var _ ChangeStore = (*store.Store)(nil) verifies at compile time that the
// real store satisfies the interface this package actually depends on.
var _ ChangeStore = (*store.Store)(nil)

// This package declares no record-store interface of its own. It used to:
// exactly the three write methods a journalled record entry can replay
// into, narrower than api.RecordStore because replay never reads a record
// back. That is still true, and it is now api.RecordWriter's job to say so
// -- once applyRecordEntry started going through api.ApplyDispatchRecord
// and friends (so that replay and the live route cannot validate a record
// differently), those functions had to take *some* interface, and a second
// declaration of the identical method set here would be the drift that
// reuse exists to prevent. Reconciler takes api.RecordWriter, exactly as it
// already takes api.StageStore rather than restating that one.

// stageJournalSuffix is appended to a change's ordinary journal path by
// cmd/flow/stage.go's stageJournalPath -- this package's own copy of
// that literal, for the same reason internal/client keeps its own literal
// copy of the daemon header rather than importing across the CLI/daemon
// boundary: cmd/flow is a main package and cannot be imported, so the
// two sides are allowed to agree on a string constant without sharing a
// package. stageJournalSuffix_test.go (or the reconcile package's own
// tests) pins that the two literals agree.
const stageJournalSuffix = ".stage"

// recordJournalSuffix is appended to a change's ordinary journal path by
// cmd/flow/record.go's recordJournalPath, and is this package's own copy
// of that literal for exactly the reason stageJournalSuffix is one: the
// CLI is a main package, so the two sides agree on a string constant
// rather than sharing a package.
const recordJournalSuffix = ".record"

// Result totals one Run's outcome across every journal file it visited --
// the state journal ("*.journal"), the stage-mark journal
// ("*.journal.stage") and the run-record journal ("*.journal.record").
type Result struct {
	// Journals is how many journal files (of any kind) Run found under
	// its root, whether or not any of them had pending entries.
	Journals int
	// Applied is how many entries the store accepted -- a state write, a
	// stage mark ApplyBeginStageMark/ApplyEndStageMark recorded
	// successfully, or a record write the store took.
	Applied int
	// Refused is how many entries reached a definitive-but-not-accepted
	// outcome (api.IsDefinitiveChangeOutcome for a state entry,
	// api.IsDefinitiveMarkOutcome for a stage mark,
	// isDefinitiveRecordOutcome for a record write) -- a stale or
	// duplicate state entry, an invalid state or unresolvable project
	// bootstrap, a body that fails to decode at all, an undocumented stage
	// name, an end mark with no open run left to close, or a record write
	// naming a change or a finding the store does not hold -- retired
	// exactly as an accepted one is (see the package doc comment).
	Refused int
	// SetAside is how many record entries no replay can ever apply -- a
	// dispatch end naming no row, or one a later end superseded -- moved
	// byte for byte to the journal's setAsideSuffix sibling, kept on disk
	// for a human, so they stop blocking the entries behind them.
	SetAside int
}

// setAsideSuffix names the sibling file a journal's set-aside entries are
// appended to. No journal suffix Run walks matches it, so an entry set
// aside is never replayed again.
const setAsideSuffix = ".setaside"

// Reconciler replays every journal file under Root into Store.
type Reconciler struct {
	store       ChangeStore
	stageStore  api.StageStore
	recordStore api.RecordStore
	root        string
	logger      *slog.Logger

	// AgentEnd answers an agent's last transcript write, so a journalled
	// dispatch end replays at that instant as the live handler would
	// (api.ApplyDispatchEndAt); nil means no agent-end lookup.
	AgentEnd func(agentID string) (time.Time, bool)

	// mu serializes Run: a startup replay and a Watch-triggered replay
	// can fire at (or near) the same instant, and retirePrefix's
	// read-current/write-temp/rename sequence is not itself safe against a
	// second, concurrent instance of that same sequence racing it on the
	// same journal file. Run's own doc comment explains what a second,
	// blocked caller observes.
	mu sync.Mutex

	// stuck maps a journal path to the error text last warned for its
	// unresolved entry, so a Watch tick re-hitting the same stall does not
	// re-log it (kan-1040); guarded by mu.
	stuck map[string]string
}

// New builds a Reconciler that replays journal files found under root
// (typically fallback.StateRoot(os.Getenv)) into cs (state), ss (stage marks) and
// rs (run records). logger may be nil, in which case log output specific
// to reconciliation (a partial trailing journal line, an unresolvable
// stage mark, for instance) is simply not emitted -- Run and Watch still
// work.
//
// Every store is required rather than optional: a nil one would make a
// whole journal kind silently unreplayed, which is the failure the record
// journal exists to prevent, not one it can afford to reintroduce.
func New(cs ChangeStore, ss api.StageStore, rs api.RecordStore, root string, logger *slog.Logger) *Reconciler {
	return &Reconciler{store: cs, stageStore: ss, recordStore: rs, root: root, logger: logger}
}

// Run walks r.root for every "*.journal" file, replaying each one's
// pending entries into the store in file order and retiring the ones it
// resolves. It returns once every journal file has been visited -- Run
// does not loop or retry on its own; a caller that wants a replay on every
// healthy store ping wires that trigger itself (see Watch) and calls Run
// again.
//
// Concurrent Run calls are serialized by r.mu: only one physically walks
// and rewrites journal files at a time. The second caller's Run blocks
// until the first returns, then itself walks and replays whatever the
// first left behind -- nothing, if the first cleared every journal, or the
// remainder, if the first stopped partway (a transport failure, ctx
// cancellation) or a concurrent CLI append landed after the first's read.
// Nothing is applied twice by this: PutChange's own monotonic guard
// refuses a second application of an entry already accepted, and that
// refusal retires the entry exactly as the first, accepting call did.
//
// A journal directory that does not exist yet -- no CLI invocation has
// ever taken the fallback path -- is not an error: Run reports a zero
// Result.
func (r *Reconciler) Run(ctx context.Context) (Result, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	var result Result

	walkErr := filepath.WalkDir(r.root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if path == r.root && errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		if d.IsDir() {
			return nil
		}

		// A suffixed journal ("*.journal.stage", "*.journal.record") is
		// recognised first -- neither matches the plain "*.journal" suffix
		// below, which is exactly why cmd/flow's stageJournalPath and
		// recordJournalPath chose that shape: the three entry kinds are
		// walked by this one loop, but never fed to the same decoder. See
		// the package doc comment.
		switch {
		case strings.HasSuffix(path, ".journal"+recordJournalSuffix):
			result.Journals++
			applied, refused, setAside, rerr := r.replayRecordFile(ctx, path)
			result.Applied += applied
			result.Refused += refused
			result.SetAside += setAside
			return rerr
		case strings.HasSuffix(path, ".journal"+stageJournalSuffix):
			result.Journals++
			applied, refused, _, rerr := r.replayStageFile(ctx, path)
			result.Applied += applied
			result.Refused += refused
			return rerr
		case strings.HasSuffix(path, ".journal"):
			result.Journals++
			applied, refused, _, rerr := r.replayFile(ctx, path)
			result.Applied += applied
			result.Refused += refused
			return rerr
		default:
			return nil
		}
	})
	if walkErr != nil {
		if errors.Is(walkErr, fs.ErrNotExist) {
			return result, nil
		}
		return result, fmt.Errorf("reconcile: %w", walkErr)
	}
	return result, nil
}

// Watch runs until ctx is done, pinging the store every interval via ping
// and calling Run -- reporting its outcome through onResult, which may be
// nil -- on every tick whose ping succeeds. That covers design.md's
// "regains a database connection" (`Reconciler.Run` alone only covers the
// "at startup" half; a caller wires Watch for the "on reconnect" half) and
// also a mark the CLI journalled while the database stayed up -- a brief
// HTTP-level outage, a request timeout -- which no failing ping ever
// precedes (KAN-827). Run retires entries idempotently and an empty journal
// costs one directory walk, so a replay per healthy tick is cheap.
func (r *Reconciler) Watch(ctx context.Context, ping func(context.Context) error, interval time.Duration, onResult func(Result, error)) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			pingCtx, cancel := context.WithTimeout(ctx, interval)
			err := ping(pingCtx)
			cancel()
			if err != nil {
				continue
			}
			result, runErr := r.Run(ctx)
			if onResult != nil {
				onResult(result, runErr)
			}
		}
	}
}

// parsedEntry is one journal line already split out of a *.journal file's
// bytes, together with the byte offset (exclusive) where its line --
// including its trailing newline -- ends. That offset is what replayFile
// accumulates into retirePrefix's consumed argument: retiring is always
// "everything up to and including the last line replayFile resolved",
// never a count of entries, so a blank line (lineEnd set, IsBlank true)
// advances it exactly like a real entry.
type parsedEntry struct {
	fallback.Entry
	lineEnd int
	isBlank bool
}

// splitCompleteLines splits raw into the leading span that ends in a
// complete, newline-terminated line ("complete") and whatever trails the
// last newline ("tail"). Only complete is ever parsed as entries.
//
// This matters because fallback.AppendJournalEntry writes one entry's JSON
// and its trailing newline in a single f.Write call (see its own doc
// comment on O_APPEND's atomicity guarantee) -- so on a healthy write,
// every line in the file is either wholly present, newline included, or
// not there at all. The one way a byte range after the last newline can be
// non-empty is a process that died mid-write, after the kernel had
// accepted some but not all of that single Write call's bytes: a real, if
// narrow, failure mode (a crash or a kill -9 mid-syscall), not merely a
// theoretical one, and worth naming rather than assuming away. Treating
// that trailing span as data to parse would either fail to decode (most
// likely, since it is a JSON fragment) or -- worse -- succeed by
// coincidence and be replayed as if it were a real entry. Leaving it alone
// is the safe response either way: it is never counted as consumed, so
// retirePrefix never removes it, and it stays exactly where it is for a
// human to inspect. It cannot ever complete itself into a valid line on a
// later Run, because AppendJournalEntry never resumes a partial write --
// every call starts a fresh line -- so a genuine partial tail is a
// standing (logged) anomaly, not a transient one this package attempts to
// repair.
func splitCompleteLines(raw []byte) (complete, tail []byte) {
	idx := bytes.LastIndexByte(raw, '\n')
	if idx < 0 {
		return nil, raw
	}
	return raw[:idx+1], raw[idx+1:]
}

// parseCompleteEntries decodes every complete line in complete (as
// splitCompleteLines defines "complete") into a parsedEntry, in file
// order. A blank line (whitespace only) decodes to a zero-value Entry with
// isBlank set, rather than being skipped outright, so its byte span is
// still accounted for in the running offset replayFile uses to retire.
//
// If a complete line fails to decode as JSON, parseCompleteEntries stops
// and returns the entries parsed so far alongside an error: a malformed
// *complete* line (newline-terminated, so not the partial-write case
// splitCompleteLines already isolated) means the journal itself is
// corrupt, not that this specific entry is skippable. Stopping rather than
// skipping past it keeps whatever comes after untouched in the journal
// instead of silently discarding potentially-recoverable content.
func parseCompleteEntries(complete []byte) ([]parsedEntry, error) {
	var out []parsedEntry
	start := 0
	for start < len(complete) {
		idx := bytes.IndexByte(complete[start:], '\n')
		if idx < 0 {
			// complete is defined to end in '\n' by splitCompleteLines, so
			// this is unreachable on any input this function is actually
			// called with. Guarded anyway rather than looping forever.
			break
		}
		end := start + idx + 1
		line := bytes.TrimSpace(complete[start : start+idx])
		if len(line) == 0 {
			out = append(out, parsedEntry{lineEnd: end, isBlank: true})
			start = end
			continue
		}

		var e fallback.Entry
		if err := json.Unmarshal(line, &e); err != nil {
			return out, fmt.Errorf("decode journal line at offset %d: %w", start, err)
		}
		out = append(out, parsedEntry{Entry: e, lineEnd: end})
		start = end
	}
	return out, nil
}

// errChangeEntryDecodeFailed wraps a DecodeChangeBody failure so that
// replayJournalFile's generic classifier can recognise it and treat it as
// definitive -- unconditionally, never delegated to
// IsDefinitiveChangeOutcome -- exactly as replayFile always has: a body
// that fails to decode (an undocumented field under the closed-schema
// DisallowUnknownFields check included) will decode identically on every
// future replay, so retiring it here is what stops one bad entry from
// permanently blocking every valid entry queued behind it.
var errChangeEntryDecodeFailed = errors.New("reconcile: journal entry body does not decode as a change")

// replayFile replays the pending entries of the single journal file at
// path, applying each one to r.store in file order and retiring
// (removing) every entry whose outcome is *definitive*: an accepted write,
// a body that fails to decode (always definitive, see
// errChangeEntryDecodeFailed), or a PutChange refusal
// IsDefinitiveChangeOutcome reports as definitive. It returns the counts
// of each outcome for this file alone.
//
// Before this used IsDefinitiveChangeOutcome, a PutChange refusal for any
// reason other than errors.Is(putErr, store.ErrMonotonicViolation) (for
// example store.ErrInvalidState or store.ErrInvalidMainCheckoutPath) fell
// into the "unknown, stop here" branch and was left in the journal.
// Because that branch also halts the whole file, every entry queued
// behind the bad one was permanently blocked too, on every future
// replay -- the bad entry never becomes valid by being retried, so it
// stayed first in line forever. Both cases are now classified as
// definitive and retired, exactly as a stage mark's
// undocumented-stage-name refusal already is (api.IsDefinitiveMarkOutcome)
// -- a refusal whose cause lives in the entry itself, not in the store's
// availability, is precisely what "explicitly refused" already covers in
// the sentence above.
//
// The stop-vs-retire skeleton this shares with replayStageFile is factored
// out as replayJournalFile; only the decode-and-apply step and the
// definitive-outcome classifier differ between the two. See that
// function's doc comment.
func (r *Reconciler) replayFile(ctx context.Context, path string) (applied, refused, setAside int, err error) {
	apply := func(ctx context.Context, e fallback.Entry) error {
		c, decodeErr := api.DecodeChangeBody(e.Project, e.Name, e.Body)
		if decodeErr != nil {
			return fmt.Errorf("%w: %v", errChangeEntryDecodeFailed, decodeErr)
		}
		return r.store.PutChange(ctx, c)
	}
	isDefinitive := func(err error) bool {
		if errors.Is(err, errChangeEntryDecodeFailed) {
			return true
		}
		return api.IsDefinitiveChangeOutcome(err)
	}
	return r.replayJournalFile(ctx, path, "journal", apply, isDefinitive, nil)
}

// stageMarkJournalBody mirrors cmd/flow/stage.go's own
// stageMarkJournalBody exactly -- {"kind":"begin"|"end","request":<the
// client.BeginStageRequest or client.EndStageRequest that was
// journalled>}. This package cannot import cmd/flow (a main package,
// which Go never allows importing), so this is a second declaration of the
// same wire shape rather than a shared type: this struct's two field names
// and cmd/flow/stage.go's stageJournalPath's ".journal"+".stage" suffix
// are the two literals that must stay in step across that boundary.
// internal/reconcile's own tests exercise this decoder against entries
// built the same way stage.go builds them -- client.BeginStageRequest/
// EndStageRequest marshalled into this envelope -- which is the shared
// type both sides really agree on; only the envelope and the suffix are
// duplicated conventions, the same shape internal/client's own
// daemonHeaderName/daemonHeaderValue literals already duplicate against
// internal/api's for an identical reason (client.go's own doc comment).
type stageMarkJournalBody struct {
	Kind    string          `json:"kind"`
	Request json.RawMessage `json:"request"`
}

// replayStageFile replays the pending entries of the single stage-mark
// journal file at path -- a "*.journal.stage" file, cmd/flow/stage.go's
// stageJournalPath -- against r.stageStore, in file order, retiring
// (removing) every entry whose outcome api.IsDefinitiveMarkOutcome reports
// as definitive.
//
// A body that fails to decode as a stageMarkJournalBody, or whose Request
// fails to decode as the begin/end shape its Kind names, or whose Kind
// names neither "begin" nor "end", does not match any of
// IsDefinitiveMarkOutcome's cases, so replay stops there (rather than
// retiring, and thereby discarding, a line it cannot make sense of) --
// unlike replayFile, where an equivalent decode failure is always
// definitive. See replayJournalFile's doc comment for the skeleton the two
// share and this difference between their classifiers.
func (r *Reconciler) replayStageFile(ctx context.Context, path string) (applied, refused, setAside int, err error) {
	return r.replayJournalFile(ctx, path, "stage mark", r.applyStageMarkEntry, api.IsDefinitiveMarkOutcome, nil)
}

// replayJournalFile is the skeleton replayFile and replayStageFile share:
// read the file, split off any partial trailing line (warning but never
// parsing it), decode the complete lines into entries, and walk them in
// order applying each one via apply -- the one step that differs between a
// state journal ("*.journal") and a stage-mark journal
// ("*.journal.stage"). isDefinitive classifies apply's result: nil is
// always applied; a non-nil error isDefinitive reports true for is
// refused and retired; anything else stops the walk, leaving that entry
// and everything behind it in the journal for the next Run -- which is
// what makes an interrupted replay repeat rather than lose work
// (design.md, "an entry is removed from the journal only once the store
// has accepted or explicitly refused it"). kind names the journal kind in
// log messages ("journal" or "stage mark"). isSetAside, nil for a kind
// that sets nothing aside, picks out an error no replay can ever resolve
// that still must not be discarded: the entry is appended to the journal's
// setAsideSuffix sibling and retired from the journal, so it no longer
// blocks the entries behind it.
//
// The retire policy here used to live twice, hand-kept in sync between
// replayFile and replayStageFile -- and this change has already been
// bitten by exactly that drift once (IsDefinitiveChangeOutcome not
// existing until after IsDefinitiveMarkOutcome did, see replayFile's own
// history in its doc comment). Only the decode-and-apply closure and the
// definitive-error predicate are still allowed to differ; everything else
// -- line splitting, cancellation, retiring, error wrapping -- lives here
// exactly once.
func (r *Reconciler) replayJournalFile(
	ctx context.Context,
	path string,
	kind string,
	apply func(context.Context, fallback.Entry) error,
	isDefinitive func(error) bool,
	isSetAside func(error) bool,
) (applied, refused, setAside int, err error) {
	raw, readErr := os.ReadFile(path)
	if readErr != nil {
		if errors.Is(readErr, fs.ErrNotExist) {
			return 0, 0, 0, nil
		}
		return 0, 0, 0, fmt.Errorf("read %s: %w", path, readErr)
	}

	complete, tail := splitCompleteLines(raw)
	if len(bytes.TrimSpace(tail)) > 0 && r.logger != nil {
		r.logger.Warn("reconcile: ignoring partial trailing "+kind+" journal line",
			"path", path, "bytes", len(bytes.TrimSpace(tail)))
	}

	entries, parseErr := parseCompleteEntries(complete)

	consumed := 0
	stopped := false
	var setAsideErr error
entryLoop:
	for _, pe := range entries {
		if ctx.Err() != nil {
			break entryLoop
		}

		if pe.isBlank {
			consumed = pe.lineEnd
			continue
		}

		switch applyErr := apply(ctx, pe.Entry); {
		case applyErr == nil:
			applied++
			consumed = pe.lineEnd
		case isDefinitive(applyErr):
			// A refusal that will not change on retry -- see apply's and
			// isDefinitive's own callers (replayFile, replayStageFile) for
			// what that means for each journal kind. Safe to retire
			// exactly as an accepted entry is.
			refused++
			consumed = pe.lineEnd
			if r.logger != nil {
				r.logger.Warn("reconcile: "+kind+" journal entry refused definitively, retiring",
					"path", path, "project", pe.Project, "name", pe.Name, "error", applyErr)
			}
		case isSetAside != nil && isSetAside(applyErr):
			if setAsideErr = appendSetAside(path, raw[consumed:pe.lineEnd]); setAsideErr != nil {
				stopped = true
				break entryLoop
			}
			setAside++
			consumed = pe.lineEnd
			if r.logger != nil {
				r.logger.Warn("reconcile: "+kind+" journal entry can never apply, set aside",
					"path", path+setAsideSuffix, "project", pe.Project, "name", pe.Name, "error", applyErr)
			}
		default:
			// Outcome unknown -- stop here so this entry, and everything
			// after it, stays in the journal for the next Run.
			if r.logger != nil && r.stuck[path] != applyErr.Error() {
				r.logger.Warn("reconcile: "+kind+" journal replay stopped on an unresolved entry",
					"path", path, "project", pe.Project, "name", pe.Name, "error", applyErr)
			}
			if r.stuck == nil {
				r.stuck = map[string]string{}
			}
			r.stuck[path] = applyErr.Error()
			stopped = true
			break entryLoop
		}
	}

	if !stopped {
		delete(r.stuck, path)
	}
	if consumed > 0 {
		if retireErr := retirePrefix(path, raw, consumed); retireErr != nil {
			return applied, refused, setAside, fmt.Errorf("retire %s: %w", path, retireErr)
		}
	}

	if setAsideErr != nil {
		return applied, refused, setAside, fmt.Errorf("set aside an entry of %s: %w", path, setAsideErr)
	}
	if parseErr != nil {
		return applied, refused, setAside, fmt.Errorf("%s: %w", path, parseErr)
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return applied, refused, setAside, ctxErr
	}
	return applied, refused, setAside, nil
}

// appendSetAside appends line, one journal line newline included, to
// path's setAsideSuffix sibling, synced before the journal retires it: an
// entry is never gone from both files. A crash between the two leaves it
// in both, and the next pass sets it aside a second time.
func appendSetAside(path string, line []byte) error {
	f, err := os.OpenFile(path+setAsideSuffix, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(line); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

// applyStageMarkEntry decodes e.Body as a stageMarkJournalBody and applies
// it via api.ApplyBeginStageMark or api.ApplyEndStageMark -- the same two
// functions internal/api's own HTTP handlers call for a live mark, so
// replay can never implement "what a begin/end mark does" differently
// from the handler that serves it live.
func (r *Reconciler) applyStageMarkEntry(ctx context.Context, e fallback.Entry) error {
	var body stageMarkJournalBody
	if err := json.Unmarshal(e.Body, &body); err != nil {
		return fmt.Errorf("decode stage journal entry body: %w", err)
	}

	switch body.Kind {
	case "begin":
		var req client.BeginStageRequest
		if err := json.Unmarshal(body.Request, &req); err != nil {
			return fmt.Errorf("decode begin stage mark: %w", err)
		}
		_, err := api.ApplyBeginStageMark(ctx, r.stageStore, r.logger, api.BeginStageMark{
			ProjectKey:       req.ProjectKey,
			MainCheckoutPath: req.MainCheckoutPath,
			ChangeName:       req.ChangeName,
			RepoRoot:         req.RepoRoot,
			Harness:          req.Harness,
			SessionID:        req.SessionID,
			SessionToken:     req.SessionToken,
			Command:          req.Command,
			Stage:            req.Stage,
			StartedAt:        req.StartedAt,
			JiraKey:          req.JiraKey,
			Request:          req.Request,
		})
		return err
	case "end":
		var req client.EndStageRequest
		if err := json.Unmarshal(body.Request, &req); err != nil {
			return fmt.Errorf("decode end stage mark: %w", err)
		}
		_, err := api.ApplyEndStageMark(ctx, r.stageStore, api.EndStageMark{
			ProjectKey:   req.ProjectKey,
			ChangeName:   req.ChangeName,
			Command:      req.Command,
			Stage:        req.Stage,
			EndedAt:      req.EndedAt,
			Outcome:      req.Outcome,
			Metrics:      req.Metrics,
			JiraKey:      req.JiraKey,
			SessionToken: req.SessionToken,
			Request:      req.Request,
		})
		return err
	default:
		return fmt.Errorf("unknown stage mark kind %q", body.Kind)
	}
}

// recordJournalBody mirrors cmd/flow/record.go's own recordJournalBody
// exactly -- {"kind":"dispatch"|"dispatch-end"|"finding"|"status"|"verdict"|
// "verdict-false-positive"|"incident"|"substitution"|"run"|"decision"|"summary"|"pass"|"mutation"|
// "suite"|"request-begin"|"request-end",
// "request":<the
// records.Dispatch, records.DispatchEnd, records.Finding, status request,
// records.Verdict, records.VerdictFlag, records.Incident,
// records.Substitution, records.VerifyRun, records.Decision, records.ChangeSummary,
// records.Pass, records.Mutation, records.SuiteRun, records.RequestBegin or
// records.RequestEnd that was journalled>}. It is a
// second declaration of the same wire shape for the
// same reason stageMarkJournalBody is one: cmd/flow is a main package
// and cannot be imported. The two field names here and record.go's
// ".journal"+".record" suffix are the two literals that must stay in step
// across that boundary; the request shapes themselves are internal/records'
// own exported types, which is the contract both sides really share.
type recordJournalBody struct {
	Kind    string          `json:"kind"`
	Request json.RawMessage `json:"request"`
}

// recordStatusRequest mirrors cmd/flow/record.go's own type of the same
// name: the wire PATCH carries the ref in its URL and the status -- plus,
// since the deferral category joined it, that category -- in its body, so
// the journalled request carries all three and a replay resolves the write
// from what it reads rather than from a route this package would have to
// encode a second time.
type recordStatusRequest struct {
	Ref      string `json:"ref"`
	Status   string `json:"status"`
	Category string `json:"category,omitempty"`
}

// errRecordEntryDecodeFailed wraps any failure to make sense of a record
// journal entry's body -- an envelope that does not decode, a request that
// does not decode as the shape its Kind names, or a Kind naming none of the
// three writes `flow record` performs. It is the record journal's
// counterpart to errChangeEntryDecodeFailed, and it is definitive for the
// identical reason: a body that fails to decode now will fail identically
// on every future replay, so retiring it is what stops one bad entry from
// permanently blocking every valid entry queued behind it.
//
// This is the opposite of replayStageFile's treatment of an equivalent
// failure, which stops rather than retires. The difference is deliberate:
// a stage mark's replay closes an *open* run, so discarding one silently
// leaves a run that can never be closed, whereas a record write is a leaf
// -- nothing later depends on it -- and blocking the file behind it costs
// strictly more than dropping it loudly.
var errRecordEntryDecodeFailed = errors.New("reconcile: record journal entry body does not decode as a record write")

// replayRecordFile replays the pending entries of the single run-record
// journal file at path -- a "*.journal.record" file, cmd/flow/record.go's
// recordJournalPath -- against r.recordStore, in file order, retiring
// every entry isDefinitiveRecordOutcome reports a definitive outcome for.
//
// File order is load bearing here in a way it is not for a state entry: a
// dispatch's seq is allocated in the order the store sees it, and a status
// write replayed before the finding it updates would be refused as a ref
// the change holds nothing under. replayJournalFile walks entries strictly
// in order, which is what makes that safe.
//
// It is what makes a journalled "dispatch-end" safe too: the CLI journals
// an end the store answers 404 for only when its begin is queued in this
// same file (cmd/flow's classifyDispatchEnd), and file order replays that
// begin first. An end still naming no row once the entries ahead of it
// have replayed -- under any project holding the change -- never will, so
// it is set aside (isSetAsideRecordOutcome) rather than left blocking
// every entry behind it.
func (r *Reconciler) replayRecordFile(ctx context.Context, path string) (applied, refused, setAside int, err error) {
	return r.replayJournalFile(ctx, path, "record", r.applyRecordEntry, isDefinitiveRecordOutcome, isSetAsideRecordOutcome)
}

// isSetAsideRecordOutcome picks out a record write no replay can ever
// apply that is still kept: a dispatch end naming no row (see
// replayRecordFile), and one a later end already superseded
// (store.ErrDispatchEndSuperseded).
func isSetAsideRecordOutcome(err error) bool {
	return errors.Is(err, store.ErrDispatchNotFound) || errors.Is(err, store.ErrDispatchEndSuperseded)
}

// applyRecordEntry decodes e.Body as a recordJournalBody and applies it
// through the same three api.ApplyRecord* functions internal/api's own
// record handlers call for a live write, so replay can never implement
// "what a record write does" differently from the handler that serves it.
// This is replayFile's relationship to api.DecodeChangeBody and
// replayStageFile's to api.ApplyBeginStageMark, for the third journal kind.
//
// Going through them rather than straight to the store is what carries the
// required-field checks into replay. Skipping those checks was defensible
// only as long as cmd/flow/record.go was the sole producer of this file
// and made them before journalling -- but nothing structural holds that,
// and the columns migration 0010 declares NOT NULL are all satisfied by an
// empty string. A hand-edited or corrupted entry carrying "role":"" would
// have inserted a row with an empty role, returned nil, and been retired as
// a success: silent corruption of the record this change exists to make
// trustworthy. The rule is stated once, in the package that owns it.
func (r *Reconciler) applyRecordEntry(ctx context.Context, e fallback.Entry) error {
	var body recordJournalBody
	if err := json.Unmarshal(e.Body, &body); err != nil {
		return fmt.Errorf("%w: decode envelope: %v", errRecordEntryDecodeFailed, err)
	}

	// The live record routes re-key a change-scoped write by api.ChangeProject;
	// incident and suite are project-scoped there and stay on their project.
	if body.Kind != "incident" && body.Kind != "suite" {
		project, err := api.ChangeProject(ctx, r.stageStore, e.Project, e.Name)
		if err != nil {
			return fmt.Errorf("resolve the project of %s: %w", e.Name, err)
		}
		e.Project = project
	}

	switch body.Kind {
	case "dispatch":
		var in records.Dispatch
		if err := json.Unmarshal(body.Request, &in); err != nil {
			return fmt.Errorf("%w: decode dispatch: %v", errRecordEntryDecodeFailed, err)
		}
		_, err := api.ApplyDispatchRecord(ctx, r.recordStore, e.Project, e.Name, in)
		return err
	case "dispatch-end":
		var in records.DispatchEnd
		if err := json.Unmarshal(body.Request, &in); err != nil {
			return fmt.Errorf("%w: decode dispatch end: %v", errRecordEntryDecodeFailed, err)
		}
		in.JournalledAt = e.RecordedAt
		return r.applyDispatchEnd(ctx, e, in)
	case "finding":
		var in records.Finding
		if err := json.Unmarshal(body.Request, &in); err != nil {
			return fmt.Errorf("%w: decode finding: %v", errRecordEntryDecodeFailed, err)
		}
		_, _, err := api.ApplyFindingRecord(ctx, r.recordStore, e.Project, e.Name, in)
		return err
	case "status":
		var in recordStatusRequest
		if err := json.Unmarshal(body.Request, &in); err != nil {
			return fmt.Errorf("%w: decode status: %v", errRecordEntryDecodeFailed, err)
		}
		return api.ApplyFindingStatus(ctx, r.recordStore, e.Project, e.Name, in.Ref, in.Status, in.Category)
	case "verdict":
		var in records.Verdict
		if err := json.Unmarshal(body.Request, &in); err != nil {
			return fmt.Errorf("%w: decode verdict: %v", errRecordEntryDecodeFailed, err)
		}
		_, err := api.ApplyVerdictRecord(ctx, r.recordStore, e.Project, e.Name, in)
		return err
	case "verdict-false-positive":
		var in records.VerdictFlag
		if err := json.Unmarshal(body.Request, &in); err != nil {
			return fmt.Errorf("%w: decode verdict flag: %v", errRecordEntryDecodeFailed, err)
		}
		_, err := api.ApplyVerdictFlag(ctx, r.recordStore, e.Project, e.Name, in)
		return err
	case "incident":
		var in records.Incident
		if err := json.Unmarshal(body.Request, &in); err != nil {
			return fmt.Errorf("%w: decode incident: %v", errRecordEntryDecodeFailed, err)
		}
		_, err := api.ApplyIncidentRecord(ctx, r.recordStore, e.Project, in)
		return err
	case "substitution":
		var in records.Substitution
		if err := json.Unmarshal(body.Request, &in); err != nil {
			return fmt.Errorf("%w: decode substitution: %v", errRecordEntryDecodeFailed, err)
		}
		_, err := api.ApplySubstitutionRecord(ctx, r.recordStore, e.Project, e.Name, in)
		return err
	case "run":
		var in records.VerifyRun
		if err := json.Unmarshal(body.Request, &in); err != nil {
			return fmt.Errorf("%w: decode run: %v", errRecordEntryDecodeFailed, err)
		}
		_, err := api.ApplyVerifyRunRecord(ctx, r.recordStore, e.Project, e.Name, in)
		return err
	case "decision":
		var in records.Decision
		if err := json.Unmarshal(body.Request, &in); err != nil {
			return fmt.Errorf("%w: decode decision: %v", errRecordEntryDecodeFailed, err)
		}
		_, _, err := api.ApplyDecisionRecord(ctx, r.recordStore, e.Project, e.Name, in)
		return err
	case "summary":
		var in records.ChangeSummary
		if err := json.Unmarshal(body.Request, &in); err != nil {
			return fmt.Errorf("%w: decode change summary: %v", errRecordEntryDecodeFailed, err)
		}
		_, _, err := api.ApplyChangeSummaryRecord(ctx, r.recordStore, e.Project, e.Name, in.Summary)
		return err
	case "pass":
		var in records.Pass
		if err := json.Unmarshal(body.Request, &in); err != nil {
			return fmt.Errorf("%w: decode pass: %v", errRecordEntryDecodeFailed, err)
		}
		_, err := api.ApplyPassRecord(ctx, r.recordStore, e.Project, e.Name, in)
		return err
	case "mutation":
		var in records.Mutation
		if err := json.Unmarshal(body.Request, &in); err != nil {
			return fmt.Errorf("%w: decode mutation: %v", errRecordEntryDecodeFailed, err)
		}
		_, err := api.ApplyMutationRecord(ctx, r.recordStore, e.Project, e.Name, in)
		return err
	case "suite":
		var in records.SuiteRun
		if err := json.Unmarshal(body.Request, &in); err != nil {
			return fmt.Errorf("%w: decode suite run: %v", errRecordEntryDecodeFailed, err)
		}
		if in.MainCheckoutPath == "" {
			in.MainCheckoutPath = r.siblingCheckout(ctx, e.Project)
		}
		_, err := api.ApplySuiteRunRecord(ctx, r.recordStore, e.Project, in)
		return err
	case "request-begin":
		var in records.RequestBegin
		if err := json.Unmarshal(body.Request, &in); err != nil {
			return fmt.Errorf("%w: decode request begin: %v", errRecordEntryDecodeFailed, err)
		}
		_, err := api.ApplyRequestBegin(ctx, r.recordStore, e.Project, e.Name, in)
		return err
	case "request-end":
		var in records.RequestEnd
		if err := json.Unmarshal(body.Request, &in); err != nil {
			return fmt.Errorf("%w: decode request end: %v", errRecordEntryDecodeFailed, err)
		}
		_, err := api.ApplyRequestEnd(ctx, r.recordStore, e.Project, e.Name, in)
		return err
	default:
		return fmt.Errorf("%w: unknown record write kind %q", errRecordEntryDecodeFailed, body.Kind)
	}
}

// applyDispatchEnd closes in's row under e's project and, where that
// project holds no such row, under every other project holding a change of
// e's name: a cross-repo change records a begin under the checkout it ran
// in, and its end may have been journalled from another. The session token
// and key name one row, so the first project that holds it is the row.
func (r *Reconciler) applyDispatchEnd(ctx context.Context, e fallback.Entry, in records.DispatchEnd) error {
	_, err := api.ApplyDispatchEndAt(ctx, r.recordStore, e.Project, e.Name, in, r.AgentEnd)
	if !errors.Is(err, store.ErrDispatchNotFound) {
		return err
	}
	rows, findErr := r.stageStore.FindChangesByName(ctx, e.Name)
	if findErr != nil {
		return findErr
	}
	for _, c := range rows {
		if c.ProjectKey == e.Project {
			continue
		}
		_, otherErr := api.ApplyDispatchEndAt(ctx, r.recordStore, c.ProjectKey, e.Name, in, r.AgentEnd)
		if !errors.Is(otherErr, store.ErrDispatchNotFound) {
			return otherErr
		}
	}
	return err
}

// siblingCheckout is the main checkout projectKey hashes from
// (fallback.CheckoutKey), found beside a registered project's checkout, or
// "" when none matches -- the checkout a suite run journalled before the
// CLI sent one was recorded in, so its replay can register the project.
// The hash check makes a match exact, never a guess by name.
func (r *Reconciler) siblingCheckout(ctx context.Context, projectKey string) string {
	cut := strings.LastIndexByte(projectKey, '-')
	if cut <= 0 {
		return ""
	}
	roots, err := r.recordStore.ProjectRoots(ctx)
	if err != nil {
		return ""
	}
	for _, root := range roots {
		candidate := filepath.Join(filepath.Dir(root.MainCheckoutPath), projectKey[:cut])
		if fallback.CheckoutKey(candidate) == projectKey {
			return candidate
		}
	}
	return ""
}

// isDefinitiveRecordOutcome reports whether applyRecordEntry's result is a
// *definitive* answer -- success, or a refusal that will not change on
// retry -- as opposed to a transient failure a later replay might resolve
// differently.
//
// The split is the one cmd/flow/record.go already draws for a live write,
// carried over to an entry that is already on disk: a write the daemon
// would answer 400 or 404 for is refused identically forever, so leaving it
// queued would grow the journal without ever making progress. That covers a
// body that does not decode, a change the store has never heard of, and a
// finding ref no row exists under. Everything else -- a dropped connection,
// a context cancellation, ErrTooManyDispatchSeqCollisions (contention the
// daemon itself answers 503 for) -- is left for the next Run.
//
// store.ErrDispatchNotFound is deliberately not definitive: retiring an end
// would discard it. It is set aside instead (isSetAsideRecordOutcome) --
// kept on disk, and out of the way of the entries behind it.
func isDefinitiveRecordOutcome(err error) bool {
	switch {
	case err == nil:
		return true
	case errors.Is(err, errRecordEntryDecodeFailed):
		return true
	case errors.Is(err, api.ErrInvalidRecord):
		// A body missing a field the row cannot be read without -- the
		// daemon answers 400 for the identical body on the live route, and
		// will answer it again on every future replay. Retiring it is the
		// same call errRecordEntryDecodeFailed above gets, for the same
		// reason: leaving it queued would block every valid entry behind
		// it forever without ever making progress.
		return true
	case errors.Is(err, store.ErrChangeNotFound):
		return true
	case errors.Is(err, store.ErrFindingNotFound):
		return true
	case errors.Is(err, store.ErrRequestEnded):
		// A changing write to an ended request is refused on the stored row, which no replay changes.
		return true
	case errors.Is(err, store.ErrDeferredNotMinor):
		// A deferral the store refused because the row's severity is not
		// Minor is the store having been reached and having answered
		// 409 for the identical body. The refusal keys on the row's
		// mutable severity, so a later severity change could flip a
		// future replay's answer -- but the live route refuses now, the
		// CLI journals the write whenever the store is down because
		// `record status` names no severity and cannot know the row's
		// own, and retiring now is the call the live route itself made.
		// Leaving it queued would block every valid entry behind it
		// until that severity changed, with nothing to bring the change
		// about -- the same no-progress stall ErrFindingNotFound above
		// retires.
		return true
	case errors.Is(err, store.ErrCategoryNotDeferred):
		// The category counterpart of the case above: a category on a
		// non-deferred status is the same class of contradiction, mapped
		// 409 by the same mapper, refused identically forever. The CLI
		// refuses the shape before any network call, so a journal only
		// carries it from an older client -- which is exactly when
		// retiring, not queueing, is wanted.
		return true
	case errors.Is(err, store.ErrAgentIDInvalid):
		// A placeholder or malformed agent id (KAN-560) is the same class
		// again: the refusal keys on the request body alone, the live
		// route answers 400 for the identical body, and every future
		// replay would be refused identically. Retiring it is the same
		// call the two cases above get -- leaving it queued would block
		// every valid entry behind it forever without ever making
		// progress.
		return true
	case errors.Is(err, store.ErrInlineWindowTooShort), errors.Is(err, store.ErrDispatchWindowTooShort), errors.Is(err, store.ErrDispatchEndsBeforeStart), errors.Is(err, store.ErrInlineCommitMissing), errors.Is(err, store.ErrInlineBegunAfterCommit),
		errors.Is(err, store.ErrTokensOnHarvestedSession), errors.Is(err, store.ErrPlannerKeyOutOfSequence),
		errors.Is(err, store.ErrOperatorKeyReused), errors.Is(err, store.ErrOperatorAskedNoRequest):
		// An inline end closed too soon (or with no commit, or with a
		// commit made before its begin -- kan-1003) after its begin is refused on the
		// begin's recorded start and the end's own ended_at, neither of
		// which a later pass changes, so every replay is refused
		// identically. A token report on a harvested session is refused on
		// the session's recorded harness, which no replay changes either.
		// Retiring it keeps it from blocking every valid entry behind it
		// forever.
		return true
	default:
		return false
	}
}

// retirePrefix removes the first consumed bytes of raw from the journal at
// path -- the entries replayFile has just resolved -- while preserving
// everything after them, including any entry appended to the file after
// raw was read.
//
// Truncation in place is deliberately not used: os.Truncate can only chop
// bytes off the end of a file at a length the caller names, and any length
// this function could name is derived from raw, a snapshot already stale
// by the time retirePrefix runs. A concurrent append that landed after raw
// was read has already extended the file past what raw shows; truncating
// to a length computed from raw would cut that entry off rather than
// preserve it -- silent data loss, and exactly the bug the plan calls out
// truncation for.
//
// Instead this re-reads the file's current content immediately before
// writing anything, checks that it still begins with the exact bytes just
// consumed (raw[:consumed]) -- a safety check that only ever fires if
// something outside this package's own single-writer-per-Run discipline
// rewrote the journal's already-processed prefix, which Reconciler.Run's
// mutex is supposed to make impossible -- and writes the current content's
// remainder into a temp file in the same directory (guaranteeing the
// rename below is same-filesystem, the precondition for it being atomic),
// then swaps it into place with a single os.Rename. POSIX guarantees
// rename is atomic: a reader (or another replay) observes either the whole
// old file or the whole new one, never a partial write.
//
// This section runs under fallback.LockJournal's sidecar advisory lock
// (acquired below, held for the whole read-current/write-temp/rename
// sequence), which is what actually closes the race a previous version of
// this comment described and left open: fallback.AppendJournalEntry opens
// the journal, then writes, as two separate steps -- if an append's Open
// call resolved the pre-rename file an instant before this function's
// rename replaced it, and that append's Write executed after the rename,
// the appended bytes would land on the now-unlinked old file and be lost
// once every open handle to it closed. That was measured, not
// hypothetical: an unlocked 20,000-entry stress reproducer lost roughly
// 71% of entries this way (F1). AppendJournalEntry now takes the same
// sidecar lock, waiting for it unboundedly (its own doc comment says why
// a bounded wait reopened this window), before its own open+write, which
// removes the window entirely rather than merely narrowing it. See
// fallback.LockJournal's doc comment for why the lock is a *sidecar* file
// (path + ".lock") rather than an flock taken on the journal file itself
// -- that choice, not merely "add a lock", is what makes this safe across
// this function's own rename.
//
// This lock also protects something Reconciler.Run's in-process mutex
// cannot: two separate *processes* retiring the same journal at once (two
// flowd instances, or a daemon racing a concurrent `flow journal
// flush`). The in-process mutex stays in place too -- it is cheaper for
// the common, single-process case, and does not conflict with also
// holding this lock.
func retirePrefix(path string, raw []byte, consumed int) error {
	unlock, err := fallback.LockJournal(path)
	if err != nil {
		return fmt.Errorf("acquire retire lock: %w", err)
	}
	defer unlock()

	current, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("re-read before retiring: %w", err)
	}
	if !bytes.HasPrefix(current, raw[:consumed]) {
		return fmt.Errorf("journal prefix changed unexpectedly since read")
	}
	retained := current[consumed:]

	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, filepath.Base(path)+".tmp-*")
	if err != nil {
		return fmt.Errorf("create temp journal: %w", err)
	}
	tmpPath := tmp.Name()
	// Every early return below removes tmpPath: a failed retire must not
	// leave a stray .tmp-* file beside the journal for a later Run (or a
	// human) to trip over.
	if _, err := tmp.Write(retained); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return fmt.Errorf("write temp journal: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return fmt.Errorf("sync temp journal: %w", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("close temp journal: %w", err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("rename temp journal into place: %w", err)
	}
	return nil
}
