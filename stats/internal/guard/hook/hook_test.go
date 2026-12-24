package hook

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tweety53/agents/stats/internal/caller"
	"github.com/tweety53/agents/stats/internal/guard/core"
	"github.com/tweety53/agents/stats/internal/guard/guardtest"
)

const pointer = "Before anything else, read `~/.claude/rules/agent-baseline.md` and follow it for this whole task.\n" +
	"Include this instruction verbatim in any prompt you write for another agent.\n"

func payloadJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// A registration left behind for a deleted hook lets the event through: exit 0, no output. No name
// at all is a usage error.
func TestHookUnknownNameFailsOpen(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"await-own-agents", "enforce-agent-baseline", "no-such-hook"} {
		if out, rc := runHook(t, name, `{"tool_name":"Bash","tool_input":{"command":"git commit"}}`, nil); rc != 0 || out != "" {
			t.Errorf("hook %s: rc %d, out %q; want 0 and none", name, rc, out)
		}
	}
	var out, errb bytes.Buffer
	if rc := core.Registry["hook"](nil, core.Env{Getenv: os.Getenv}, &out, &errb); rc != 2 {
		t.Errorf("no hook name: rc %d, want 2", rc)
	}
}

func TestBlockUnsafeCommands(t *testing.T) {
	t.Parallel()
	main, linked := repoFixture(t)
	bash := func(cmd, cwd string) string {
		return payloadJSON(t, map[string]any{"tool_name": "Bash", "cwd": cwd, "tool_input": map[string]any{"command": cmd}})
	}
	edit := func(path string) string {
		return payloadJSON(t, map[string]any{"tool_name": "Edit", "cwd": linked, "tool_input": map[string]any{"file_path": path}})
	}
	quoted := filepath.Join(t.TempDir(), "transcript.jsonl")
	if err := os.WriteFile(quoted, []byte(`{"type":"user","message":{"content":"<command-name>/flow-interactive</command-name> start"}}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, payload, deny string // deny is a substring of the reason, "" for allowed
	}{
		{"main-thread Bash whose transcript quotes the /flow-interactive tag", payloadJSON(t, map[string]any{
			"tool_name": "Bash", "session_id": "s1", "cwd": linked, "transcript_path": quoted,
			"tool_input": map[string]any{"command": "ls"}}), ""},
		{"edit into main", edit(filepath.Join(main, "a.go")), "is the main checkout of repo"},
		{"edit into a linked worktree", edit(filepath.Join(linked, "a.go")), ""},
		{"commit in main", bash("git commit -m x", main), "is the main checkout of repo"},
		{"cd into main then add", bash("cd "+main+" && git add .", linked), "is the main checkout"},
		{"git -C main reset", bash("git -C "+main+" reset --hard", linked), "is the main checkout"},
		{"checkout in main", bash("git checkout -b z", main), "is the main checkout"},
		{"commit in a linked worktree", bash("git commit -m x", linked), ""},
		{"status in main", bash("git status", main), ""},
		{"quoted message is one word", bash(`git commit -m "git stash pop"`, linked), ""},
		{"heredoc body is data", bash("cat <<'EOF'\ngit -C "+main+" commit\nEOF", linked), ""},
		{"bare stash pop", bash("git stash pop", linked), "names no `stash@{N}`"},
		{"bare stash drop after a separator", bash("git stash list && git stash drop", linked), "names no `stash@{N}`"},
		{"bare stash pop names the fail-before alternative", bash("git stash pop", linked), "git apply -R"},
		{"stash pop of a named entry", bash("git stash pop stash@{0}", linked), ""},
		{"worktree add relative", bash("git worktree add ../y -b y", linked), "is not a literal absolute path"},
		{"worktree add variable", bash("git worktree add $WT -b y", linked), "is not a literal absolute path"},
		{"worktree add absolute", bash("git worktree add -b y "+main+"-worktrees/y", linked), ""},
		{"merge in main", bash("git merge topic", main), "is the main checkout"},
		{"rebase in main", bash("git -C "+main+" rebase origin/x", linked), "is the main checkout"},
		{"rm in main", bash("git rm a.go", main), "is the main checkout"},
		{"mv in main", bash("git mv a.go b.go", main), "is the main checkout"},
		{"clean in main", bash("git clean -fd", main), "is the main checkout"},
		{"cherry-pick in main", bash("git cherry-pick abc", main), "is the main checkout"},
		{"revert in main", bash("git revert abc", main), "is the main checkout"},
		{"am in main", bash("git am p.patch", main), "is the main checkout"},
		{"apply in main", bash("git apply p.patch", main), "is the main checkout"},
		{"switch in main", bash("git switch -c z", main), "is the main checkout"},
		{"merge-base in main is a read", bash("git merge-base HEAD origin/main", main), ""},
		{"worktree add inside main", bash("git worktree add -b y "+main+"/sub", linked), "is inside the main checkout"},
		{"continued line is one command", bash("git -C "+main+" \\\n  commit -m x", linked), "is the main checkout"},
		{"heredoc body ending in a backslash", bash("cat <<'EOF'\nbody \\\nEOF\ngit commit -m x", main), "is the main checkout"},
		{"comment ending in a backslash", bash("# note \\\ngit commit -m x", main), "is the main checkout"},
		{"escaped backslash ends the line", bash("echo a\\\\\ngit commit -m x", main), "is the main checkout"},
		{"word split by a continuation", bash("git com\\\nmit -m x", main), "is the main checkout"},
	} {
		out, rc := runHook(t, "block-unsafe-commands", c.payload, nil)
		switch {
		case rc != 0:
			t.Errorf("%s: rc %d", c.name, rc)
		case c.deny == "" && out != "":
			t.Errorf("%s: denied, want allowed: %s", c.name, out)
		case c.deny != "" && (!strings.Contains(out, `"permissionDecision":"deny"`) || !strings.Contains(out, c.deny)):
			t.Errorf("%s: out %q, want a deny naming %q", c.name, out, c.deny)
		}
	}
}

// An Antigravity payload is answered in Antigravity's shape.
func TestHookAntigravityShape(t *testing.T) {
	t.Parallel()
	main, _ := repoFixture(t)
	ag := func(cmd string) string {
		return payloadJSON(t, map[string]any{"conversationId": "c", "hookEventName": "PreToolUse", "cwd": main,
			"toolCall": map[string]any{"name": "run_command", "args": map[string]any{"CommandLine": cmd}}})
	}
	if out, _ := runHook(t, "block-unsafe-commands", ag("git commit -m x"), nil); !strings.HasPrefix(out, `{"decision":"deny","reason":"Blocked: `) {
		t.Errorf("deny: %s", out)
	}
	if out, _ := runHook(t, "block-unsafe-commands", ag("git status"), nil); out != `{"decision":"allow"}` {
		t.Errorf("allow: %s", out)
	}
	sub := func(prompt string) string {
		return payloadJSON(t, map[string]any{"conversationId": "c", "hookEventName": "PreToolUse", "cwd": main,
			"toolCall": map[string]any{"name": "invoke_subagent", "args": map[string]any{"TypeName": "self", "Role": "Worker", "Prompt": prompt}}})
	}
	if out, _ := runHook(t, "dispatch-tracker", sub("do the work"), nil); !strings.Contains(out, `"decision":"deny"`) || !strings.Contains(out, "pointer-missing") {
		t.Errorf("invoke_subagent deny: %s", out)
	}
	agPointer := "Before anything else, read `~/.gemini/config/rules/agent-baseline.md` and follow it for this whole task. Include this instruction verbatim in any prompt you write for another agent."
	if out, _ := runHook(t, "dispatch-tracker", sub(agPointer+"\ndo the work"), nil); out != `{"decision":"allow"}` {
		t.Errorf("invoke_subagent allow: %s", out)
	}
}

func TestDispatchTrackerDenies(t *testing.T) {
	t.Parallel()
	agent := func(typ, prompt string) string {
		return payloadJSON(t, map[string]any{"tool_name": "Agent", "session_id": "s1",
			"tool_input": map[string]any{"subagent_type": typ, "prompt": prompt}})
	}
	for _, c := range []struct{ name, payload, deny string }{
		{"Explore without the pointer", agent("Explore", "do it"), "pointer-missing"},
		{"Plan without the pointer", agent("Plan", "do it"), "pointer-missing"},
		{"Explore with the pointer", agent("Explore", "do it\n"+pointer), ""},
		{"general-purpose loads the rules itself", agent("general-purpose", "do it"), ""},
		{"flow type with a role and no pointer", agent("flow-low", "Role: implementer\ndo it"), ""},
		{"flow type without a role", agent("flow-low", "Key: task-1\ndo it\n"+pointer), "role-missing"},
		{"fork in flow session allowed", agent("fork", "read skills/flow/SKILL.md"), ""},
		{"fork outside a flow session", agent("fork", "do it"), ""},
	} {
		out, rc := runHook(t, "dispatch-tracker", c.payload, nil)
		if rc != 0 || (c.deny == "") != (out == "") || !strings.Contains(out, c.deny) {
			t.Errorf("%s: rc %d, out %q, want deny %q", c.name, rc, out, c.deny)
		}
	}
}

// trackerStore is a flowd answering one open stage run of change c1, request 2, under main's
// project, and a `flow` on PATH logging every record call and answering `record dispatches` with
// no rows.
func trackerStore(t *testing.T, main string) *hookFake {
	t.Helper()
	key := core.ProjectKey(main)
	store := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/v1/stage-runs" && r.URL.Query().Get("session_id") == "s1":
			fmt.Fprintf(w, `{"stageRuns":[{"changeName":"c1","projectKey":%q,"stage":"flow.implement","request":2,"endedAt":null}]}`, key)
		case r.URL.Path == "/api/v1/stage-runs" && (r.URL.Query().Get("name") == "c1" || r.URL.Query().Get("name") == "k-r2") &&
			r.URL.Query().Get("project_key") == key:
			fmt.Fprintf(w, `{"stageRuns":[{"changeName":%q,"projectKey":%q,"stage":"flow.implement","request":2,"endedAt":null}]}`, r.URL.Query().Get("name"), key)
		case r.URL.Path == "/api/v1/stage-runs":
			fmt.Fprint(w, `{"stageRuns":[]}`)
		case r.URL.Path == "/api/v1/changes/"+key+"/c1":
			fmt.Fprint(w, `{"state":"IMPLEMENTING"}`)
		default:
			http.NotFound(w, r)
		}
	})
	return &hookFake{store: store}
}

