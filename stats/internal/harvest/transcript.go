// Package harvest turns Claude Code's own session transcripts into the
// token, model and effort metrics design.md's "Harvesting" section
// describes: it parses ~/.claude/projects/*/*.jsonl (and its per-session
// subagents/*.jsonl files, which carry sidechain messages under the same
// top-level sessionId), attributes each assistant message to the open
// stage window whose session matches and whose [started_at, ended_at)
// interval contains the message's timestamp, and commits the resulting
// per-batch token deltas back through internal/store's
// CommitHarvestBatch, atomically alongside the transcript's newly
// consumed byte offset.
//
// This package never imports internal/store. It depends on two narrow,
// consumer-defined interfaces (WindowSource, attribute.go; HarvestSink,
// watcher.go) that a real *store.Store happens to satisfy once the
// daemon wires it in, so TestHarvestNeedsNoDatabase can exercise the
// whole attribution and commit path against fakes, with no PostgreSQL
// running -- exactly what tasks.md's "internal/harvest must not depend on
// the store directly" and go-interface-design's consumer-side-interface
// rule both require.
package harvest

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
)

// ErrOffsetBeyondEOF is returned by ReadNewRecords when offset is past the
// current end of path -- the file was rotated, truncated, or replaced out
// from under the watcher. Re-reading from 0 in that case would attribute
// the same bytes twice under a new identity; refusing surfaces the
// anomaly instead.
var ErrOffsetBeyondEOF = errors.New("harvest: offset is beyond the end of the transcript file")

// recordTypeAssistant is the only top-level "type" this package extracts
// anything from. Every other value -- "user", "attachment",
// "queue-operation", "file-history-snapshot", "system", "mode",
// "permission-mode", "ai-title", "last-prompt", "file-history-delta", and
// whatever future type Claude Code adds -- is skipped, never an error:
// design.md's transcript shape is confirmed only for assistant records,
// and the harvester must tolerate an open-ended set of everything else
// (this task's own instructions: "do not assume the set is closed").
const recordTypeAssistant = "assistant"

// Usage is one assistant message's token accounting, read verbatim from
// its "usage" object. A key legitimately absent from the JSON (for
// example output_tokens_details on a message with no thinking) decodes
// to zero here -- and that zero is a real, measured token count for that
// message, not a stand-in for "not measured". The unmeasured case this
// change's absence-is-not-a-value rule actually guards is per-harness
// (task 10's tokens_available flag on a harness that writes no
// transcript at all), not per-field on a message the harvester did read.
//
// CacheCreationInputTokens keeps its original meaning -- the collapsed
// total task 9 already read -- and stays populated whether or not the
// split below is present, so nothing that only ever read the total loses
// it. CacheCreation5mTokens and CacheCreation1hTokens are the two rates
// Anthropic actually charges (task 23): a 5-minute cache write costs
// 1.25x base input, a 1-hour write costs 2x, and the collapsed total
// alone cannot say which applied. CacheSplitKnown is false when the
// message's "usage" object carried no "cache_creation" split object at
// all -- a real, older or differently-shaped transcript line, not zero
// cache-creation usage -- and is the fact store.Store.Price (via
// attribute.go's Bucket) relies on to refuse pricing that portion rather
// than guessing which rate applied.
//
// Every numeric field here is also split field-by-field by splitUsage
// (attribute.go) when a record's usage is apportioned across concurrent
// dispatches (KAN-414). A new numeric field MUST be added to splitUsage's
// field list in the same change: one restated there compiles and tests
// green but is silently excluded from apportioned shares, splitting every
// apportioned record's spend without it.
type Usage struct {
	InputTokens              int64
	CacheCreationInputTokens int64
	CacheCreation5mTokens    int64
	CacheCreation1hTokens    int64
	CacheSplitKnown          bool
	CacheReadInputTokens     int64
	OutputTokens             int64
	ThinkingTokens           int64
	// OutputUnmeasured is set when every line of the message carries an
	// explicit "stop_reason": null. A subagent transcript writes each
	// message's usage at stream start that way and never its final count,
	// so OutputTokens and ThinkingTokens are a first-chunk figure, never the
	// message's (kan-920 self-review: a 5035-character tool input recorded
	// 28 output tokens). A line with no stop_reason key at all is an older
	// shape and stays measured. Bucket.add counts such a message instead of
	// adding its output.
	OutputUnmeasured bool
	// Speed is the message's own "speed" field verbatim -- "standard",
	// "fast", or "" when the transcript line carried none (an older
	// format, or a harness that never sets it). Fast mode doubles Opus's
	// per-token rate (task 23) and is otherwise indistinguishable from
	// standard speed at the same model, so it must survive from the raw
	// transcript line through to pricing rather than being discarded the
	// way it was before this task.
	Speed string
}

