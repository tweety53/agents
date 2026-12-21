package harvest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// DefaultAntigravityRootEnv, when set, overrides DefaultAntigravityRoot.
const DefaultAntigravityRootEnv = "FLOW_ANTIGRAVITY_TRANSCRIPTS_DIR"

// DefaultAntigravityRoot returns the directory Antigravity CLI writes session
// transcripts under (`~/.gemini/antigravity-cli/brain`). When
// FLOW_ANTIGRAVITY_TRANSCRIPTS_DIR is set, that path wins; when only
// FLOW_TRANSCRIPTS_DIR is set (an isolated Claude-only test), returns "" so
// the test never scans the host's real Antigravity transcripts.
func DefaultAntigravityRoot() (string, error) {
	if v := os.Getenv(DefaultAntigravityRootEnv); v != "" {
		return v, nil
	}
	if os.Getenv(DefaultTranscriptsRootEnv) != "" {
		return "", nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("harvest: resolve home directory: %w", err)
	}
	return filepath.Join(home, ".gemini", "antigravity-cli", "brain"), nil
}

// NewAntigravitySource builds a harvest Source over an Antigravity CLI brain
// root (~/.gemini/antigravity-cli/brain). Only `transcript.jsonl` files are
// matched (never `transcript_full.jsonl`, which repeats the exact same turns).
func NewAntigravitySource(root string) Source {
	return Source{
		Root:        root,
		Match:       func(path string) bool { return filepath.Base(path) == "transcript.jsonl" },
		ReadNew:     ReadNewAntigravityRecords,
		Antigravity: true,
	}
}