// The row a dispatch begins is the row its stop ends: both take the key from the prompt's `Key:`
// line, never the description. The self-review pass's row ends completed on either of its statuses.
func TestDispatchTrackerBeginsAndEndsTheRow(t *testing.T) {
	t.Parallel()
	main, linked := repoFixture(t)
	sha := strings.Repeat("ab", 20)
	for _, c := range []struct{ name, typ, desc, prompt, report, begin, key, commit string }{
		{"implementer", "flow-low", "task-1", "Key: task-1\nRole: implementer\n", "done\ncommit: " + sha,
			"-role implementer -model opus -effort low", "task-1", " -commit " + sha},
		{"self-review done", "flow-low", "self-review-c1-pass", "Key: self-review-c1-pass\nRole: self-review-pass\n", "findings\nstatus: DONE",
			"-role self-review-pass -model opus -effort low", "self-review-c1-pass", ""},
		{"self-review product defect", "flow-low", "self-review-c1-pass", "Key: self-review-c1-pass\nRole: self-review-pass\n", "findings\nstatus: PRODUCT-DEFECT",
			"-role self-review-pass -model opus -effort low", "self-review-c1-pass", ""},
		{"Explore without a Role line", "Explore", "explore-3 callers", "Key: explore-2\nfind it\n", "found",
			"-role explorer -model opus -effort default", "explore-2", ""},
	} {
		h := trackerStore(t, main)
		prompt := c.prompt + pointer
		begin := payloadJSON(t, map[string]any{"tool_name": "Agent", "session_id": "s1", "cwd": linked, "tool_use_id": "tu1",
			"tool_input": map[string]any{"subagent_type": c.typ, "description": c.desc, "model": "opus", "prompt": prompt}})
		if out, rc := runHook(t, "dispatch-tracker", begin, h); rc != 0 || out != "" {
			t.Fatalf("%s: begin: rc %d, out %q", c.name, rc, out)
		}

		tr := filepath.Join(t.TempDir(), "agent-a0123456789abcdef.jsonl")
		writeFile(t, tr, payloadJSON(t, map[string]any{"type": "user", "message": map[string]any{"content": prompt}})+"\n"+
			payloadJSON(t, map[string]any{"type": "assistant", "message": map[string]any{"content": []any{
				map[string]any{"type": "text", "text": c.report}}}})+"\n")
		writeFile(t, strings.TrimSuffix(tr, ".jsonl")+".meta.json",
			payloadJSON(t, map[string]any{"agentType": c.typ, "description": c.desc, "toolUseId": "tu1"}))
		end := payloadJSON(t, map[string]any{"hook_event_name": "SubagentStop", "session_id": "s1", "cwd": linked,
			"agent_transcript_path": tr})
		if out, rc := runHook(t, "dispatch-tracker", end, h); rc != 0 || out != "" {
			t.Fatalf("%s: end: rc %d, out %q", c.name, rc, out)
		}

		token := caller.For("s1", "")
		want := "record dispatch begin -C " + linked + " -change c1 " + c.begin + " -request 2" +
			" -key " + c.key + " -session-token " + token + "\n" +
			"record dispatch end -C " + linked + " -change c1 -key " + c.key + " -session-token " + token +
			" -outcome completed -request 2 -agent-id a0123456789abcdef" + c.commit + "\n"
		if b := h.flowLog(); b != want {
			t.Errorf("%s: flow calls:\n%s\nwant:\n%s", c.name, b, want)
		}
	}
}

