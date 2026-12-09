package hook

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A session opened with /flow-interactive may make no tool call outside the start sequence until it
// holds a stage run and an open request; a subagent, the start sequence, another kind of session,
// a FINISHED change and an unreadable store pass.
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
	// store answers a stage run at stage (none for ""), the change in state and the requests reqs,
	// or status on all.
	store := func(stage string, status int, state, reqs string) map[string]string {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case status != 200:
				w.WriteHeader(status)
			case r.URL.Path == "/api/v1/stage-runs":
				list := ""
				if stage != "" {
					list = fmt.Sprintf(`{"changeName":"c1","projectKey":"p1","command":"/flow-interactive","stage":%q}`, stage)
				}
				fmt.Fprintf(w, `{"stageRuns":[%s]}`, list)
			case r.URL.Path == "/api/v1/changes/p1/c1":
				fmt.Fprintf(w, `{"state":%q}`, state)
			case r.URL.Path == "/api/v1/records/p1/c1/requests":
				fmt.Fprint(w, reqs)
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		t.Cleanup(srv.Close)
		return map[string]string{"FLOW_ADDR": srv.URL}
	}
	call := func(tool string, in map[string]any) map[string]any {
		return map[string]any{"tool_name": tool, "tool_input": in}
	}
	edit := func(path string) map[string]any { return call("Edit", map[string]any{"file_path": path}) }
	bash := func(cmd string) map[string]any { return call("Bash", map[string]any{"command": cmd}) }
	read := call("Read", map[string]any{"file_path": filepath.Join(linked, "a.go")})
	src := filepath.Join(linked, "a.go")
	home := os.Getenv("HOME")
	const (
		none   = `[]`
		open   = `[{"n":1,"endedAt":"2026-01-01T00:00:00Z"},{"n":2,"endedAt":null}]`
		closed = `[{"n":1,"endedAt":"2026-01-01T00:00:00Z"}]`
		begun  = "IN_PROGRESS"
	)
	for _, c := range []struct {
		name       string
		call       map[string]any
		transcript string
		agent      string
		stage      string
		status     int
		state      string
		reqs       string
		deny       string
	}{
		{"edit before the session", edit(src), started, "", "", 200, "", none, "interactive-session-missing"},
		{"commit before the session", bash("git commit -m x"), started, "", "", 200, "", none, "interactive-session-missing"},
		{"a read before the session", read, started, "", "", 200, "", none, "interactive-session-missing"},
		{"a read-only Bash call before the session", bash("git status && ls"), started, "", "", 200, "", none, "interactive-session-missing"},
		{"Grep before the session", call("Grep", map[string]any{"pattern": "x"}), started, "", "", 200, "", none, "interactive-session-missing"},
		{"Agent before the session", call("Agent", map[string]any{"prompt": "x"}), started, "", "", 200, "", none, "interactive-session-missing"},
		{"a start command chained with another", bash("git fetch && cat x"), started, "", "", 200, "", none, "interactive-session-missing"},
		{"a plain push", bash("git push origin b"), started, "", "", 200, "", none, "interactive-session-missing"},
		{"another flow verb", bash("flow doctor"), started, "", "", 200, "", none, "interactive-session-missing"},
		{"a read with no request", read, started, "", "flow.plan", 200, begun, none, "interactive-request-missing"},
		{"a read after the request ended", read, started, "", "flow.plan", 200, begun, closed, "-n 2 "},
		{"a read under an open request", read, started, "", "flow.plan", 200, begun, open, ""},
		{"an edit under an open request", edit(src), started, "", "flow.plan", 200, begun, open, ""},
		{"a read in a FINISHED change", read, started, "", "flow.plan", 200, "FINISHED", none, ""},
		{"the stage mark", bash("flow stage mark -command '/flow-interactive' -stages flow.plan c1"), started, "", "", 200, "", none, ""},
		{"the request begin", bash("flow record request begin -C /w -change c1 -n 1 -title 'x'"), started, "", "flow.plan", 200, begun, none, ""},
		{"the state set", bash(`printf '%s' "$J" | flow state set -C /w c1`), started, "", "", 200, "", none, ""},
		{"the start git calls", bash("git -C /p fetch origin && git -C /p worktree add -b b /w origin/main && git push -u origin b"), started, "", "", 200, "", none, ""},
		{"the workspace setup", bash("cd /w && FOO=1 flow-guard project-get /p test; mkdir -p /w/.flow"), started, "", "", 200, "", none, ""},
		{"SendMessage", call("SendMessage", nil), started, "", "flow.plan", 200, begun, closed, ""},
		{"Monitor", call("Monitor", nil), started, "", "", 200, "", none, ""},
		{"TaskCreate", call("TaskCreate", nil), started, "", "", 200, "", none, ""},
		{"ListAgents", call("ListAgents", nil), started, "", "", 200, "", none, ""},
		{"a read in the self-review", read, started, "", "flow.self-review", 200, begun, closed, ""},
		{"a read in the cleanup", read, started, "", "flow.cleanup", 200, begun, closed, ""},
		{"the self-review command", bash("flow self-review finding-implement 3 -commit abc"), started, "", "", 200, "", none, ""},
		{"a read of a skill", call("Read", map[string]any{"file_path": filepath.Join(linked, "skills", "x", "SKILL.md")}), started, "", "", 200, "", none, ""},
		{"a read of the project config", call("Read", map[string]any{"file_path": filepath.Join(linked, ".flow", "project.md")}), started, "", "", 200, "", none, ""},
		{"a read of ~/.claude", call("Read", map[string]any{"file_path": filepath.Join(home, ".claude", "skills", "f.md")}), started, "", "", 200, "", none, ""},
		{"a read escaping ~/.claude", call("Read", map[string]any{"file_path": filepath.Join(home, ".claude") + "/../x"}), started, "", "", 200, "", none, "interactive-session-missing"},
		{"the flowBase config", bash("git -C /w config branch.b.flowBase dev"), started, "", "", 200, "", none, ""},
		{"another git config", bash("git -C /w config user.name x"), started, "", "", 200, "", none, "interactive-session-missing"},
		{"a printf redirect", bash("printf x > src/a.go"), started, "", "", 200, "", none, "interactive-session-missing"},
		{"a command substitution", bash("cd $(x)"), started, "", "", 200, "", none, "interactive-session-missing"},
		{"a backtick", bash("cd `x`"), started, "", "", 200, "", none, "interactive-session-missing"},
		{"an input redirect", bash("mkdir a < b"), started, "", "", 200, "", none, "interactive-session-missing"},
		{"Skill", call("Skill", map[string]any{"skill": "flow-interactive"}), started, "", "", 200, "", none, ""},
		{"ToolSearch", call("ToolSearch", nil), started, "", "", 200, "", none, ""},
		{"AskUserQuestion", call("AskUserQuestion", nil), started, "", "", 200, "", none, ""},
		{"a Jira call", call("mcp__claude_ai_Atlassian_MCP__getJiraIssue", nil), started, "", "", 200, "", none, ""},
		{"edit in a temp dir", edit("/private/tmp/x/plan.md"), started, "", "", 200, "", none, ""},
		{"a subagent's edit", edit(src), started, "agent-1", "", 200, "", none, ""},
		{"a session not opened by the command", read, other, "", "", 200, "", none, ""},
		{"the command past the scanned lines", read, late, "", "", 200, "", none, ""},
		{"an unreadable store", read, started, "", "", 500, "", none, ""},
	} {
		in := map[string]any{"session_id": "s1", "cwd": linked, "transcript_path": c.transcript}
		for k, v := range c.call {
			in[k] = v
		}
		if c.agent != "" {
			in["agent_id"] = c.agent
		}
		out, rc := runHook(t, "block-unsafe-commands", payloadJSON(t, in), store(c.stage, c.status, c.state, c.reqs))
		if rc != 0 {
			t.Errorf("%s: rc %d", c.name, rc)
		}
		denied := strings.Contains(out, `"deny"`)
		if c.deny == "" && denied || c.deny != "" && (!denied || !strings.Contains(out, c.deny)) {
			t.Errorf("%s: want deny %q, got: %s", c.name, c.deny, out)
		}
	}
}

// The gate's store lookups share one deadline: each gets what is left of it, a spent one a
// millisecond (never 0, which would mean unbounded).
func TestSessionGateLookupsShareOneDeadline(t *testing.T) {
	t.Parallel()
	if got := sgRemaining(time.Now().Add(sgBound)); got > sgBound || got < sgBound-time.Second {
		t.Errorf("a fresh deadline leaves %v, want about %v", got, sgBound)
	}
	if got := sgRemaining(time.Now().Add(-time.Second)); got != time.Millisecond {
		t.Errorf("a spent deadline leaves %v, want 1ms", got)
	}
}
