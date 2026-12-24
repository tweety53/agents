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
type Usage struct {
	InputTokens              int64
	CacheCreationInputTokens int64
	CacheCreation5mTokens    int64
	CacheCreation1hTokens    int64
	CacheSplitKnown          bool
	CacheReadInputTokens     int64
	// OutputTokens is the largest count the message's lines recorded. A
	// subagent transcript writes only stream-start usage ("stop_reason":
	// null), as does a main-session reply the operator cut off, so for those
	// it can run below the message's true output; it is priced as recorded.
	OutputTokens   int64
	ThinkingTokens int64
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
// AgentID is the line's own "agentId" field -- present on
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
	// EffortServed marks a sidechain record whose Effort is the agent's
	// own served effort -- an Antigravity child's model suffix, the only
	// place its effort is ever written -- so its dispatch row takes it.
	EffortServed bool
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
}

// rawToolUseResult is a user line's top-level "toolUseResult" object, the
// minimal shape launch detection reads. Every other key that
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
// denied begins claimed later launches.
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
	ID      string          `json:"id"`
	Model   string          `json:"model"`
	Usage   *rawUsage       `json:"usage"`
	Content json.RawMessage `json:"content"`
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

// rawContentBlock is the minimal shape the parsers need from one
// entry of message.content -- a tool call or its result. Every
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

// rawBashInput is the command text of a Bash tool_use block's "input".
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
// A transcript is being appended to by a live harness while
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
// rather than treated as fatal: a transcript line is written by the harness
// across versions this package does not control, so a shape it does not
// recognise is exactly the "must be tolerated" case these instructions
// call out, not a corruption signal. A record whose timestamp fails to
// parse as RFC 3339 is skipped for the same reason: it cannot be
// attributed to any window without a timestamp, so keeping it would only
// ever produce a zero-value time that silently sorted into whichever
// window happened to start at the Unix epoch.
func ParseAssistantRecords(complete []byte) []Record {
	return assistantRecords(decodeLines(complete))
}

// assistantRecords is ParseAssistantRecords over lines decodeLines already read.
func assistantRecords(lines []decodedLine) []Record {
	var out []Record
	seen := map[string]int{} // message.id -> its Record's index in out
	for _, d := range lines {
		raw := d.raw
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
		// (its lines land seconds apart, so most multi-line messages do) is
		// dropped across the boundary by Watcher.lastMessageID.
		// ponytail: that carry is in memory, so a daemon restart can still
		// count one message twice per transcript; persist it beside
		// harvest_offsets if that ever shows in the data.
		u := raw.Message.Usage
		var thinking int64
		if u.OutputTokensDetails != nil {
			thinking = u.OutputTokensDetails.ThinkingTokens
		}
		if id := raw.Message.ID; id != "" {
			if i, ok := seen[id]; ok {
				kept := &out[i].Usage
				kept.OutputTokens = max(kept.OutputTokens, u.OutputTokens)
				kept.ThinkingTokens = max(kept.ThinkingTokens, thinking)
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
				Speed:                    u.Speed,
			},
		})
	}
	return out
}