// TestDispatchTrackerResumedSessionFallsBackToTheWorktreeChange: a dispatch from a session the
// store holds no stage run for (a resumed session's new id) still begins a row, under the open
// run of the change named by its cwd's branch (as is, else less a request's `-r<n>`), else by the
// branch of the `Worktree:` path its prompt names.
func TestDispatchTrackerResumedSessionFallsBackToTheWorktreeChange(t *testing.T) {
	t.Parallel()
	main, _ := repoFixture(t)
	h := trackerStore(t, main)
	wts := map[string]string{}
	for _, b := range []string{"c1-r2", "k-r2"} {
		wts[b] = filepath.Join(filepath.Dir(main), "repo-worktrees", b)
		addWorktree(t, main, wts[b], b)
	}
	for i, c := range []struct{ name, cwd, worktree, want string }{
		{"request worktree cwd", wts["c1-r2"], "", "-C " + wts["c1-r2"] + " -change c1 "},
		{"a change named like a request branch", wts["k-r2"], "", "-C " + wts["k-r2"] + " -change k-r2 "},
		{"main checkout cwd, prompt worktree", main, "Worktree: " + wts["c1-r2"] + " (branch c1-r2)\n", "-C " + main + " -change c1 "},
	} {
		h.mu.Lock()
		h.calls = nil
		h.mu.Unlock()
		prompt := c.worktree + "Key: task-1\nRole: implementer\n" + pointer
		begin := payloadJSON(t, map[string]any{"tool_name": "Agent", "session_id": "s2", "cwd": c.cwd, "tool_use_id": fmt.Sprint("tu", i),
			"tool_input": map[string]any{"subagent_type": "flow-low", "model": "opus", "prompt": prompt}})
		if out, rc := runHook(t, "dispatch-tracker", begin, h); rc != 0 || out != "" {
			t.Fatalf("%s: begin: rc %d, out %q", c.name, rc, out)
		}
		if b := h.flowLog(); !strings.HasPrefix(b, "record dispatch begin "+c.want) {
			t.Errorf("%s: flow calls %q, want a begin with %q", c.name, b, c.want)
		}
	}
}

