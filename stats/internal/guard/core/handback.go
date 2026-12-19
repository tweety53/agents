package core

import (
	"bufio"
	"encoding/json"
	"os"
	"regexp"
	"strings"
)

var (
	// KeyLine is a prompt's column-0 `Key: <key>` line.
	KeyLine = regexp.MustCompile(`(?m)^Key:[ \t]*(\S+)[ \t]*$`)
	// PairLines matches each column-0 `Pair:` line of a prompt (group 1 is the rest of the line): the
	// operator's explicit pick of a role's opt-in pair, read by pair-judge and the dispatch-tracker hook.
	PairLines = regexp.MustCompile(`(?m)^Pair:(.*)$`)
	// CommitLine is a report's `commit: <sha>` line, the sha as recorded, full
	// (40 hex); an abbreviated one (7-39 hex) also matches and dtCommit ignores it.
	CommitLine = regexp.MustCompile(`(?m)^commit:[ \t]*([0-9a-f]{7,40})\b`)
	// StatusLine is a report's `status: <word>` line, bulleted or not.
	StatusLine = regexp.MustCompile(`(?m)^[ \t]*(?:[-*][ \t]+)?status:[ \t]*(\S+)`)
)

// AgentTranscript is an agent transcript's last user prompt carrying a `Key:` line, else its first
// user prompt, and its last assistant text -- a SubagentHandback call's message included. The
// dispatch-tracker hook ends a row from it.
func AgentTranscript(path string) (prompt, final string, err error) {
	f, err := os.Open(path)
	if err != nil {
		return "", "", err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 1<<20), 64<<20)
	for sc.Scan() {
		var rec struct {
			Type    string `json:"type"`
			Message struct {
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(sc.Bytes(), &rec) != nil {
			continue
		}
		text := contentText(rec.Message.Content)
		switch {
		case rec.Type == "user" && (prompt == "" || KeyLine.MatchString(text)):
			prompt = text
		case rec.Type == "assistant" && strings.TrimSpace(text) != "":
			final = text
		}
	}
	return prompt, final, sc.Err()
}

// LastCommit is report's last commit: line's sha, "" when report has no commit: line.
func LastCommit(report string) string {
	if c := CommitLine.FindAllStringSubmatch(report, -1); len(c) > 0 {
		return c[len(c)-1][1]
	}
	return ""
}

// Blocked is whether report's last status: line says BLOCKED.
func Blocked(report string) bool {
	s := StatusLine.FindAllStringSubmatch(report, -1)
	return len(s) > 0 && s[len(s)-1][1] == "BLOCKED"
}

// contentText is a message content's text: the string itself, or its text parts joined, plus a
// SubagentHandback call's message -- a child reporting through that tool ends on a tool call.
func contentText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var parts []struct {
		Type  string `json:"type"`
		Text  string `json:"text"`
		Name  string `json:"name"`
		Input struct {
			Message string `json:"message"`
		} `json:"input"`
	}
	if json.Unmarshal(raw, &parts) != nil {
		return ""
	}
	var b strings.Builder
	for _, p := range parts {
		switch {
		case p.Type == "text":
			b.WriteString(p.Text)
		case p.Type == "tool_use" && p.Name == "SubagentHandback":
			b.WriteString(p.Input.Message)
		}
	}
	return b.String()
}

// OwesHandback is whether an agent transcript's harness reminder says the report goes through
// SubagentHandback and no assistant turn has called it: that stop is not the agent's end, the
// harness re-prompts it. Only a string user content is read as the reminder, so a tool result
// quoting it never counts.
func OwesHandback(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 1<<20), 64<<20)
	told := false
	for sc.Scan() {
		var e struct {
			Type    string `json:"type"`
			Message struct {
				Content any `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(sc.Bytes(), &e) != nil {
			continue
		}
		switch c := e.Message.Content.(type) {
		case string:
			told = told || e.Type == "user" && strings.HasPrefix(c, "<system-reminder>\nYour final report is delivered through SubagentHandback")
		case []any:
			for _, p := range c {
				if m, ok := p.(map[string]any); ok && e.Type == "assistant" && m["type"] == "tool_use" && m["name"] == "SubagentHandback" {
					return false
				}
			}
		}
	}
	return told
}
