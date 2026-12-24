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
	// (40 hex); an abbreviated one (7-39 hex) also matches and ReportEnd ignores it.
	CommitLine = regexp.MustCompile(`(?m)^commit:[ \t]*([0-9a-f]{7,40})\b`)
	// StatusLine is a report's `status: <word>` line, bulleted or not.
	StatusLine = regexp.MustCompile(`(?m)^[ \t]*(?:[-*][ \t]+)?status:[ \t]*(\S+)`)
)

// handbackReminder opens the harness's user message telling an agent to report through
// SubagentHandback.
const handbackReminder = "<system-reminder>\nYour final report is delivered through SubagentHandback"

// AgentTranscript is an agent transcript's last user prompt carrying a `Key:` line, else its first
// user prompt, and its last assistant text -- a SubagentHandback call's message included. The
// dispatch-tracker hook ends a row from it.
func AgentTranscript(path string) (prompt, final string, err error) {
	err = eachTurn(path, func(t turn) {
		switch {
		case t.typ == "user" && (prompt == "" || KeyLine.MatchString(t.text)):
			prompt = t.text
		case t.typ == "assistant" && strings.TrimSpace(t.text) != "":
			final = t.text
		}
	})
	return prompt, final, err
}

// DeliveredReport is the report the agent of transcript path delivered under dispatch key: its last
// SubagentHandback message there, else, for an agent never told to report that way, its last
// turn-ending text. "" when it delivered none: it died, still runs or owes the handback. Text after
// a handback is a leftover wait ending, never the report.
func DeliveredReport(path, key string) (string, error) {
	var current, handedBack, ended string
	told := false
	err := eachTurn(path, func(t turn) {
		if t.typ == "user" {
			told = told || strings.HasPrefix(t.text, handbackReminder)
			if m := KeyLine.FindStringSubmatch(t.text); m != nil {
				current = m[1]
			}
			return
		}
		switch {
		case t.typ != "assistant" || current != key || strings.TrimSpace(t.text) == "":
		case t.handback:
			handedBack = t.text
		case t.stop == "end_turn":
			ended = t.text
		}
	})
	if handedBack == "" && !told {
		return ended, err
	}
	return handedBack, err
}

// turn is one transcript record: its type, its message's stop reason and contentText.
type turn struct {
	typ, stop, text string
	handback        bool
}

// eachTurn calls visit with each record of transcript path, in order, skipping an unparseable line.
func eachTurn(path string, visit func(turn)) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 1<<20), 64<<20)
	for sc.Scan() {
		var rec struct {
			Type    string `json:"type"`
			Message struct {
				StopReason string          `json:"stop_reason"`
				Content    json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(sc.Bytes(), &rec) != nil {
			continue
		}
		text, handback := contentText(rec.Message.Content)
		visit(turn{typ: rec.Type, stop: rec.Message.StopReason, text: text, handback: handback})
	}
	return sc.Err()
}

// ReportEnd is how a dispatch row ends on its agent's report: aborted when the report's last status:
// line is BLOCKED (`-outcome blocked` needs a -cause no report carries), else completed; commit is
// its last commit: line's sha when that is a full 40-hex one, else "".
func ReportEnd(report string) (outcome, commit string) {
	outcome = "completed"
	if s := StatusLine.FindAllStringSubmatch(report, -1); len(s) > 0 && s[len(s)-1][1] == "BLOCKED" {
		outcome = "aborted"
	}
	if c := CommitLine.FindAllStringSubmatch(report, -1); len(c) > 0 && len(c[len(c)-1][1]) == 40 {
		commit = c[len(c)-1][1]
	}
	return outcome, commit
}

// contentText is a message content's text: the string itself, or its text parts joined, plus a
// SubagentHandback call's message -- a child reporting through that tool ends on a tool call.
// handback is whether it holds such a call.
func contentText(raw json.RawMessage) (text string, handback bool) {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s, false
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
		return "", false
	}
	var b strings.Builder
	for _, p := range parts {
		switch {
		case p.Type == "text":
			b.WriteString(p.Text)
		case p.Type == "tool_use" && p.Name == "SubagentHandback":
			b.WriteString(p.Input.Message)
			handback = true
		}
	}
	return b.String(), handback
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
			told = told || e.Type == "user" && strings.HasPrefix(c, handbackReminder)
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