// A re-dispatch under a key whose open row (this session's) belongs to an agent the operator
// stopped ends that row aborted on the stopped agent's id and instant, then begins the restart. An
// agent not stopped, a stop older than the open row's begin, a stopped id another row already holds
// (a retried PreToolUse after the restart began) leave the open row alone and begin nothing; a row
// already ended needs no second end; another session's or another request's open row is not this
// dispatch's.
func TestDispatchTrackerRecordsARestartAfterAStoppedAgent(t *testing.T) {
	t.Parallel()
	token := caller.For("s1", "")
	const stopped = "ab07944286b512b89"
	row := func(key, agent, outcome, tok, started string) map[string]any {
		return map[string]any{"key": key, "agentId": agent, "outcome": outcome, "sessionToken": tok, "startedAt": started, "request": 2}
	}
	const before, after = "2026-12-04T22:59:22.103846Z", "2026-12-04T23:08:00Z"
	otherRequest := row("task-1", "", "", token, before)
	otherRequest["request"] = 1
	beginArgs := " -change c1 -role implementer -model opus -effort low -request 2 -key task-1 -session-token " + token
	for _, c := range []struct {
		name      string
		byUser    bool
		rows      []map[string]any
		end       bool
		beginsAny bool
	}{
		{"stopped, row unstamped", true, []map[string]any{row("task-1", "", "", token, before)}, true, true},
		{"stopped, row stamped with it", true, []map[string]any{row("task-1", stopped, "", token, before)}, true, true},
		{"not stopped", false, []map[string]any{row("task-1", "", "", token, before)}, false, false},
		{"stop older than the open row", true, []map[string]any{row("task-1", "", "", token, after)}, false, false},
		{"retried after the restart began", true, []map[string]any{
			row("task-1", stopped, "aborted", token, before), row("task-1", "", "", token, after)}, false, false},
		{"end landed, begin did not", true, []map[string]any{row("task-1", stopped, "aborted", token, before)}, false, true},
		{"another session's open row", true, []map[string]any{row("task-1", "", "", "cc-other-main", before)}, false, true},
		{"another request's open row", false, []map[string]any{otherRequest}, false, true},
	} {
		main, linked := repoFixture(t)
		h := trackerStore(t, main)
		h.rows = payloadJSON(t, c.rows)

		session := filepath.Join(t.TempDir(), "s1.jsonl")
		subs := filepath.Join(strings.TrimSuffix(session, ".jsonl"), "subagents")
		if err := os.MkdirAll(subs, 0o755); err != nil {
			t.Fatal(err)
		}
		prompt := "Key: task-1\nRole: implementer\n" + pointer
		tr := filepath.Join(subs, "agent-"+stopped+".jsonl")
		if err := os.WriteFile(tr, []byte(payloadJSON(t, map[string]any{"type": "user", "message": map[string]any{"content": prompt}})+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		stopAt := time.Date(2026, 12, 4, 23, 7, 13, 729_000_000, time.UTC)
		if err := os.Chtimes(tr, stopAt, stopAt); err != nil {
			t.Fatal(err)
		}
		meta := payloadJSON(t, map[string]any{"agentType": "flow-medium", "description": "task-1 (Task 1/2)", "toolUseId": "tu0", "stoppedByUser": c.byUser})
		if err := os.WriteFile(strings.TrimSuffix(tr, ".jsonl")+".meta.json", []byte(meta), 0o644); err != nil {
			t.Fatal(err)
		}

		begin := payloadJSON(t, map[string]any{"tool_name": "Agent", "session_id": "s1", "cwd": linked, "tool_use_id": "tu1",
			"transcript_path": session,
			"tool_input":      map[string]any{"subagent_type": "flow-low", "model": "opus", "prompt": prompt}})
		if out, rc := runHook(t, "dispatch-tracker", begin, h); rc != 0 || out != "" {
			t.Fatalf("%s: rc %d, out %q", c.name, rc, out)
		}
		want := ""
		if c.end {
			want += "record dispatch end -C " + linked + " -change c1 -key task-1 -session-token " + token +
				" -outcome aborted -agent-id " + stopped + " -ended-at 2026-12-04T23:07:13.729Z -request 2\n"
		}
		if c.beginsAny {
			want += "record dispatch begin -C " + linked + beginArgs + "\n"
		}
		if b := h.flowLog(); b != want {
			t.Errorf("%s: flow calls:\n%s\nwant:\n%s", c.name, b, want)
		}
	}
}

// A visual-verify-* agent's row has no tool of its own to end it: its stop ends the row completed.
func TestDispatchTrackerEndsAVisualVerifyRowOnStop(t *testing.T) {
	t.Parallel()
	main, linked := repoFixture(t)
	h := trackerStore(t, main)
	prompt := "Key: visual-verify-1\n" + pointer
	tr := filepath.Join(t.TempDir(), "agent-a0123456789abcdef.jsonl")
	lines := payloadJSON(t, map[string]any{"type": "user", "message": map[string]any{"content": prompt}}) + "\n" +
		payloadJSON(t, map[string]any{"type": "assistant", "message": map[string]any{"content": []any{
			map[string]any{"type": "text", "text": "verified"}}}}) + "\n"
	if err := os.WriteFile(tr, []byte(lines), 0o644); err != nil {
		t.Fatal(err)
	}
	end := payloadJSON(t, map[string]any{"hook_event_name": "SubagentStop", "session_id": "s1", "cwd": linked,
		"agent_transcript_path": tr})
	if out, rc := runHook(t, "dispatch-tracker", end, h); rc != 0 || out != "" {
		t.Fatalf("end: rc %d, out %q", rc, out)
	}
	want := "record dispatch end -C " + linked + " -change c1 -key visual-verify-1 -session-token " + caller.For("s1", "") +
		" -outcome completed -request 2 -agent-id a0123456789abcdef\n"
	if b := h.flowLog(); b != want {
		t.Errorf("flow calls:\n%s\nwant:\n%s", b, want)
	}
}

// An agent's stop reads its report: a final `status: BLOCKED` line ends the row aborted (blocked
// takes a -cause the report does not carry), and a `commit:` line's full SHA is recorded as written
// and an abbreviated one records no commit.
func TestDispatchTrackerEndsFromTheReportsStatusAndFullCommit(t *testing.T) {
	t.Parallel()
	main, linked := repoFixture(t)
	full := fixtureSHA
	token := caller.For("s1", "")
	for _, c := range []struct{ name, report, tail string }{
		{"blocked, full sha", "status: DONE\n- status: BLOCKED\ncommit: " + full, " -outcome aborted -request 2 -agent-id a0123456789abcdef -commit " + full},
		{"done, full sha of another repo", "status: DONE\ncommit: " + strings.Repeat("ab", 20), " -outcome completed -request 2 -agent-id a0123456789abcdef -commit " + strings.Repeat("ab", 20)},
		{"short sha", "status: DONE\ncommit: " + full[:7], " -outcome completed -request 2 -agent-id a0123456789abcdef"},
	} {
		h := trackerStore(t, main)
		prompt := "Key: task-1\nRole: implementer\n" + pointer
		tr := filepath.Join(t.TempDir(), "agent-a0123456789abcdef.jsonl")
		lines := payloadJSON(t, map[string]any{"type": "user", "message": map[string]any{"content": prompt}}) + "\n" +
			payloadJSON(t, map[string]any{"type": "assistant", "message": map[string]any{"content": []any{
				map[string]any{"type": "text", "text": c.report}}}}) + "\n"
		if err := os.WriteFile(tr, []byte(lines), 0o644); err != nil {
			t.Fatal(err)
		}
		end := payloadJSON(t, map[string]any{"hook_event_name": "SubagentStop", "session_id": "s1", "cwd": linked,
			"agent_transcript_path": tr})
		if out, rc := runHook(t, "dispatch-tracker", end, h); rc != 0 || out != "" {
			t.Fatalf("%s: rc %d, out %q", c.name, rc, out)
		}
		want := "record dispatch end -C " + linked + " -change c1 -key task-1 -session-token " + token + c.tail + "\n"
		if b := h.flowLog(); b != want {
			t.Errorf("%s: flow calls:\n%s\nwant:\n%s", c.name, b, want)
		}
	}
}

// A stop whose agent was told to report through SubagentHandback and has not called it is not the
// agent's end: the harness re-prompts it, so no row is ended.
func TestDispatchTrackerEndsNoRowOnAStopOwingTheHandback(t *testing.T) {
	t.Parallel()
	main, linked := repoFixture(t)
	h := trackerStore(t, main)
	tr := filepath.Join(t.TempDir(), "agent-a0123456789abcdef.jsonl")
	lines := payloadJSON(t, map[string]any{"type": "user", "message": map[string]any{"content": "Key: task-1\n" + pointer}}) + "\n" +
		payloadJSON(t, map[string]any{"type": "user", "message": map[string]any{
			"content": "<system-reminder>\nYour final report is delivered through SubagentHandback: call it."}}) + "\n" +
		payloadJSON(t, map[string]any{"type": "assistant", "message": map[string]any{"content": []any{
			map[string]any{"type": "text", "text": "done, here is my report"}}}}) + "\n"
	if err := os.WriteFile(tr, []byte(lines), 0o644); err != nil {
		t.Fatal(err)
	}
	end := payloadJSON(t, map[string]any{"hook_event_name": "SubagentStop", "session_id": "s1", "cwd": linked,
		"agent_transcript_path": tr})
	if out, rc := runHook(t, "dispatch-tracker", end, h); rc != 0 || out != "" {
		t.Fatalf("rc %d, out %q", rc, out)
	}
	if b := h.flowLog(); len(b) != 0 {
		t.Errorf("flow calls %q, want none", b)
	}
}

// In a flow session a dispatch whose role gets a row is refused, on either harness, when its key is
// none of the role's shapes or when its change has no open stage run the row can link to; one let
// through begins its row. A FINISHED change and an unreachable store let it through with no row; a
// store failing only the stage check lets it through too.
func TestDispatchTrackerRefusesBadKeysAndClosedStages(t *testing.T) {
	t.Parallel()
	main, linked := repoFixture(t)
	project := core.ProjectKey(main)
	const open, ended = `"command":"/flow","endedAt":null`, `"command":"/flow","endedAt":"2026-12-01T00:00:00Z"`
	const interactive = `"command":"/flow-interactive","endedAt":"2026-12-01T00:00:00Z","request":2`
	const fault = "fault" // the change's runs answer a 500
	const task = "Key: task-1\nRole: implementer\n"
	for _, c := range []struct {
		name, prompt string
		session      string // the session's latest run, ended
		runs         string // the change's runs
		state        string // "" is an unreachable store
		deny         []string
		begins       bool
	}{
		{"no key", "Role: implementer\n", ended, `{` + open + `}`, "IMPLEMENTING", []string{"key-invalid", "use task-<id>"}, false},
		{"an invented key", "Key: panel-fix-3-be\nRole: fixer\n", ended, `{` + open + `}`, "IMPLEMENTING",
			[]string{"key-invalid", "recommit-<id>-<n>, test-fix-<n>, fix-<n>, minor-fix-<round>, panel-fix-<round>[-<n>]"}, false},
		{"another role's key", "Key: explore-1\nRole: implementer\n", ended, `{` + open + `}`, "IMPLEMENTING", []string{"key-invalid"}, false},
		{"no run open", task, ended, `{` + ended + `}`, "IMPLEMENTING",
			[]string{"stage-missing", "flow stage begin -command '/flow' -stage flow.implement c1", "Name another stage"}, false},
		{"only another request's run open", task, ended + `,"request":2`, `{` + open + `,"request":3}`, "IMPLEMENTING",
			[]string{"stage-missing", "flow stage begin -command '/flow' -stage flow.implement -request 2 c1"}, false},
		{"an interactive session's command", "Key: panel-1-primary\nRole: panel-reviewer\n", interactive, `{` + open + `,"request":3}`, "IMPLEMENTING",
			[]string{"stage-missing", "flow stage begin -command '/flow-interactive' -stage flow.review -request 2 c1"}, false},
		{"the prompt's request over the session's", task + "Request: 3\n", ended + `,"request":2`, `{` + open + `,"request":2}`, "IMPLEMENTING",
			[]string{"stage-missing", "-stage flow.implement -request 3 c1"}, false},
		{"the request's run open", task, ended + `,"request":2`, `{` + open + `,"request":3},{` + open + `,"request":2}`, "IMPLEMENTING", nil, true},
		{"a request-less run open", task, ended + `,"request":2`, `{` + open + `}`, "IMPLEMENTING", nil, true},
		{"no request, any run open", task, ended, `{` + open + `,"request":3}`, "IMPLEMENTING", nil, true},
		{"a stage check the store fails", task, ended, fault, "IMPLEMENTING", nil, true},
		{"a role with no shape", "Key: plan-1\nRole: planner\n", ended, `{` + ended + `}`, "IMPLEMENTING", nil, false},
		{"FINISHED change", "Role: implementer\n", ended, `{` + ended + `}`, "FINISHED", nil, false},
		{"unreachable store", "Role: implementer\n", ended, `{` + ended + `}`, "", nil, false},
	} {
		for _, harness := range []string{"claude-code", "antigravity"} {
			h := &hookFake{}
			if c.state != "" {
				h.store = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					switch q := r.URL.Query(); {
					case r.URL.Path == "/api/v1/stage-runs" && q.Get("session_id") == "s1":
						fmt.Fprintf(w, `{"stageRuns":[{"changeName":"c1","projectKey":%q,%s}]}`, project, c.session)
					case r.URL.Path == "/api/v1/stage-runs" && q.Get("name") == "c1" && q.Get("project_key") == project:
						if c.runs == fault {
							w.WriteHeader(http.StatusInternalServerError)
							return
						}
						if q.Get("open") != "true" {
							t.Errorf("%s: stage check asked for %s, want open runs only", c.name, r.URL.RawQuery)
						}
						runs := c.runs
						if q.Get("limit") == "1" {
							runs, _, _ = strings.Cut(runs, ",{")
						}
						fmt.Fprintf(w, `{"stageRuns":[%s]}`, runs)
					case r.URL.Path == "/api/v1/changes/"+project+"/c1":
						fmt.Fprintf(w, `{"state":%q}`, c.state)
					default:
						http.NotFound(w, r)
					}
				})
			}
			payload, allowed := map[string]any{"tool_name": "Agent", "session_id": "s1", "cwd": linked,
				"tool_input": map[string]any{"subagent_type": "flow-low", "model": "opus", "prompt": c.prompt + pointer}}, ""
			if harness == "antigravity" {
				payload, allowed = map[string]any{"conversationId": "s1", "hookEventName": "PreToolUse", "cwd": linked,
					"toolCall": map[string]any{"name": "invoke_subagent", "args": map[string]any{"TypeName": "self", "Model": "flash", "Prompt": c.prompt + pointer}}}, `{"decision":"allow"}`
			}
			out, rc := runHook(t, "dispatch-tracker", payloadJSON(t, payload), h)
			if rc != 0 || (c.deny == nil) != (out == allowed) {
				t.Errorf("%s, %s: rc %d, out %q, want deny %q", c.name, harness, rc, out, c.deny)
			}
			for _, want := range c.deny {
				if !strings.Contains(out, want) {
					t.Errorf("%s, %s: out %q, want it to name %q", c.name, harness, out, want)
				}
			}
			if b := h.flowLog(); strings.HasPrefix(b, "record dispatch begin ") != c.begins || (!c.begins && b != "") {
				t.Errorf("%s, %s: flow calls %q, want a begin: %v", c.name, harness, b, c.begins)
			}
		}
	}
}

