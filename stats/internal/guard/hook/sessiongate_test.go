package hook

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A session opened with /flow-interactive and holding no stage run may not edit a project file or
// commit and push; a subagent, a temp-dir edit, another kind of session, a started session and an
// unreadable store pass.
func TestSessionGateDeniesWorkBeforeTheSessionStarts(t *testing.T) {
	t.Parallel()
	_, linked := repoFixture(t)
	dir := t.TempDir()
	started := filepath.Join(dir, "started.jsonl")
	other := filepath.Join(dir, "other.jsonl")
	late := filepath.Join(dir, "late.jsonl")
	row := `{"message":{"content":"<command-name>/flow-interactive</command-name>"}}` + "\n"
	for p, body := range map[string]string{started: row, other: `{"message":{"content":"hi"}}` + "\n",
		late: strings.Repeat("{}\n", sgLines) + row} {
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	store := func(runs int, status int) map[string]string {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if status != 200 {
				w.WriteHeader(status)
				return
			}
			list := strings.TrimSuffix(strings.Repeat(`{"changeName":"c1"},`, runs), ",")
			fmt.Fprintf(w, `{"stageRuns":[%s]}`, list)
		}))
		t.Cleanup(srv.Close)
		return map[string]string{"FLOW_ADDR": srv.URL}
	}
	edit := func(path string) map[string]any {
		return map[string]any{"tool_name": "Edit", "tool_input": map[string]any{"file_path": path}}
	}
	bash := func(cmd string) map[string]any {
		return map[string]any{"tool_name": "Bash", "tool_input": map[string]any{"command": cmd}}
	}
	for _, c := range []struct {
		name       string
		call       map[string]any
		transcript string
		agent      string
		runs       int
		status     int
		deny       bool
	}{
		{"edit before the session", edit(filepath.Join(linked, "a.go")), started, "", 0, 200, true},
		{"commit before the session", bash("git commit -m x"), started, "", 0, 200, true},
		{"push before the session", bash("cd /x && git -C /y push origin a:b"), started, "", 0, 200, true},
		{"edit after the session started", edit(filepath.Join(linked, "a.go")), started, "", 1, 200, false},
		{"edit in a temp dir", edit("/private/tmp/x/plan.md"), started, "", 0, 200, false},
		{"a read-only Bash call", bash("git status && ls"), started, "", 0, 200, false},
		{"a subagent's edit", edit(filepath.Join(linked, "a.go")), started, "agent-1", 0, 200, false},
		{"a session not opened by the command", edit(filepath.Join(linked, "a.go")), other, "", 0, 200, false},
		{"the command past the scanned lines", edit(filepath.Join(linked, "a.go")), late, "", 0, 200, false},
		{"an unreadable store", edit(filepath.Join(linked, "a.go")), started, "", 0, 500, false},
	} {
		call := map[string]any{"session_id": "s1", "cwd": linked, "transcript_path": c.transcript}
		for k, v := range c.call {
			call[k] = v
		}
		if c.agent != "" {
			call["agent_id"] = c.agent
		}
		out, rc := runHook(t, "block-unsafe-commands", payloadJSON(t, call), store(c.runs, c.status))
		if rc != 0 {
			t.Errorf("%s: rc %d", c.name, rc)
		}
		if got := strings.Contains(out, "interactive-session-missing"); got != c.deny {
			t.Errorf("%s: denied=%v, want %v: %s", c.name, got, c.deny, out)
		}
	}
}