// Record is the one shape this package extracts from a transcript line:
// exactly the fields design.md's "Harvesting" section names --
// timestamp, message.model, effort, isSidechain and usage -- plus the
// session id attribution matches against. Every non-assistant line
// parses to nothing (ParseAssistantRecords simply omits it), so Record
// never needs to represent "not an assistant message".
//
// AgentID is the line's own "agentId" field (KAN-201) -- present on
// every line of a subagent's own transcript
// (subagents/agent-<id>.jsonl), confirmed against a real transcript
// during planning, and empty on a parent-session line. It is never
// fabricated: a record with no agentId decodes to AgentID == "", never
// a placeholder, so a parent-session message attributes to the whole-run
// total and its model's bucket and to no dispatch entry.
type Record struct {
	Timestamp   time.Time
	SessionID   string
	IsSidechain bool
	Model       string
	Effort      string
	AgentID     string
	// MessageID is the line's message.id, empty where the line carries
	// none; the Watcher carries a path's last one across reads.
	MessageID string
	Usage     Usage
	// Signal is set on a non-usage record (signals.go); nil on a usage record.
	Signal *Signal
}

// rawLine and its nested types are the minimal decode shape this package
// needs from a transcript line. Every other field the real format carries
// (parentUuid, uuid, cwd, gitBranch, toolUseResult, and dozens more) is
// simply never named here, so encoding/json drops it silently -- exactly
// the tolerance an evolving, unversioned transcript format needs. This
// deliberately does not call DisallowUnknownFields: that guard belongs to
// this project's own wire formats (internal/api's request bodies), not to
// a format this package only reads and never writes.
type rawLine struct {
	Type              string            `json:"type"`
	Timestamp         string            `json:"timestamp"`
	SessionID         string            `json:"sessionId"`
	IsSidechain       bool              `json:"isSidechain"`
	Effort            string            `json:"effort"`
	AgentID           string            `json:"agentId"`
	Message           *rawMessage       `json:"message"`
	Subtype           string            `json:"subtype"`
	IsAPIErrorMessage bool              `json:"isApiErrorMessage"`
	DurationMs        int64             `json:"durationMs"`
	MessageCount      int64             `json:"messageCount"`
	CompactMetadata   *rawCompactMeta   `json:"compactMetadata"`
	ToolUseResult     *rawToolUseResult `json:"toolUseResult"`
	IsCompactSummary  bool              `json:"isCompactSummary"`
	IsMeta            bool              `json:"isMeta"`
	RowSource         string            `json:"rowSource"`
	// Origin is who wrote a user line: human for one typed, peer for a
	// subagent's message, task-notification for a background task's.
	Origin *struct {
		Kind string `json:"kind"`
	} `json:"origin"`
}

// rawToolUseResult is a user line's top-level "toolUseResult" object, the
// minimal shape KAN-322's launch detection reads. Every other key that
// object carries on a real transcript (isAsync, description, prompt,
// resolvedModel, and whatever else a harness adds) is never named here,
// the same tolerance rawLine's own doc comment commits to.
type rawToolUseResult struct {
	AgentID     string `json:"agentId"`
	Status      string `json:"status"`
	Prompt      string `json:"prompt"`
	Description string `json:"description"`
}

// UnmarshalJSON leaves r zero for any value that is not an object. A
// hook-denied Agent call's user line carries "toolUseResult" as a string
// ("Error: PreToolUse:Agent hook error: ..."); decoding that into the
// struct failed the whole line, so the denial was never seen and the
// denied begins claimed later launches (kan-995).
func (r *rawToolUseResult) UnmarshalJSON(b []byte) error {
	if len(b) == 0 || b[0] != '{' {
		return nil
	}
	type plain rawToolUseResult
	return json.Unmarshal(b, (*plain)(r))
}

// rawCompactMeta is a compact_boundary system line's "compactMetadata"
// object -- the pre/post token counts and wall-clock duration a
// compaction actually cost, confirmed against a live transcript during
// planning.
type rawCompactMeta struct {
	Trigger    string `json:"trigger"`
	PreTokens  int64  `json:"preTokens"`
	PostTokens int64  `json:"postTokens"`
	DurationMs int64  `json:"durationMs"`
}

type rawMessage struct {
	ID         string          `json:"id"`
	Model      string          `json:"model"`
	Usage      *rawUsage       `json:"usage"`
	Content    json.RawMessage `json:"content"`
	StopReason json.RawMessage `json:"stop_reason"`
}

// contentBlocks decodes a message's "content" field into its content
// blocks. content is either a JSON array of blocks (the ordinary case
// every parser in this package reads) or a plain JSON string (a
// synthetic user prompt line, confirmed against a real transcript's
// first line) -- which carries no blocks at all and decodes to nil
// rather than an error, the same tolerance the rest of this package
// extends to a format it only reads and never writes.
func contentBlocks(raw json.RawMessage) []rawContentBlock {
	if len(raw) == 0 || raw[0] != '[' {
		return nil
	}
	var blocks []rawContentBlock
	if err := json.Unmarshal(raw, &blocks); err != nil {
		return nil
	}
	return blocks
}