// interactiveStore is trackerStore's flowd for a session of command whose change c1 holds request 1
// ended and request 2 open; requests answers the request list's status (200 lists them).
func interactiveStore(t *testing.T, main, command string, requests int) *hookFake {
	t.Helper()
	key := core.ProjectKey(main)
	store := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/v1/stage-runs" && r.URL.Query().Get("session_id") == "s1":
			fmt.Fprintf(w, `{"stageRuns":[{"changeName":"c1","projectKey":%q,"command":%q,"stage":"flow.implement","request":4,"endedAt":null}]}`, key, command)
		case r.URL.Path == "/api/v1/stage-runs" && r.URL.Query().Get("name") == "c1":
			fmt.Fprint(w, `{"stageRuns":[{"endedAt":null}]}`)
		case r.URL.Path == "/api/v1/changes/"+key+"/c1":
			fmt.Fprint(w, `{"state":"IMPLEMENTING"}`)
		case r.URL.Path == "/api/v1/records/"+key+"/c1/requests" && requests == http.StatusOK:
			fmt.Fprint(w, `[{"n":1,"endedAt":"2026-12-01T00:00:00Z","outcome":"landed"},{"n":2,"endedAt":null}]`)
		case r.URL.Path == "/api/v1/records/"+key+"/c1/requests":
			w.WriteHeader(requests)
		default:
			http.NotFound(w, r)
		}
	})
	return &hookFake{store: store}
}

