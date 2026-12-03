package harvest

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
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
		ReadAllCmds: ReadAllAntigravityCommands,
		Parse:       ParseAntigravityRecords,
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

type agLine struct {
	StepIndex       int          `json:"step_index"`
	Source          string       `json:"source"`
	Type            string       `json:"type"`
	CreatedAt       string       `json:"created_at"`
	Model           string       `json:"model"`
	InputTokens     int64        `json:"input_tokens"`
	CacheReadTokens int64        `json:"cache_read_tokens"`
	OutputTokens    int64        `json:"output_tokens"`
	ToolCalls       []agToolCall `json:"tool_calls"`
}

type agToolCall struct {
	Name string         `json:"name"`
	Args map[string]any `json:"args"`
}

// splitAntigravityModelEffort separates an Antigravity transcript's trailing
// effort suffix (`gemini-4-neon-medium` → `gemini-4-neon`, `medium`) so the
// canonical model id matches a single pricing row while preserving effort.
func splitAntigravityModelEffort(raw string) (model, effort string) {
	m := strings.ToLower(strings.TrimSpace(raw))
	for _, suf := range []string{"-minimal", "-low", "-medium", "-high"} {
		if base, ok := strings.CutSuffix(m, suf); ok && base != "" {
			return base, strings.TrimPrefix(suf, "-")
		}
	}
	return m, ""
}

func parseAntigravityComplete(complete []byte, sessionID string) ([]Record, []CommandRecord) {
	var records []Record
	var cmds []CommandRecord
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
			if tc.Name != "run_command" || tc.Args == nil {
				continue
			}
			cmdStr, _ := tc.Args["CommandLine"].(string)
			cmdStr = strings.TrimSpace(cmdStr)
			if len(cmdStr) >= 2 && cmdStr[0] == '"' && cmdStr[len(cmdStr)-1] == '"' {
				if uq, err := strconv.Unquote(cmdStr); err == nil {
					cmdStr = uq
				}
			}
			if cmdStr != "" {
				cmds = append(cmds, CommandRecord{
					Timestamp: ts,
					SessionID: sessionID,
					Command:   cmdStr,
				})
			}
		}
	}
	return records, cmds
}

// ParseAntigravityRecords parses complete Antigravity transcript lines into Records.
func ParseAntigravityRecords(complete []byte) []Record {
	recs, _ := parseAntigravityComplete(complete, "")
	return recs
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
	recs, cmds := parseAntigravityComplete(complete, sid)
	return Batch{
		Records:   recs,
		Commands:  cmds,
		NewOffset: offset + int64(len(complete)),
	}, nil
}

// ReadAllAntigravityCommands reads all run_command tool calls from an Antigravity transcript.
func ReadAllAntigravityCommands(path string) ([]CommandRecord, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	complete, _ := SplitCompleteLines(raw)
	if len(complete) == 0 {
		return nil, nil
	}
	_, cmds := parseAntigravityComplete(complete, antigravitySessionID(path))
	return cmds, nil
}
