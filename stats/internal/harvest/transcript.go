// Package harvest turns Claude Code's session transcripts into token, model and
// effort metrics: it parses them, attributes each assistant message to a stage
// window, and commits the deltas atomically with the consumed byte offset. It
// never imports internal/store: it depends on consumer-defined interfaces, so
// it is testable without PostgreSQL.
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

// recordTypeAssistant is the one top-level "type" usage is read from. The set
// of other types is open and each is tolerated, never an error.
const recordTypeAssistant = "assistant"

// Usage is one assistant message's "usage" object. An absent key is a measured
// zero. CacheCreationInputTokens is the collapsed total; the 5m and 1h fields
// split it by rate. CacheSplitKnown is false when the line carried no split
// object, so that store.Store.Price does not guess a rate.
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
	// Speed is the message's "speed" field: "standard", "fast" or "" when
	// absent. Fast mode is priced at a higher rate, so it must reach pricing.
	Speed string
}

// Record is what this package extracts from a transcript line. AgentID is the
// line's "agentId", present on every line of a subagent's transcript and empty,
// never a placeholder, on a parent-session line.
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

// rawLine and its nested types are the minimal decode shape. Other fields are
// dropped, and DisallowUnknownFields is deliberately not used: the format is
// external and unversioned.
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
// resolvedModel, and whatever else a harness adds) is never named here.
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
// compaction actually cost, confirmed against a live transcript.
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

// contentBlocks decodes a message's "content" into its blocks. A plain string
// content (a synthetic user prompt line) has none and yields nil.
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

// rawContentBlock is the minimal shape of one message.content entry, a tool
// call or its result; other block shapes are ignored.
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

// rawCacheCreation is usage.cache_creation, present only when the harness
// recorded the rate split. It sits alongside the collapsed
// cache_creation_input_tokens total, not instead of it.
type rawCacheCreation struct {
	Ephemeral5mInputTokens int64 `json:"ephemeral_5m_input_tokens"`
	Ephemeral1hInputTokens int64 `json:"ephemeral_1h_input_tokens"`
}

// SplitCompleteLines splits raw after its last newline; only complete is parsed.
// The tail is a line a live writer has not finished: it is never counted as
// consumed, so the next read picks it up whole.
func SplitCompleteLines(raw []byte) (complete, tail []byte) {
	idx := bytes.LastIndexByte(raw, '\n')
	if idx < 0 {
		return nil, raw
	}
	return raw[:idx+1], raw[idx+1:]
}

// ParseAssistantRecords returns, in file order, one Record per message.id rather
// than per line, carrying the largest output and thinking counts of its lines.
// Lines of another type, undecodable lines and timestamps that are not RFC 3339
// are skipped, never fatal.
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

		// An API response is one line per content block, repeating message.id and
		// usage, but an early line can carry a smaller output count: keep the
		// maximum. Watcher.lastMessageID drops a message straddling two reads.
		// ponytail: that carry is in memory, so a daemon restart can count one
		// message twice per transcript; persist it beside harvest_offsets if it shows.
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

// AgentLaunch is one async agent launch read from a parent transcript's tool
// result. Line is the launch line's index within the complete bytes. AgentID is
// stored verbatim, and a harness that reports none produces no launch.
type AgentLaunch struct {
	SessionID string
	AgentID   string
	Line      int
	// LoopKey is the fix-loop dispatch key from the prompt's `Key:` line, empty
	// otherwise. The PreToolUse hook records that begin, so the transcript has no
	// begin event to pair with and the key names the row.
	LoopKey string
	// Key is launchKey of the launch: its prompt's column-0 Key: line, else
	// "task-<id>-" for a description "Task <id>/<n>" (or the historical
	// "Tasks <ids>/<n>"), else the description's first word, "" when none.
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

// launchStatus marks a dispatch launched here. A resumed agent's result shares
// the original's agent id, and stamping it would give another row that identity.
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

// ParseAgentLaunches returns every async agent launch in complete's user lines,
// in file order; Line counts every line, blank ones included. Anything else,
// including a status other than launchStatus or an empty agentId, adds nothing.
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

// taskDescriptionRE matches a task launch's description, "Task <id>/<n> (...)"
// or "Tasks <id>+<id>/<n> (...)", capturing its task ids.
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

// ReadNewRecords parses path from offset to EOF. The returned offset is
// offset + len(complete), never len(raw), or a restart mid-write would skip that
// line for good. A file shorter than offset is ErrOffsetBeyondEOF, not a reread
// from 0 that would double-count.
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

// DispatchMeta is a dispatch's descriptors, read from its transcript's
// agent-<id>.meta.json sidecar; other keys are ignored.
type DispatchMeta struct {
	AgentType   string `json:"agentType"`
	Description string `json:"description"`
	Model       string `json:"model"`
	SpawnDepth  int    `json:"spawnDepth"`
}

// subagentsDirName is the fixed parent directory name every subagent
// transcript lives under -- .../subagents/agent-<id>.jsonl -- confirmed
// against a real transcript tree.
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

// ReadDispatchMeta reads transcriptPath's meta sidecar. It reports false, never
// an error, when the parent directory is not "subagents" (checked before
// touching the filesystem) or the sidecar is absent or not valid JSON, so the
// tokens are still attributed.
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

// IsAgentTranscriptPath reports whether path is a subagent transcript
// (.../subagents/agent-<id>.jsonl). The watcher routes on the path, not the
// records' agentId, because it exists even for a batch with no records.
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