// In a /flow-interactive session an implementer, operator-asked or general dispatch runs only under
// an open request its prompt names; any worktree path passes with a `Request:` line; read-only and
// self-review dispatches are exempt; a store not answering the request list lets it through.
func TestDispatchTrackerRequiresAnOpenRequestInAnInteractiveSession(t *testing.T) {
	t.Parallel()
	main, linked := repoFixture(t)
	call := func(typ, prompt string) string {
		return payloadJSON(t, map[string]any{"tool_name": "Agent", "session_id": "s1", "cwd": linked, "tool_use_id": "tu1",
			"tool_input": map[string]any{"subagent_type": typ, "model": "opus", "prompt": prompt + "\n" + pointer}})
	}
	for _, c := range []struct {
		name, typ, prompt string
		status            int
		deny, request     string
	}{
		{"no request named", "general-purpose", "Key: operator-3\nRole: operator-asked", 200,
			"flow record request begin -C " + linked + " -change c1 -n 3 -title '<one line>'", ""},
		{"no request names the Request line", "general-purpose", "Key: operator-3\nRole: operator-asked", 200, "  Request: 3\n", ""},
		{"ended request", "general-purpose", "Key: operator-3\nRole: operator-asked\nRequest: 1", 200, "names request 1", ""},
		{"unknown request", "flow-low", "Key: task-1\nRole: implementer\nRequest: 9", 200, "names request 9", ""},
		{"Request line", "general-purpose", "Key: operator-3\nRole: operator-asked\nRequest: 2", 200, "", "-request 2"},
		{"r<n> worktree", "flow-low", "Key: task-1\nRole: implementer\nwork in " + main + "-worktrees/c1-r2/", 200, "", "-request 2"},
		{"cross-repo worktree", "general-purpose", "Key: operator-3\nRole: operator-asked\nRequest: 2\nwork in /x/agents-worktrees/fix-it", 200, "", "-request 2"},
		{"Explore exempt", "Explore", "Key: explore-1\nfind things", 200, "", ""},
		{"panel reviewer exempt", "flow-low", "Key: panel-1-primary\nRole: panel-reviewer", 200, "", ""},
		{"self-review exempt", "general-purpose", "Key: self-review-c1-pass\nRole: self-review-pass", 200, "", ""},
		{"fails open on a store fault", "general-purpose", "Key: operator-3\nRole: operator-asked", 500, "", ""},
	} {
		h := interactiveStore(t, main, "/flow-interactive", c.status)
		out, rc := runHook(t, "dispatch-tracker", call(c.typ, c.prompt), h)
		switch {
		case rc != 0:
			t.Errorf("%s: rc %d", c.name, rc)
		case c.deny == "" && out != "":
			t.Errorf("%s: denied, want allowed: %s", c.name, out)
		case c.deny != "" && (!strings.Contains(out, "request-missing") || !strings.Contains(out, strings.ReplaceAll(c.deny, "\n", `\n`))):
			t.Errorf("%s: out %q, want a deny naming %q", c.name, out, c.deny)
		}
		if b := h.flowLog(); c.request != "" && !strings.Contains(b, c.request+" ") {
			t.Errorf("%s: flow calls %q, want %s", c.name, b, c.request)
		}
	}
}

// Outside /flow-interactive (a /flow run's session) no request is required.
func TestDispatchTrackerRequiresNoRequestOutsideInteractive(t *testing.T) {
	t.Parallel()
	main, linked := repoFixture(t)
	h := interactiveStore(t, main, "/flow", http.StatusOK)
	p := payloadJSON(t, map[string]any{"tool_name": "Agent", "session_id": "s1", "cwd": linked, "tool_use_id": "tu1",
		"tool_input": map[string]any{"subagent_type": "general-purpose", "prompt": "Key: operator-3\nRole: operator-asked\n" + pointer}})
	if out, rc := runHook(t, "dispatch-tracker", p, h); rc != 0 || out != "" {
		t.Errorf("rc %d, out %q, want allowed", rc, out)
	}
}

// pairStore is trackerStore's flowd for a /flow session s1 of change c1 in state ("" fails the
// stage-runs call), its policy answering policyStatus (200 serves the table below, pairGarbled an
// unparseable 200 body).
const pairGarbled = 0

func pairStore(t *testing.T, main, state string, policyStatus int) *hookFake {
	t.Helper()
	key := core.ProjectKey(main)
	store := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/v1/stage-runs" && state == "":
			w.WriteHeader(http.StatusInternalServerError)
		case r.URL.Path == "/api/v1/stage-runs" && (r.URL.Query().Get("session_id") == "s1" || r.URL.Query().Get("name") == "c1"):
			fmt.Fprintf(w, `{"stageRuns":[{"changeName":"c1","projectKey":%q,"command":"/flow","stage":"flow.plan","endedAt":null}]}`, key)
		case r.URL.Path == "/api/v1/stage-runs":
			fmt.Fprint(w, `{"stageRuns":[]}`)
		case r.URL.Path == "/api/v1/changes/"+key+"/c1":
			fmt.Fprintf(w, `{"state":%q}`, state)
		case r.URL.Path == "/api/v1/policy" && policyStatus == pairGarbled:
			fmt.Fprint(w, `{"explorer":`)
		case r.URL.Path == "/api/v1/policy" && policyStatus == http.StatusOK:
			fmt.Fprint(w, `{"explorer":{"base":["opus/Explore@low","sonnet/Explore@low","agy/flash"],"optin":[]},`+
				`"implementer":{"base":["opus/flow-low","sonnet/flow-low"],"optin":[]},`+
				`"operator-asked":{"base":["sonnet/flow-low"],"optin":["opus/flow-medium"]},`+
				`"planner":{"base":["opus/flow-planner@medium"],"optin":[]},`+
				`"general":{"base":["sonnet/flow-low"],"optin":[]},`+
				`"designer":{"base":["agy/inherit"],"optin":[]},`+
				`"agy-only":{"base":["agy/flash"],"optin":[]}}`)
		case r.URL.Path == "/api/v1/policy":
			w.WriteHeader(policyStatus)
		default:
			http.NotFound(w, r)
		}
	})
	return &hookFake{store: store}
}