// rawContentBlock is the minimal shape ParseCommandRecords needs from one
// entry of message.content -- just enough to recognise a Bash tool call
// and read the literal command text it carries (KAN-172, task 2). Every
// other content block shape (text, thinking, tool_result, and whatever
// else a message carries) decodes into the same struct and is simply
// ignored by name, the same tolerance rawLine's own doc comment already
// commits to for the rest of the transcript format.
type rawContentBlock struct {
	Type      string          `json:"type"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
	ID        string          `json:"id"`
	ToolUseID string          `json:"tool_use_id"`
	IsError   bool            `json:"is_error"`
	Content   json.RawMessage `json:"content"`
}

// rawBashInput is the one field ParseCommandRecords reads out of a Bash
// tool_use block's "input" object -- the command text exactly as the
// caller wrote it, before the shell expands anything (design.md's "the
// session token is a literal, never a shell substitution").
type rawBashInput struct {
	Command string `json:"command"`
}

type rawUsage struct {
	InputTokens              int64                   `json:"input_tokens"`
	CacheCreationInputTokens int64                   `json:"cache_creation_input_tokens"`
	CacheCreation            *rawCacheCreation       `json:"cache_creation"`
	CacheReadInputTokens     int64                   `json:"cache_read_input_tokens"`
	OutputTokens             int64                   `json:"output_tokens"`
	OutputTokensDetails      *rawOutputTokensDetails `json:"output_tokens_details"`
	Speed                    string                  `json:"speed"`
}

type rawOutputTokensDetails struct {
	ThinkingTokens int64 `json:"thinking_tokens"`
}

// rawCacheCreation is usage.cache_creation's shape -- present only when
// the harness recorded which of the two cache-write rates applied.
// Confirmed against a live session file (this task's own verified
// comment, transcript.go's package doc) rather than assumed: the two
// keys are exactly ephemeral_5m_input_tokens and
// ephemeral_1h_input_tokens, nested one level under "cache_creation",
// alongside (not instead of) the top-level, collapsed
// cache_creation_input_tokens total.
type rawCacheCreation struct {
	Ephemeral5mInputTokens int64 `json:"ephemeral_5m_input_tokens"`
	Ephemeral1hInputTokens int64 `json:"ephemeral_1h_input_tokens"`
}

// SplitCompleteLines splits raw into the leading span that ends in a
// complete, newline-terminated line ("complete") and whatever trails the
// last newline ("tail"). Only complete is ever parsed as records.
//
// This is the same reasoning internal/reconcile's splitCompleteLines
// applies to the write-ahead journal (task 6), reused rather than
// reinvented: a transcript is being appended to by a live harness while
// this package reads it, one JSON object plus its trailing newline per
// write, so the only way a byte range after the last newline can be
// non-empty is a writer that stopped mid-write -- a live process still
// composing its next line, not a corrupt file. Treating that trailing
// span as data to parse would either fail to decode or, worse, succeed
// on a truncated-but-coincidentally-valid fragment and be attributed as
// if it were a complete message. Leaving it alone is correct either way:
// it is never counted as consumed, so the byte offset this package
// persists never advances past it, and the next read naturally starts
// from the same place and picks up the rest of that line once the writer
// finishes it.
func SplitCompleteLines(raw []byte) (complete, tail []byte) {
	idx := bytes.LastIndexByte(raw, '\n')
	if idx < 0 {
		return nil, raw
	}
	return raw[:idx+1], raw[idx+1:]
}

// ParseAssistantRecords decodes every assistant record found in complete
// (as SplitCompleteLines defines "complete") into a Record, in file
// order -- one Record per message.id, not per line: Claude Code writes
// one JSONL line per content block of a single API response, every line
// repeating that response's message.id and usage, so one Record is kept
// per id at its first line's position -- carrying the largest output and
// thinking counts any of its lines holds, since an early line can carry a
// streaming-time output count the message's last line supersedes. Every other line -- a different
// "type", or a line that fails to decode as JSON at all -- is skipped
// rather than treated as fatal: unlike a journal entry (this package's
// own format, task 6), a transcript line is written by the harness
// across versions this package does not control, so a shape it does not
// recognise is exactly the "must be tolerated" case these instructions
// call out, not a corruption signal. A record whose timestamp fails to
// parse as RFC 3339 is skipped for the same reason: it cannot be
// attributed to any window without a timestamp, so keeping it would only
// ever produce a zero-value time that silently sorted into whichever
// window happened to start at the Unix epoch.
func ParseAssistantRecords(complete []byte) []Record {
	var out []Record
	seen := map[string]int{} // message.id -> its Record's index in out
	start := 0
	for start < len(complete) {
		idx := bytes.IndexByte(complete[start:], '\n')
		if idx < 0 {
			break // complete always ends in '\n'; unreachable in practice.
		}
		end := start + idx + 1
		line := bytes.TrimSpace(complete[start:end])
		start = end
		if len(line) == 0 {
			continue
		}

		var raw rawLine
		if err := json.Unmarshal(line, &raw); err != nil {
			continue
		}
		if raw.Type != recordTypeAssistant || raw.Message == nil || raw.Message.Usage == nil {
			continue
		}
		ts, err := time.Parse(time.RFC3339Nano, raw.Timestamp)
		if err != nil {
			continue
		}

		// One API response is written as one line per content block, each
		// line repeating the same message.id and usage (measured: 56
		// assistant lines for 15 ids on one real transcript). Input and
		// cache counts repeat verbatim; output does not always -- an early
		// line can carry the streaming-time count (measured: 260 of 10336
		// ids across two days of transcripts, e.g. 4 then 135, the last
		// line always the largest), so the kept Record takes the maximum.
		// A line with no id is an older or foreign shape and is kept as is.
		// Dedupe here is per call; a message whose lines straddle two reads
		// (its lines land seconds apart, so most multi-line messages do --
		// kan-964's stored dispatch totals ran ~1.6x the transcript's) is
		// dropped across the boundary by Watcher.lastMessageID.
		// ponytail: that carry is in memory, so a daemon restart can still
		// count one message twice per transcript; persist it beside
		// harvest_offsets if that ever shows in the data.
		u := raw.Message.Usage
		var thinking int64
		if u.OutputTokensDetails != nil {
			thinking = u.OutputTokensDetails.ThinkingTokens
		}
		streaming := string(raw.Message.StopReason) == "null"
		if id := raw.Message.ID; id != "" {
			if i, ok := seen[id]; ok {
				kept := &out[i].Usage
				kept.OutputTokens = max(kept.OutputTokens, u.OutputTokens)
				kept.ThinkingTokens = max(kept.ThinkingTokens, thinking)
				kept.OutputUnmeasured = kept.OutputUnmeasured && streaming
				continue
			}
			seen[id] = len(out)
		}
		var (
			cache5m, cache1h int64
			splitKnown       bool
		)
		if u.CacheCreation != nil {
			splitKnown = true
			cache5m = u.CacheCreation.Ephemeral5mInputTokens
			cache1h = u.CacheCreation.Ephemeral1hInputTokens
		}
		out = append(out, Record{
			Timestamp:   ts,
			SessionID:   raw.SessionID,
			IsSidechain: raw.IsSidechain,
			Model:       raw.Message.Model,
			Effort:      raw.Effort,
			AgentID:     raw.AgentID,
			MessageID:   raw.Message.ID,
			Usage: Usage{
				InputTokens:              u.InputTokens,
				CacheCreationInputTokens: u.CacheCreationInputTokens,
				CacheCreation5mTokens:    cache5m,
				CacheCreation1hTokens:    cache1h,
				CacheSplitKnown:          splitKnown,
				CacheReadInputTokens:     u.CacheReadInputTokens,
				OutputTokens:             u.OutputTokens,
				ThinkingTokens:           thinking,
				OutputUnmeasured:         streaming,
				Speed:                    u.Speed,
			},
		})
	}
	return out
}

// CommandRecord is one recorded shell command found in a transcript,
// alongside the session it was recorded under -- exactly what KAN-172's
// session-token resolution needs (watcher.go) and nothing about token
// usage, which ParseAssistantRecords already covers separately from the
// same bytes. SessionID is the same top-level "sessionId" every Record
// also carries; Command is the Bash tool_use block's "input.command"
// field, read verbatim, before the shell ever expands it.
//
// Line is the command's own line index within the complete bytes it was
// parsed from (0-based, counting every line, not only ones that parse to
// something -- transcriptLines is the one numbering rule all three
// extraction passes share). KAN-322's pairing keys on time, not line
// order, so no production reader consumes Line yet; it is kept as the
// record of where an event sits in its file, which is what let the
// misnumbered-continue defect the review panel caught (a skipped
// lineIndex on a non-assistant line) surface at all.
type CommandRecord struct {
	SessionID string
	Command   string
	Line      int
	// Timestamp is the command line's own instant -- when the dispatcher
	// issued the command, the same write the daemon stamps the dispatch
	// row's started_at at (KAN-324). KAN-322's pairing uses it as the
	// begin event's time anchor, which is why a command whose line
	// carries no parsable timestamp can be a begin for session-token
	// matching but never pairs with a launch.
	Timestamp time.Time
}

// AgentLaunch is one async agent launch's tool result as KAN-322 reads it
// out of a parent transcript: a user-type line whose top-level
// "toolUseResult" object carries a non-empty "agentId" and the status
// "async_launched" (both confirmed against a live parent transcript
// before this parser was written, not assumed). SessionID is the
// dispatching session's own id and Line the launch line's index within
// the complete bytes, CommandRecord.Line's counterpart in the begin/launch
// pairing.
//
// AgentID is sent verbatim to whatever stores it -- never normalised,
// never invented. A harness that reports no id produces no launch at all,
// which is the ordinary case on two of the three supported harnesses and
// never an error.
type AgentLaunch struct {
	SessionID string
	AgentID   string
	Timestamp time.Time
	Line      int
	// LoopKey is the fix-loop dispatch key the launched prompt's own
	// `Key:` line names (loopKeyPattern), empty for any other launch. A
	// loop dispatch's begin is recorded by the PreToolUse hook
	// (flow-guard hook dispatch-tracker), never by a Bash command this
	// transcript carries, so no begin event exists to pair with: the key
	// names the row instead (KAN-967).
	LoopKey string
	// Key is launchKey of the launch: its prompt's column-0 Key: line when
	// it carries one (kan-1099 self-review, F12), else from its Agent-tool
	// description: the key prefix "task-<ids>-" for a task launch described "Task <ids>/<n>" or
	// "Tasks <ids>/<n>", otherwise the description's first
	// whitespace-delimited word, "" when it has none. **Every dispatch's
	// Agent-tool description** (skills/flow/implement.md) opens every
	// non-task row's description with its dispatch key and every task
	// row's with its task ids, so either form names the row the launch
	// belongs to.
	Key string
	// ToolUseID is the launching Agent call's id: a dispatch naming no key
	// is begun under "agent-<id>" (flow-guard hook dispatch-tracker, dtKey).
	ToolUseID string
}

// loopKeyPattern reads a fix-loop dispatch key off a launched prompt --
// the `Key: pipeline-fix-<k>-...` or `Key: self-review-...` line
// flow-guard hook dispatch-tracker admits and records the row under.
var loopKeyPattern = regexp.MustCompile(`(?m)^[ \t]*Key:[ \t]*((?:pipeline-fix|self-review)-\S+)[ \t]*$`)

// loopKey returns the fix-loop key prompt names, or "".
func loopKey(prompt string) string {
	if m := loopKeyPattern.FindStringSubmatch(prompt); m != nil {
		return m[1]
	}
	return ""
}

// launchStatus is the toolUseResult status that says a dispatch LAUNCHED
// here, measured against a real transcript. Filtered on explicitly: a
// resumed agent's result (a SendMessage continuation) shares its
// original's agent id, and stamping that id onto whatever begin command
// happens to precede the resume would attribute one dispatch's identity
// to another row.
const launchStatus = "async_launched"

// transcriptLines splits complete into its lines, each trimmed and
// paired with its 0-based index in the ORIGINAL line sequence -- blank
// lines keep their index, so every parser's Line field numbers the file
// the same way. complete always ends in a newline, so the final split
// element is the empty remainder and carries no index a caller can see.
func transcriptLines(complete []byte) (lines [][]byte) {
	raw := bytes.Split(complete, []byte("\n"))
	for _, line := range raw {
		lines = append(lines, bytes.TrimSpace(line))
	}
	return lines
}

// ParseCommandRecords decodes every Bash tool_use command found in
// complete's assistant lines. Unlike ParseAssistantRecords, it does not
// require the line to carry a "usage" object: a mark's session token must
// be discoverable from an assistant line even in the hypothetical case
// that line's usage is absent, since nothing about session-token
// resolution depends on token accounting. In the ordinary case both are
// read from the same
// bytes in the same pass (ReadNewRecords calls both), so this is not a
// second read of the file -- it is a second, independent extraction over
// bytes already in memory.
//
// A content block that is not a Bash tool_use, or whose input does not
// decode as {"command": "..."}, contributes nothing -- the same
// tolerance the rest of this package extends to a transcript format it
// only reads and never writes.
func ParseCommandRecords(complete []byte) []CommandRecord {
	var out []CommandRecord
	for lineIndex, line := range transcriptLines(complete) {
		if len(line) == 0 {
			continue
		}
		var raw rawLine
		if err := json.Unmarshal(line, &raw); err != nil {
			continue
		}
		if raw.Type != recordTypeAssistant || raw.Message == nil {
			continue
		}
		ts, _ := time.Parse(time.RFC3339Nano, raw.Timestamp)
		for _, block := range contentBlocks(raw.Message.Content) {
			if block.Type != "tool_use" || block.Name != "Bash" || len(block.Input) == 0 {
				continue
			}
			var input rawBashInput
			if err := json.Unmarshal(block.Input, &input); err != nil {
				continue
			}
			if input.Command == "" {
				continue
			}
			out = append(out, CommandRecord{SessionID: raw.SessionID, Command: input.Command, Line: lineIndex, Timestamp: ts})
		}
	}
	return out
}

// ParseAgentLaunches decodes every async agent launch found in complete's
// user lines into an AgentLaunch, in file order, its Line field numbering
// every line of complete the way ParseCommandRecords' does. A line that
// is not a user line, carries no toolUseResult, carries one whose status
// is not launchStatus or whose agentId is empty, or fails to decode as
// JSON at all, contributes nothing -- the same tolerance the rest of this
// package extends to a transcript format it only reads and never writes.
//
// This is KAN-322's extraction pass over the same bytes
// ParseAssistantRecords and ParseCommandRecords already read: the parent
// transcript records each launch's agent id in the tool result the
// harness returns at launch, so the daemon -- which reads that transcript
// anyway -- can capture the id instead of asking a dispatcher to type it
// by hand.
func ParseAgentLaunches(complete []byte) []AgentLaunch {
	var out []AgentLaunch
	for lineIndex, line := range transcriptLines(complete) {
		if len(line) == 0 {
			continue
		}
		var raw rawLine
		if err := json.Unmarshal(line, &raw); err != nil {
			continue
		}
		if raw.Type == "user" && raw.ToolUseResult != nil &&
			raw.ToolUseResult.AgentID != "" && raw.ToolUseResult.Status == launchStatus {
			ts, err := time.Parse(time.RFC3339Nano, raw.Timestamp)
			if err == nil {
				out = append(out, AgentLaunch{
					SessionID: raw.SessionID,
					AgentID:   raw.ToolUseResult.AgentID,
					Timestamp: ts,
					Line:      lineIndex,
					LoopKey:   loopKey(raw.ToolUseResult.Prompt),
					Key:       launchKey(raw.ToolUseResult.Description, raw.ToolUseResult.Prompt),
					ToolUseID: toolResultID(raw),
				})
			}
		}
	}
	return out
}

// toolResultID is the tool_use_id of raw's tool_result block, or "".
func toolResultID(raw rawLine) string {
	if raw.Message == nil {
		return ""
	}
	for _, b := range contentBlocks(raw.Message.Content) {
		if b.Type == "tool_result" {
			return b.ToolUseID
		}
	}
	return ""
}

// taskDescriptionRE matches a task launch's description, "Task 13/13 (...)"
// or "Tasks 2+3+5/12 (...)", capturing its task ids.
var taskDescriptionRE = regexp.MustCompile(`^Tasks? (\d+(?:\+\d+)*)/\d+(?:\s|$)`)

// promptKeyLineRE is a prompt's column-0 `Key:` line, the one
// flow-guard hook dispatch-tracker begins the row under.
var promptKeyLineRE = regexp.MustCompile(`(?m)^Key:[ \t]*(\S+)[ \t]*$`)

// launchKey returns the dispatch key, or key prefix ending in "-", a
// launch names (AgentLaunch.Key): its prompt's column-0 Key: line first, so
// the hook and the harvester name one row -- a "Tasks <ids>/<n>"
// description naming a task the Key: row lacks left that row agentless
// (kan-1099 self-review, F12) -- else its description's.
func launchKey(description, prompt string) string {
	if m := promptKeyLineRE.FindStringSubmatch(prompt); m != nil {
		return m[1]
	}
	if m := taskDescriptionRE.FindStringSubmatch(description); m != nil {
		return "task-" + m[1] + "-"
	}
	// A planner's Explore or Plan agent names its own row anywhere in its
	// description, often behind the planner's plan-<n> prefix (kan-1061).
	for _, w := range strings.Fields(description) {
		if planningAgentKeyRE.MatchString(w) {
			return w
		}
	}
	return firstWord(description)
}

// planningAgentKeyRE is a planner's Explore or Plan agent row key
// (the retired brainstorm planner's explore-<n>|design-<n>; the planner of
// skills/flow/plan.md dispatches none).
var planningAgentKeyRE = regexp.MustCompile(`^(?:explore|design)-\d+$`)

// firstWord returns s's first whitespace-delimited word, or "".
func firstWord(s string) string {
	if f := strings.Fields(s); len(f) > 0 {
		return f[0]
	}
	return ""
}

// Batch is one transcript read's results: the token records and Bash
// commands KAN-172's session-token resolution reads, KAN-322's agent
// launches, the dispatch attempts that demonstrably failed (a denied or
// errored Agent/Task tool result, whose begin must never claim a later
// launch), and the agent tool_use ids still unresolved by any result --
// the set a caller carries into the next read so a denial landing in a
// later batch can still be joined to its tool call.
type Batch struct {
	Records   []Record
	Commands  []CommandRecord
	Launches  []AgentLaunch
	Denials   []time.Time
	OpenCalls []string
	NewOffset int64
}

// agentToolNames are the tool names whose tool_use dispatches a subagent,
// confirmed against real Claude Code transcripts ("Agent", and "Task",
// its historical name). Extend only with a transcript sample.
var agentToolNames = []string{"Agent", "Task"}

// ParseDispatchEvents decodes the dispatch-attempt facts from complete:
// every async agent launch (ParseAgentLaunches' own extraction, returned
// separately by ReadNewRecords), every denied or failed one -- a
// tool_result carrying is_error whose tool_use_id names an
// agentToolNames tool call, resolved within this batch or against
// openAgentCalls carried from the previous read -- and the agent tool_use
// ids no result in this batch resolved (stillOpen), which the caller
// carries forward so a straddled call can still be joined.
//
// A denial is the fact that a begin's dispatch never launched: the
// watcher uses it to retire the pending begin, so a begin whose launch
// was denied can never claim a later dispatch's agent id. Only
// agent-named tool calls count -- a denied Bash call says nothing about
// any dispatch.
func ParseDispatchEvents(complete []byte, openAgentCalls map[string]bool) (denials []time.Time, stillOpen []string) {
	open := make(map[string]bool, len(openAgentCalls)+8)
	for id, isAgent := range openAgentCalls {
		if isAgent {
			open[id] = true
		}
	}
	for _, line := range transcriptLines(complete) {
		if len(line) == 0 {
			continue
		}
		var raw rawLine
		if err := json.Unmarshal(line, &raw); err != nil {
			continue
		}
		switch raw.Type {
		case recordTypeAssistant:
			if raw.Message == nil {
				break
			}
			for _, block := range contentBlocks(raw.Message.Content) {
				if block.Type != "tool_use" || block.ID == "" || !slices.Contains(agentToolNames, block.Name) {
					continue
				}
				open[block.ID] = true
			}
		case "user":
			if raw.Message == nil {
				break
			}
			for _, block := range contentBlocks(raw.Message.Content) {
				if block.Type != "tool_result" || block.ToolUseID == "" {
					continue
				}
				if _, known := open[block.ToolUseID]; !known {
					continue
				}
				delete(open, block.ToolUseID)
				if !block.IsError {
					continue
				}
				if ts, err := time.Parse(time.RFC3339Nano, raw.Timestamp); err == nil {
					denials = append(denials, ts)
				}
			}
		}
	}
	for id := range open {
		stillOpen = append(stillOpen, id)
	}
	sort.Strings(stillOpen)
	return denials, stillOpen
}

// ReadNewRecords reads path from offset to EOF, splits off any partial
// trailing line (SplitCompleteLines), parses the assistant records, the
// Bash commands, the agent launches and the dispatch-attempt facts found
// in the complete portion, and returns them as a Batch alongside the byte
// offset a caller should persist as "consumed" --
// offset + len(complete), never len(raw): a partial final line must
// never be counted as read, or a restart that catches it mid-write would
// skip the rest of that same line forever once the writer finishes it.
//
// commands is read from the same complete bytes as records, in the same
// call -- this is the one place a caller (Watcher.RunOnce) reads a
// transcript's newly-arrived bytes, so session-token resolution
// (KAN-172, task 2) rides on that read rather than scanning the file, or
// the transcripts root, a second time.
//
// A file shorter than offset (rotated or truncated out from under the
// watcher) is reported via ErrOffsetBeyondEOF rather than silently
// reread from 0, which would double-count everything already attributed
// from it under the old identity.
//
// ReadAllCommands (below) is a deliberate second reader of this same
// file, added by task 6.2 (tasks.md) for exactly one caller that must
// look at commands, and only commands, from bytes this offset-tracked
// read has already passed -- see its own doc comment for why that does
// not reopen the "second scan" this comment otherwise still holds true
// against.
func ReadNewRecords(path string, offset int64, openAgentCalls map[string]bool) (Batch, error) {
	f, err := openAt(path, offset)
	if err != nil {
		return Batch{NewOffset: offset}, err
	}
	defer f.Close()

	raw, err := io.ReadAll(f)
	if err != nil {
		return Batch{NewOffset: offset}, fmt.Errorf("harvest: read %s from offset %d: %w", path, offset, err)
	}

	complete, _ := SplitCompleteLines(raw)
	denials, stillOpen := ParseDispatchEvents(complete, openAgentCalls)
	return Batch{
		Records:   ParseTranscriptRecords(complete),
		Commands:  ParseCommandRecords(complete),
		Launches:  ParseAgentLaunches(complete),
		Denials:   denials,
		OpenCalls: stillOpen,
		NewOffset: offset + int64(len(complete)),
	}, nil
}

// ParseTranscriptRecords is every Record a Claude transcript's complete
// lines yield -- its assistant usage records, then its signal records. It is
// the one parse ReadNewRecords and the Claude Source's Parse share, so the
// watcher and Watcher.BackfillStageGaps cannot read the same bytes two ways.
func ParseTranscriptRecords(complete []byte) []Record {
	return append(ParseAssistantRecords(complete), ParseSignalRecords(complete)...)
}

// ReadAllCommands reads path from byte 0 to its current EOF and returns
// every Bash command found in it -- entirely independent of any offset a
// caller has committed, and computing no Record (no usage) at all, ever
// (task 6.2, tasks.md, "bind a retried token by scanning, not by waiting
// for new bytes").
//
// It exists for exactly one caller: Watcher's retried-give-up scan
// (watcher.go, scanRetriedTokens), which must be able to look for a mark
// carrying a persisted give-up's token in bytes harvest_offsets has
// already read past -- kan-302's own measured state, a transcript whose
// committed offset already equals its full length, so ReadNewRecords from
// that offset forever returns nothing new to look at. A retry built on
// ReadNewRecords(path, 0) instead would also re-derive that whole
// region's usage Records, which is exactly the shape of mistake that
// tempts a caller into re-attributing them a second time. This function
// makes that mistake structurally unavailable: it has no Record to hand
// back in the first place, so there is nothing here a caller could
// attribute even by accident, and it neither reads nor advances
// harvest_offsets for path -- the property this whole task exists to
// keep (task 6.2's own "never re-attribute usage").
func ReadAllCommands(path string) ([]CommandRecord, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("harvest: open %s: %w", path, err)
	}
	defer f.Close()

	raw, err := io.ReadAll(f)
	if err != nil {
		return nil, fmt.Errorf("harvest: read %s: %w", path, err)
	}

	complete, _ := SplitCompleteLines(raw)
	return ParseCommandRecords(complete), nil
}

// DispatchMeta is a subagent dispatch's own descriptors, read from its
// transcript's sibling agent-<id>.meta.json sidecar (KAN-201) -- exactly
// the four fields this package's consumers need, named as the JSON keys
// themselves are named (confirmed against a real meta file during
// planning, tasks.md's "Facts this plan rests on"). Every other key that
// file carries (toolUseId, and whatever else a future harness adds) is
// simply never named here, the same tolerance rawLine's own doc comment
// commits to for the transcript format itself.
type DispatchMeta struct {
	AgentType   string `json:"agentType"`
	Description string `json:"description"`
	Model       string `json:"model"`
	SpawnDepth  int    `json:"spawnDepth"`
}

// subagentsDirName is the fixed parent directory name every subagent
// transcript lives under -- .../subagents/agent-<id>.jsonl -- confirmed
// against a real transcript tree during planning, not assumed.
const subagentsDirName = "subagents"

// AgentTranscriptEnd answers the latest record instant of agentID's own
// transcript under root -- Claude Code's <project>/<session>/subagents/
// agent-<id>.jsonl -- the instant the agent last wrote, which is when it
// finished once its report exists. found is false where no such file, or
// no timestamped line in it, exists.
func AgentTranscriptEnd(root, agentID string) (end time.Time, found bool, err error) {
	raw, found, err := readAgentTranscript(root, agentID)
	if !found {
		return time.Time{}, false, err
	}
	found = false
	for line := range bytes.Lines(raw) {
		var rec struct {
			Timestamp time.Time `json:"timestamp"`
		}
		if json.Unmarshal(line, &rec) == nil && rec.Timestamp.After(end) {
			end, found = rec.Timestamp, true
		}
	}
	return end, found, nil
}

// readAgentTranscript reads agentID's own transcript under root; found is
// false where no such file exists.
func readAgentTranscript(root, agentID string) (raw []byte, found bool, err error) {
	paths, err := filepath.Glob(filepath.Join(root, "*", "*", subagentsDirName, "agent-"+agentID+".jsonl"))
	if err != nil || len(paths) == 0 {
		return nil, false, err
	}
	raw, err = os.ReadFile(paths[0])
	return raw, err == nil, err
}

// ReadDispatchMeta reads the sidecar meta file alongside transcriptPath
// and returns that dispatch's descriptors. It reports false, never an
// error, in every case a dispatch's tokens must still be attributable
// without them: transcriptPath's parent directory is not named
// "subagents" (checked first, and returned without touching the
// filesystem at all -- a main-session transcript is never a dispatch and
// this package must not go looking for a sidecar next to it), the
// sidecar is absent, or the sidecar's content fails to decode as JSON.
// This mirrors ParseAssistantRecords' own tolerance for a format this
// package only ever reads.
func ReadDispatchMeta(transcriptPath string) (DispatchMeta, bool) {
	if filepath.Base(filepath.Dir(transcriptPath)) != subagentsDirName {
		return DispatchMeta{}, false
	}

	metaPath := strings.TrimSuffix(transcriptPath, ".jsonl") + ".meta.json"
	data, err := os.ReadFile(metaPath)
	if err != nil {
		return DispatchMeta{}, false
	}

	var meta DispatchMeta
	if err := json.Unmarshal(data, &meta); err != nil {
		return DispatchMeta{}, false
	}
	return meta, true
}

// IsAgentTranscriptPath reports whether path is a per-agent subagent
// transcript (.../subagents/agent-<id>.jsonl) -- the same directory rule
// ReadDispatchMeta applies, exported for the watcher's batch routing
// (kan-357): a batch read from such a file names its own dispatch, so it
// is credited by the file's agentId instead of being offered to the
// window-inference pass. The path name is the authority here rather than
// the records' agentId field, because it is what exists even for a batch
// carrying no records at all.
func IsAgentTranscriptPath(transcriptPath string) bool {
	return filepath.Base(filepath.Dir(transcriptPath)) == subagentsDirName
}

// AgentIDFromTranscriptPath returns the agentId a per-agent transcript's
// file name carries -- the <id> in agent-<id>.jsonl -- and whether path
// is an agent transcript at all. It is the dispatch resolution for a
// batch whose source file names its own agent, needing no per-record
// field to survive.
func AgentIDFromTranscriptPath(transcriptPath string) (string, bool) {
	if !IsAgentTranscriptPath(transcriptPath) {
		return "", false
	}
	name := strings.TrimSuffix(filepath.Base(transcriptPath), ".jsonl")
	const prefix = "agent-"
	if !strings.HasPrefix(name, prefix) {
		return "", false
	}
	id := strings.TrimPrefix(name, prefix)
	if id == "" {
		return "", false
	}
	return id, true
}

// openAt opens path and seeks to offset, checking first that offset does
// not exceed the file's current size (ErrOffsetBeyondEOF).
func openAt(path string, offset int64) (*os.File, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("harvest: open %s: %w", path, err)
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("harvest: stat %s: %w", path, err)
	}
	if offset > info.Size() {
		_ = f.Close()
		return nil, fmt.Errorf("%w: %s has %d bytes, offset is %d", ErrOffsetBeyondEOF, path, info.Size(), offset)
	}
	if offset > 0 {
		if _, err := f.Seek(offset, io.SeekStart); err != nil {
			_ = f.Close()
			return nil, fmt.Errorf("harvest: seek %s to %d: %w", path, offset, err)
		}
	}
	return f, nil
}