// antigravitySessionID extracts the conversation UUID from an Antigravity
// transcript path (`<root>/<conversation-id>/.system_generated/logs/transcript.jsonl`).
func antigravitySessionID(path string) string {
	dir := filepath.Dir(path)
	for i := 0; i < 4; i++ {
		if filepath.Base(dir) == ".system_generated" {
			return filepath.Base(filepath.Dir(dir))
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return filepath.Base(filepath.Dir(path))
}

// isAntigravityTranscriptPath reports whether path is an Antigravity CLI
// transcript (`<root>/<conversation-id>/.system_generated/logs/transcript.jsonl`).
func isAntigravityTranscriptPath(path string) bool {
	if filepath.Base(path) != "transcript.jsonl" {
		return false
	}
	logsDir := filepath.Dir(path)
	return filepath.Base(logsDir) == "logs" && filepath.Base(filepath.Dir(logsDir)) == ".system_generated"
}

// antigravitySiblingPath maps a parent Antigravity transcript path to another
// conversation's transcript under the same brain root.
func antigravitySiblingPath(parentPath, convID string) string {
	// <root>/<parent-id>/.system_generated/logs/transcript.jsonl -> <root>/<convID>/.system_generated/logs/transcript.jsonl
	root := filepath.Dir(filepath.Dir(filepath.Dir(filepath.Dir(parentPath))))
	return filepath.Join(root, convID, ".system_generated", "logs", "transcript.jsonl")
}

type agLine struct {
	StepIndex       int          `json:"step_index"`
	Source          string       `json:"source"`
	Type            string       `json:"type"`
	CreatedAt       string       `json:"created_at"`
	Model           string       `json:"model"`
	InputTokens     int64        `json:"input_tokens"`
	CacheReadTokens int64        `json:"cache_read_tokens"`
	OutputTokens    int64        `json:"output_tokens"`
	Content         string       `json:"content"`
	ToolCalls       []agToolCall `json:"tool_calls"`
}

type agToolCall struct {
	Name string         `json:"name"`
	Args map[string]any `json:"args"`
}

var (
	agSubagentConvID = regexp.MustCompile(`"conversationId"\s*:\s*"([0-9a-fA-F-]+)"`)
	agPromptKeyLine  = regexp.MustCompile(`(?m)^Key:[ \t]*(\S+)[ \t]*$`)
	// agEscapedKeyLine is agPromptKeyLine inside a JSON string not yet
	// decoded: each newline is the two bytes \n.
	agEscapedKeyLine = regexp.MustCompile(`\\nKey:[ \t]*([^\s\\"]+)`)
)

func unquoteAgArg(v any) string {
	s, _ := v.(string)
	s = strings.TrimSpace(s)
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		if uq, err := strconv.Unquote(s); err == nil {
			s = strings.TrimSpace(uq)
		}
	}
	return s
}

// agInvoke is an invoke_subagent call's dispatch key. fromPrompt marks a
// key its prompt's Key line names -- the line its child's transcript opens
// with, so only that child ever claims it.
type agInvoke struct {
	key        string
	fromPrompt bool
}

func agInvokeKey(args map[string]any) agInvoke {
	if prompt := unquoteAgArg(args["Prompt"]); prompt != "" {
		if m := agPromptKeyLine.FindStringSubmatch(prompt); m != nil {
			return agInvoke{key: m[1], fromPrompt: true}
		}
	}
	if role := unquoteAgArg(args["Role"]); role != "" {
		if fields := strings.Fields(role); len(fields) > 0 {
			return agInvoke{key: fields[0]}
		}
	}
	return agInvoke{}
}

// splitAntigravityModelEffort separates an Antigravity transcript's trailing
// effort suffix (`gemini-4-neon-medium` → `gemini-4-neon`, `medium`) and
// strips internal `-tiered` suffixes (`gemini-4-hydrogen-tiered-high` →
// `gemini-4-hydrogen`, `high`) so the canonical model id matches pricing.
func splitAntigravityModelEffort(raw string) (model, effort string) {
	m := strings.ToLower(strings.TrimSpace(raw))
	for _, suf := range []string{"-minimal", "-low", "-medium", "-xhigh", "-high", "-max"} {
		if base, ok := strings.CutSuffix(m, suf); ok && base != "" {
			m = base
			effort = strings.TrimPrefix(suf, "-")
			break
		}
	}
	m = strings.TrimSuffix(m, "-tiered")
	return m, effort
}

// parseAntigravityComplete reads complete's usage records and commands,
// and, in order, the keys of its invoke_subagent calls and the conversation
// ids of the subagents it created. Pairing the two is the Watcher's
// (resolveAntigravityLaunches): a child's key is only certain once its own
// transcript can be read, which is often after its "Created" line.
func parseAntigravityComplete(complete []byte, sessionID string) ([]Record, []CommandRecord, []agInvoke, []string) {
	var records []Record
	var cmds []CommandRecord
	var invokes []agInvoke
	var created []string
	start := 0
	for start < len(complete) {
		idx := bytes.IndexByte(complete[start:], '\n')
		if idx < 0 {
			break
		}
		end := start + idx + 1
		line := bytes.TrimSpace(complete[start:end])
		start = end
		if len(line) == 0 {
			continue
		}
		var raw agLine
		if err := json.Unmarshal(line, &raw); err != nil {
			continue
		}
		if raw.Type == "GENERIC" {
			if strings.Contains(raw.Content, "Created the following subagent:") {
				if m := agSubagentConvID.FindStringSubmatch(raw.Content); m != nil {
					created = append(created, m[1])
				}
			}
			continue
		}
		if raw.Type != "PLANNER_RESPONSE" {
			continue
		}
		ts, err := time.Parse(time.RFC3339Nano, raw.CreatedAt)
		if err != nil {
			continue
		}
		model, effort := splitAntigravityModelEffort(raw.Model)
		if model != "" || raw.InputTokens > 0 || raw.OutputTokens > 0 || raw.CacheReadTokens > 0 {
			msgID := ""
			if sessionID != "" {
				msgID = fmt.Sprintf("%s:%d", sessionID, raw.StepIndex)
			}
			records = append(records, Record{
				Timestamp: ts,
				SessionID: sessionID,
				Model:     model,
				Effort:    effort,
				MessageID: msgID,
				Usage: Usage{
					InputTokens:          raw.InputTokens,
					CacheReadInputTokens: raw.CacheReadTokens,
					OutputTokens:         raw.OutputTokens,
				},
			})
		}
		for _, tc := range raw.ToolCalls {
			if tc.Args == nil {
				continue
			}
			switch tc.Name {
			case "run_command":
				if cmdStr := unquoteAgArg(tc.Args["CommandLine"]); cmdStr != "" {
					cmds = append(cmds, CommandRecord{
						Timestamp: ts,
						SessionID: sessionID,
						Command:   cmdStr,
					})
				}
			case "invoke_subagent":
				invokes = append(invokes, agInvokeKey(tc.Args))
			}
		}
	}
	return records, cmds, invokes, created
}

// antigravityAgentState reads an Antigravity agent's lifecycle from
// complete's model steps. end is the time of its last model response that
// calls no tool when no model step follows it -- the only end a subagent's
// row gets, as Antigravity has no subagent-stop hook. active is the time of
// its last tool-calling step when that came after every final response: a
// child waiting on a background task or subagent writes a final response,
// then a system message wakes it into another step, so a step after an end
// reopens the row. A system or user message alone changes neither. Both are
// zero when complete holds no model step.
func antigravityAgentState(complete []byte) (end, active time.Time) {
	for line := range bytes.SplitSeq(complete, []byte{'\n'}) {
		var raw agLine
		if err := json.Unmarshal(bytes.TrimSpace(line), &raw); err != nil || raw.Type != "PLANNER_RESPONSE" {
			continue
		}
		ts, err := time.Parse(time.RFC3339Nano, raw.CreatedAt)
		if err != nil {
			continue
		}
		if len(raw.ToolCalls) == 0 {
			end, active = ts, time.Time{}
		} else {
			end, active = time.Time{}, ts
		}
	}
	return end, active
}

// agChildFirstLineMax bounds the read of a child transcript's first line,
// the delegated prompt.
const agChildFirstLineMax = 256 << 10

// antigravityChildKey is the `Key:` line of the prompt opening the child
// transcript at path. read reports that the first line was there to read:
// read with no key is a prompt that names none.
func antigravityChildKey(path string) (key string, read bool) {
	f, err := os.Open(path)
	if err != nil {
		return "", false
	}
	defer f.Close()
	head, err := io.ReadAll(io.LimitReader(f, agChildFirstLineMax))
	if err != nil {
		return "", false
	}
	first, _, ok := bytes.Cut(head, []byte{'\n'})
	if !ok {
		// A first line past the cap is cut short of its newline: its
		// still-escaped head holds the Key line all the same.
		if m := agEscapedKeyLine.FindSubmatch(head); m != nil {
			return string(m[1]), true
		}
		return "", len(head) == agChildFirstLineMax
	}
	var raw agLine
	if json.Unmarshal(first, &raw) != nil {
		return "", true
	}
	if m := agPromptKeyLine.FindStringSubmatch(raw.Content); m != nil {
		return m[1], true
	}
	return "", true
}

// ReadNewAntigravityRecords reads complete lines appended to path since offset.
func ReadNewAntigravityRecords(path string, offset int64, _ map[string]bool) (Batch, error) {
	if offset < 0 {
		return Batch{}, fmt.Errorf("harvest: negative offset %d for %s", offset, path)
	}
	f, err := os.Open(path)
	if err != nil {
		return Batch{}, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return Batch{}, err
	}
	if offset > info.Size() {
		return Batch{}, fmt.Errorf("%w: %s (offset %d > size %d)", ErrOffsetBeyondEOF, path, offset, info.Size())
	}
	if offset == info.Size() {
		return Batch{NewOffset: offset}, nil
	}
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return Batch{}, err
	}
	raw, err := io.ReadAll(f)
	if err != nil {
		return Batch{}, err
	}
	complete, _ := SplitCompleteLines(raw)
	if len(complete) == 0 {
		return Batch{NewOffset: offset}, nil
	}
	sid := antigravitySessionID(path)
	recs, cmds, invokes, created := parseAntigravityComplete(complete, sid)
	agentEnd, agentActive := antigravityAgentState(complete)
	return Batch{
		Records:     recs,
		Commands:    cmds,
		AgInvokes:   invokes,
		AgCreated:   created,
		AgentEnd:    agentEnd,
		AgentActive: agentActive,
		NewOffset:   offset + int64(len(complete)),
	}, nil
}