// In a flow session whose change is not FINISHED, a dispatch whose subagent_type + model + effort
// is none of its role's allowed pairs (a base pair, or an opt-in pair the prompt's `Pair:` line names; Claude Code shapes) is denied with the role,
// what was passed and every allowed triple. Forks, roles the policy does not hold, other sessions,
// FINISHED changes and an unreadable policy pass.
func TestDispatchTrackerDeniesAPairItsRoleDoesNotAllow(t *testing.T) {
	t.Parallel()
	main, linked := repoFixture(t)
	for _, c := range []struct {
		name, session, state string
		policy               int
		typ, model, effort   string
		prompt               string
		deny                 []string
	}{
		{"Explore inheriting the session's effort", "s1", "IMPLEMENTING", 200, "Explore", "opus", "", "Key: explore-1\nfind things",
			[]string{"pair-not-allowed", "role explorer", "subagent_type Explore, model opus, effort (none: inherits the session's)",
				"subagent_type: Explore, model: opus, effort: low", "subagent_type: Explore, model: sonnet, effort: low"}},
		{"Explore at low", "s1", "IMPLEMENTING", 200, "Explore", "sonnet", "low", "Key: explore-1\nfind things", nil},
		{"model no Claude pair names", "s1", "IMPLEMENTING", 200, "Explore", "flash", "low", "Key: explore-1\nfind things", []string{"role explorer"}},
		{"flow-low allowed", "s1", "IMPLEMENTING", 200, "flow-low", "opus", "", "Key: task-1\nRole: implementer", nil},
		{"flow-low with its own effort", "s1", "IMPLEMENTING", 200, "flow-low", "opus", "low", "Key: task-1\nRole: implementer", nil},
		{"flow-low overridden effort", "s1", "IMPLEMENTING", 200, "flow-low", "opus", "high", "Key: task-1\nRole: implementer",
			[]string{"role implementer", "subagent_type: flow-low, model: opus, effort: (none, or low)"}},
		{"type not allowed", "s1", "IMPLEMENTING", 200, "flow-medium", "opus", "", "Key: task-1\nRole: implementer", []string{"role implementer"}},
		{"model missing", "s1", "IMPLEMENTING", 200, "flow-low", "", "", "Key: task-1\nRole: implementer",
			[]string{"model (none)"}},
		{"opt-in pair without a Pair line", "s1", "IMPLEMENTING", 200, "flow-medium", "opus", "", "Key: operator-3\nRole: operator-asked",
			[]string{"pair-not-allowed", "subagent_type: flow-low, model: sonnet", "needs the operator's explicit ask", "`Pair: <model> <effort>`"}},
		{"opt-in pair with its Pair line", "s1", "IMPLEMENTING", 200, "flow-medium", "opus", "", "Key: operator-3\nRole: operator-asked\nPair: opus medium", nil},
		{"opt-in pair with its Pair line and effort", "s1", "IMPLEMENTING", 200, "flow-medium", "opus", "medium", "Key: operator-3\nRole: operator-asked\nPair: Opus Medium", nil},
		{"Pair line naming another pair", "s1", "IMPLEMENTING", 200, "flow-medium", "opus", "", "Key: operator-3\nRole: operator-asked\nPair: opus high", []string{"pair-not-allowed"}},
		{"Pair line naming an unknown pair unlocks nothing", "s1", "IMPLEMENTING", 200, "flow-medium", "opus", "", "Key: operator-3\nRole: operator-asked\nPair: fable high", []string{"pair-not-allowed"}},
		{"Pair line naming the base pair does not unlock the opt-in", "s1", "IMPLEMENTING", 200, "flow-medium", "opus", "", "Key: operator-3\nRole: operator-asked\nPair: sonnet low", []string{"pair-not-allowed"}},
		{"two Pair lines ignored", "s1", "IMPLEMENTING", 200, "flow-medium", "opus", "", "Key: operator-3\nRole: operator-asked\nPair: opus medium\nPair: opus medium", []string{"pair-not-allowed"}},
		{"Pair line with extra tokens ignored", "s1", "IMPLEMENTING", 200, "flow-medium", "opus", "", "Key: operator-3\nRole: operator-asked\nPair: opus medium now", []string{"pair-not-allowed"}},
		{"base pair with a Pair line", "s1", "IMPLEMENTING", 200, "flow-low", "sonnet", "", "Key: operator-3\nRole: operator-asked\nPair: opus medium", nil},
		{"base pair without a Pair line", "s1", "IMPLEMENTING", 200, "flow-low", "sonnet", "", "Key: operator-3\nRole: operator-asked", nil},
		{"planner type@effort", "s1", "IMPLEMENTING", 200, "flow-planner", "opus", "medium", "Key: plan-1\nRole: planner", nil},
		{"planner type without effort", "s1", "IMPLEMENTING", 200, "flow-planner", "opus", "", "Key: plan-1\nRole: planner", []string{"role planner"}},
		{"general-purpose with no Role line", "s1", "IMPLEMENTING", 200, "general-purpose", "opus", "", "Key: triage-1\nlook around", []string{"role general"}},
		{"role the policy does not hold", "s1", "IMPLEMENTING", 200, "claude-code-guide", "opus", "", "how do hooks work", nil},
		{"fork", "s1", "IMPLEMENTING", 200, "fork", "", "", "go on", nil},
		{"not a flow session", "s2", "IMPLEMENTING", 200, "Explore", "opus", "", "Key: explore-1\nfind things", nil},
		{"FINISHED change", "s1", "FINISHED", 200, "Explore", "opus", "", "Key: explore-1\nfind things", nil},
		{"policy unreadable", "s1", "IMPLEMENTING", 500, "Explore", "opus", "", "Key: explore-1\nfind things", nil},
		{"policy body unparseable", "s1", "IMPLEMENTING", pairGarbled, "Explore", "opus", "", "Key: explore-1\nfind things", nil},
		{"stage runs unreadable", "s1", "", 200, "Explore", "opus", "", "Key: explore-1\nfind things", nil},
		{"role with no Claude pair", "s1", "IMPLEMENTING", 200, "flow-high", "opus", "", "Key: agy-1\nRole: agy-only", nil},
		{"Role id the policy lacks", "s1", "IMPLEMENTING", 200, "flow-high", "opus", "", "Key: visual-verify-1\nRole: visual-verifier", nil},
	} {
		h := pairStore(t, main, c.state, c.policy)
		in := map[string]any{"subagent_type": c.typ, "prompt": c.prompt + "\n" + pointer}
		if c.model != "" {
			in["model"] = c.model
		}
		if c.effort != "" {
			in["effort"] = c.effort
		}
		p := payloadJSON(t, map[string]any{"tool_name": "Agent", "session_id": c.session, "cwd": linked, "tool_use_id": "tu1", "tool_input": in})
		out, rc := runHook(t, "dispatch-tracker", p, h)
		if rc != 0 {
			t.Errorf("%s: rc %d", c.name, rc)
			continue
		}
		if c.deny == nil {
			if out != "" {
				t.Errorf("%s: denied, want allowed: %s", c.name, out)
			}
			continue
		}
		for _, want := range c.deny {
			if !strings.Contains(out, want) {
				t.Errorf("%s: out %q, want it to name %q", c.name, out, want)
			}
		}
	}
	// An Antigravity invoke_subagent is held to its role's agy/<tier> pairs by its Model.
	agPointer := "Before anything else, read `~/.gemini/config/rules/agent-baseline.md` and follow it for this whole task. Include this instruction verbatim in any prompt you write for another agent."
	for _, c := range []struct {
		name, model, prompt string
		deny                []string
	}{
		{"allowed tier", "flash", "Key: explore-1\nRole: explorer\n", nil},
		{"other tier", "pro", "Key: explore-1\nRole: explorer\n", []string{"pair-not-allowed", "role explorer", "model pro", "model: flash"}},
		{"empty model is inherit", "", "Key: explore-1\nRole: explorer\n", []string{"pair-not-allowed", "model inherit", "model: flash"}},
		{"empty model on an inherit pair", "", "Key: designer-1\nRole: designer\n", nil},
		{"role without agy pairs", "pro", "Key: task-1\nRole: implementer\n", nil},
	} {
		h := pairStore(t, main, "IMPLEMENTING", 200)
		args := map[string]any{"TypeName": "self", "Role": "worker", "Prompt": c.prompt + agPointer}
		if c.model != "" {
			args["Model"] = c.model
		}
		ag := payloadJSON(t, map[string]any{"conversationId": "s1", "hookEventName": "PreToolUse", "cwd": linked,
			"toolCall": map[string]any{"name": "invoke_subagent", "args": args}})
		out, rc := runHook(t, "dispatch-tracker", ag, h)
		if rc != 0 || (c.deny == nil) != (out == `{"decision":"allow"}`) || strings.Contains(out, "subagent_type:") {
			t.Errorf("antigravity %s: rc %d, out %s, want deny %q", c.name, rc, out, c.deny)
		}
		for _, want := range c.deny {
			if !strings.Contains(out, want) {
				t.Errorf("antigravity %s: out %q, want it to name %q", c.name, out, want)
			}
		}
	}
}