// AgentLaunch is one async agent launch's tool result as the watcher reads it
// out of a parent transcript: a user-type line whose top-level
// "toolUseResult" object carries a non-empty "agentId" and the status
// "async_launched" (both confirmed against a live parent transcript
// before this parser was written, not assumed). SessionID is the
// dispatching session's own id and Line the launch line's index within
// the complete bytes.
//
// AgentID is sent verbatim to whatever stores it -- never normalised,
// never invented. A harness that reports no id produces no launch at all,
// which is the ordinary case on two of the three supported harnesses and
// never an error.
type AgentLaunch struct {
	SessionID string
	AgentID   string
	Line      int
	// LoopKey is the fix-loop dispatch key the launched prompt's own
	// `Key:` line names (loopKeyPattern), empty for any other launch. A
	// loop dispatch's begin is recorded by the PreToolUse hook
	// (flow-guard hook dispatch-tracker), never by a Bash command this
	// transcript carries, so no begin event exists to pair with: the key
	// names the row instead.
	LoopKey string
	// Key is launchKey of the launch: its prompt's column-0 Key: line when
	// it carries one, else from its Agent-tool
	// description: the key prefix "task-<id>-" for a task launch described "Task <id>/<n>" (or,
	// in stored historical transcripts of task groups, "Tasks <ids>/<n>"), otherwise the description's first
	// whitespace-delimited word, "" when it has none. A dispatcher opens every
	// non-task row's description with its dispatch key and every task
	// row's with its task ids, so either form names the row the launch
	// belongs to.
	Key string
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

// decodedLine is one transcript line decoded once: its position among
// complete's lines, the decoded line, and its message's content blocks.
type decodedLine struct {
	index  int
	raw    rawLine
	blocks []rawContentBlock
}

// decodeLines unmarshals each non-blank line of complete once, for every
// parser a read runs; a line that fails to decode contributes nothing.
func decodeLines(complete []byte) []decodedLine {
	var out []decodedLine
	for i, line := range transcriptLines(complete) {
		if len(line) == 0 {
			continue
		}
		var raw rawLine
		if err := json.Unmarshal(line, &raw); err != nil {
			continue
		}
		d := decodedLine{index: i, raw: raw}
		if raw.Message != nil {
			d.blocks = contentBlocks(raw.Message.Content)
		}
		out = append(out, d)
	}
	return out
}

// ParseAgentLaunches decodes every async agent launch found in complete's
// user lines into an AgentLaunch, in file order, its Line field numbering
// every line of complete, blank ones included. A line that
// is not a user line, carries no toolUseResult, carries one whose status
// is not launchStatus or whose agentId is empty, or fails to decode as
// JSON at all, contributes nothing -- the same tolerance the rest of this
// package extends to a transcript format it only reads and never writes.
//
// The parent
// transcript records each launch's agent id in the tool result the
// harness returns at launch, so the daemon -- which reads that transcript
// anyway -- can capture the id instead of asking a dispatcher to type it
// by hand.
func ParseAgentLaunches(complete []byte) []AgentLaunch {
	return agentLaunches(decodeLines(complete))
}

// agentLaunches is ParseAgentLaunches over lines decodeLines already read.
func agentLaunches(lines []decodedLine) []AgentLaunch {
	var out []AgentLaunch
	for _, d := range lines {
		raw, lineIndex := d.raw, d.index
		if raw.Type == "user" && raw.ToolUseResult != nil &&
			raw.ToolUseResult.AgentID != "" && raw.ToolUseResult.Status == launchStatus {
			out = append(out, AgentLaunch{
				SessionID: raw.SessionID,
				AgentID:   raw.ToolUseResult.AgentID,
				Line:      lineIndex,
				LoopKey:   loopKey(raw.ToolUseResult.Prompt),
				Key:       launchKey(raw.ToolUseResult.Description, raw.ToolUseResult.Prompt),
			})
		}
	}
	return out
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
// -- else its description's.
func launchKey(description, prompt string) string {
	if m := promptKeyLineRE.FindStringSubmatch(prompt); m != nil {
		return m[1]
	}
	if m := taskDescriptionRE.FindStringSubmatch(description); m != nil {
		return "task-" + m[1] + "-"
	}
	// A planner's Explore or Plan agent names its own row anywhere in its
	// description, often behind the planner's plan-<n> prefix.
	for _, w := range strings.Fields(description) {
		if planningAgentKeyRE.MatchString(w) {
			return w
		}
	}
	return firstWord(description)
}

// planningAgentKeyRE is a planner's Explore or Plan agent row key
// (the retired brainstorm planner's explore-<n>|design-<n>; the current
// planner dispatches none).
var planningAgentKeyRE = regexp.MustCompile(`^(?:explore|design)-\d+$`)

// firstWord returns s's first whitespace-delimited word, or "".
func firstWord(s string) string {
	if f := strings.Fields(s); len(f) > 0 {
		return f[0]
	}
	return ""
}

// Batch is one transcript read's results: the token and signal records and
// the agent launches.
type Batch struct {
	Records  []Record
	Launches []AgentLaunch
	// AgentEnd and AgentActive are an Antigravity conversation's agent
	// finishing, or acting after it finished, in this batch
	// (antigravityAgentState); zero when it did neither.
	AgentEnd    time.Time
	AgentActive time.Time
	// AgInvokes and AgCreated are an Antigravity conversation's
	// invoke_subagent keys and created subagents' conversation ids, in
	// transcript order (parseAntigravityComplete).
	AgInvokes []agInvoke
	AgCreated []string
	NewOffset int64
}

// ReadNewRecords reads path from offset to EOF, splits off any partial
// trailing line (SplitCompleteLines), decodes each complete line once, and
// returns the assistant and signal records and agent launches found in it as a Batch alongside the byte offset a
// caller should persist as "consumed" -- offset + len(complete), never
// len(raw): a partial final line must never be counted as read, or a restart
// that catches it mid-write would skip the rest of that same line forever
// once the writer finishes it.
//
// A file shorter than offset (rotated or truncated out from under the
// watcher) is reported via ErrOffsetBeyondEOF rather than silently
// reread from 0, which would double-count everything already attributed
// from it under the old identity.
func ReadNewRecords(path string, offset int64) (Batch, error) {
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
	lines := decodeLines(complete)
	return Batch{
		Records:   append(assistantRecords(lines), signalRecords(lines)...),
		Launches:  agentLaunches(lines),
		NewOffset: offset + int64(len(complete)),
	}, nil
}

// DispatchMeta is a subagent dispatch's own descriptors, read from its
// transcript's sibling agent-<id>.meta.json sidecar -- exactly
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
// : a batch read from such a file names its own dispatch, so it
// is credited by the file's agentId. The path name is the authority here rather than
// the records' agentId field, because it is what exists even for a batch
// carrying no records at all.
func IsAgentTranscriptPath(transcriptPath string) bool {
	return filepath.Base(filepath.Dir(transcriptPath)) == subagentsDirName
}

// AgentTranscriptPath is agentID's own transcript under root (the file
// AgentToolCalls reads), looked for under session's directory when session
// is known; found is false where none exists.
func AgentTranscriptPath(root, session, agentID string) (path string, found bool, err error) {
	dir := "*"
	if session != "" {
		dir = session
	}
	paths, err := filepath.Glob(filepath.Join(root, "*", dir, subagentsDirName, "agent-"+agentID+".jsonl"))
	if err != nil || len(paths) == 0 {
		return "", false, err
	}
	return paths[0], true, nil
}

// SessionTranscriptPath is session's own transcript, <session>.jsonl under
// root; found is false where none exists.
func SessionTranscriptPath(root, session string) (path string, found bool, err error) {
	paths, err := filepath.Glob(filepath.Join(root, "*", session+".jsonl"))
	if err != nil || len(paths) == 0 {
		return "", false, err
	}
	return paths[0], true, nil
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