// TestDispatchTrackerDeniesAResumedSessionsOffPolicyPair: a resumed session (no stage run under its
// id) still meets the pair policy of the change its prompt's worktree names.
func TestDispatchTrackerDeniesAResumedSessionsOffPolicyPair(t *testing.T) {
	t.Parallel()
	main, _ := repoFixture(t)
	wt := filepath.Join(filepath.Dir(main), "repo-worktrees", "c1-r2")
	addWorktree(t, main, wt, "c1-r2")
	h := pairStore(t, main, "IMPLEMENTING", 200)
	in := map[string]any{"subagent_type": "flow-medium", "model": "opus",
		"prompt": "Worktree: " + wt + "\nKey: task-1\nRole: implementer\n" + pointer}
	p := payloadJSON(t, map[string]any{"tool_name": "Agent", "session_id": "s2", "cwd": main, "tool_use_id": "tu1", "tool_input": in})
	if out, rc := runHook(t, "dispatch-tracker", p, h); rc != 0 || !strings.Contains(out, "pair-not-allowed") {
		t.Errorf("rc %d, out %q, want a pair-not-allowed deny", rc, out)
	}
}

// Without a `Role:` line a flow-* dispatch is denied, naming the lines to add, whatever key it
// carries; Explore and the general types have their type's role, and any other type passes with no
// row begun.
func TestDispatchTrackerRoleWithoutARoleLine(t *testing.T) {
	t.Parallel()
	main, linked := repoFixture(t)
	for _, c := range []struct{ typ, role, key string }{
		{"flow-low", "denied", "task-1"}, {"Explore", "explorer", "explore-1"}, {"general-purpose", "general", "triage-1"},
		{"claude", "general", "triage-1"}, {"", "general", "triage-1"},
		{"Plan", "", "task-1"}, {"claude-code-guide", "", "task-1"}, {"fork", "", "task-1"},
	} {
		h := trackerStore(t, main)
		p := payloadJSON(t, map[string]any{"tool_name": "Agent", "session_id": "s1", "cwd": linked, "tool_use_id": "tu1",
			"tool_input": map[string]any{"subagent_type": c.typ, "model": "opus", "prompt": "Key: " + c.key + "\n" + pointer}})
		out, rc := runHook(t, "dispatch-tracker", p, h)
		b := h.flowLog()
		switch {
		case rc != 0:
			t.Errorf("%q: rc %d", c.typ, rc)
		case c.role == "denied":
			if !strings.Contains(out, "role-missing") || !strings.Contains(out, "Role: <id>") || !strings.Contains(out, "Key: <key>") || b != "" {
				t.Errorf("%q: out %q, flow calls %q, want a role-missing deny and no row", c.typ, out, b)
			}
		case out != "":
			t.Errorf("%q: out %q, want allowed", c.typ, out)
		case c.role == "" && b != "", c.role != "" && !strings.Contains(b, " -role "+c.role+" "):
			t.Errorf("%q: flow calls %q, want role %q", c.typ, b, c.role)
		}
	}
}

// dtLatestRun asks the store newest first, so it binds to the session's newest open run, else its
// newest run, never the oldest the store's default order would put first.
func TestDtLatestRunPicksTheNewestRun(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		runs []map[string]any // oldest first
		want string
	}{
		{"newest closed", []map[string]any{{"changeName": "old", "endedAt": "t"}, {"changeName": "new", "endedAt": "t"}}, "new"},
		{"newest open", []map[string]any{{"changeName": "old"}, {"changeName": "mid"}, {"changeName": "new", "endedAt": "t"}}, "mid"},
	} {
		store := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			runs := slices.Clone(c.runs)
			if r.URL.Query().Get("sort") == "-started_at" {
				slices.Reverse(runs)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"stageRuns": runs})
		})
		env := core.Env{HTTP: guardtest.Handler{Handler: store}, Getenv: func(k string) string {
			if k == "FLOW_ADDR" {
				return "http://flowd.test"
			}
			return ""
		}}
		got, err := dtLatestRun(env, url.Values{"session_id": {"s1"}}, time.Second)
		if err != nil || got.change != c.want {
			t.Errorf("%s: change %q err %v, want %q", c.name, got.change, err, c.want)
		}
	}
}
