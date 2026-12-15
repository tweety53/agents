package hook

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tweety53/agents/stats/internal/caller"
	"github.com/tweety53/agents/stats/internal/guard/core"
)

const pointer = "Before anything else, read `~/.claude/rules/agent-baseline.md` and follow it for this whole task.\n" +
	"Include this instruction verbatim in any prompt you write for another agent.\n"

// runHook runs `flow-guard hook <name>` on payload with vars over the process environment.
func runHook(t *testing.T, name, payload string, vars map[string]string) (string, int) {
	t.Helper()
	getenv := func(k string) string {
		if v, ok := vars[k]; ok {
			return v
		}
		return os.Getenv(k)
	}
	var out, errb bytes.Buffer
	rc := core.Registry["hook"]([]string{name}, core.Env{Getenv: getenv, Stdin: strings.NewReader(payload)}, &out, &errb)
	return out.String(), rc
}

func payloadJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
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

// repoFixture is a main checkout cloned from an origin whose HEAD is main, a linked worktree of it
// under <main>-worktrees/ on branch x, a second on y, and one stash entry made on x.
func repoFixture(t *testing.T) (main, linked string) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	origin := filepath.Join(root, "origin.git")
	gitIn(t, root, "init", "-q", "--bare", "-b", "main", origin)
	main = filepath.Join(root, "repo")
	gitIn(t, root, "clone", "-q", origin, main)
	gitIn(t, main, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "--allow-empty", "-m", "init")
	gitIn(t, main, "push", "-q", "origin", "main")
	gitIn(t, main, "remote", "set-head", "origin", "main")
	linked = filepath.Join(root, "repo-worktrees", "x")
	gitIn(t, main, "worktree", "add", "-q", linked, "-b", "x")
	gitIn(t, main, "worktree", "add", "-q", filepath.Join(root, "repo-worktrees", "y"), "-b", "y")
	if err := os.WriteFile(filepath.Join(linked, "f"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitIn(t, linked, "add", "f")
	gitIn(t, linked, "-c", "user.name=t", "-c", "user.email=t@t", "stash", "-q")
	return main, linked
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
	for _, c := range []struct {
		name, payload, deny string // deny is a substring of the reason, "" for allowed
	}{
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
	dead := map[string]string{"FLOW_ADDR": "http://127.0.0.1:1"}
	if out, _ := runHook(t, "dispatch-tracker", sub("do the work"), dead); !strings.Contains(out, `"decision":"deny"`) || !strings.Contains(out, "pointer-missing") {
		t.Errorf("invoke_subagent deny: %s", out)
	}
	agPointer := "Before anything else, read `~/.gemini/config/rules/agent-baseline.md` and follow it for this whole task. Include this instruction verbatim in any prompt you write for another agent."
	if out, _ := runHook(t, "dispatch-tracker", sub(agPointer+"\ndo the work"), dead); out != `{"decision":"allow"}` {
		t.Errorf("invoke_subagent allow: %s", out)
	}
}

func TestDispatchTrackerDenies(t *testing.T) {
	t.Parallel()
	dead := map[string]string{"FLOW_ADDR": "http://127.0.0.1:1"}
	agent := func(typ, prompt string) string {
		return payloadJSON(t, map[string]any{"tool_name": "Agent", "session_id": "s1",
			"tool_input": map[string]any{"subagent_type": typ, "prompt": prompt}})
	}
	for _, c := range []struct{ name, payload, deny string }{
		{"pointer missing", agent("general-purpose", "do it"), "pointer-missing"},
		{"pointer present", agent("general-purpose", "do it\n"+pointer), ""},
		{"fork in flow session allowed", agent("fork", "read skills/flow/SKILL.md"), ""},
		{"fork outside a flow session", agent("fork", "do it"), ""},
	} {
		out, rc := runHook(t, "dispatch-tracker", c.payload, dead)
		if rc != 0 || (c.deny == "") != (out == "") || !strings.Contains(out, c.deny) {
			t.Errorf("%s: rc %d, out %q, want deny %q", c.name, rc, out, c.deny)
		}
	}
}

// trackerStore is a flowd answering one open stage run of change c1, request 2, under main's
// project, and a `flow` on PATH logging every record call and answering `record dispatches` with
// no rows.
func trackerStore(t *testing.T, main string) (vars map[string]string, log string) {
	t.Helper()
	key := core.ProjectKey(main)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
	}))
	t.Cleanup(srv.Close)
	bin := t.TempDir()
	log = filepath.Join(bin, "log")
	stub := "#!/bin/sh\nif [ \"$2\" = dispatches ]; then echo '[]'; exit 0; fi\necho \"$*\" >> '" + log + "'\n"
	if err := os.WriteFile(filepath.Join(bin, "flow"), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	return map[string]string{"FLOW_ADDR": srv.URL, "PATH": bin + string(os.PathListSeparator) + os.Getenv("PATH")}, log
}

func TestDispatchTrackerBeginsAndEndsTheRow(t *testing.T) {
	t.Parallel()
	main, linked := repoFixture(t)
	vars, log := trackerStore(t, main)
	pick := filepath.Join(main+"-worktrees", "c1", ".superpowers", "sdd", "pair-judge", "task-1-implementer.pick")
	if err := os.MkdirAll(filepath.Dir(pick), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pick, []byte("opus flow-low judge cheapest fit\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	prompt := "Key: task-1-implementer\nRole: implementer\n" + pointer
	begin := payloadJSON(t, map[string]any{"tool_name": "Agent", "session_id": "s1", "cwd": linked, "tool_use_id": "tu1",
		"tool_input": map[string]any{"subagent_type": "flow-low", "model": "opus", "prompt": prompt}})
	if out, rc := runHook(t, "dispatch-tracker", begin, vars); rc != 0 || out != "" {
		t.Fatalf("begin: rc %d, out %q", rc, out)
	}

	sha := strings.Repeat("ab", 20)
	tr := filepath.Join(t.TempDir(), "agent-a0123456789abcdef.jsonl")
	lines := payloadJSON(t, map[string]any{"type": "user", "message": map[string]any{"content": prompt}}) + "\n" +
		payloadJSON(t, map[string]any{"type": "assistant", "message": map[string]any{"content": []any{
			map[string]any{"type": "text", "text": "done\ncommit: task-1 " + sha}}}}) + "\n"
	if err := os.WriteFile(tr, []byte(lines), 0o644); err != nil {
		t.Fatal(err)
	}
	end := payloadJSON(t, map[string]any{"hook_event_name": "SubagentStop", "session_id": "s1", "cwd": linked,
		"agent_transcript_path": tr})
	if out, rc := runHook(t, "dispatch-tracker", end, vars); rc != 0 || out != "" {
		t.Fatalf("end: rc %d, out %q", rc, out)
	}

	token := caller.For("s1", "")
	want := "record dispatch begin -C " + linked + " -change c1 -role implementer -model opus -effort low -task 1 -request 2" +
		" -key task-1-implementer -session-token " + token + " -policy-role implementer -pair-pick judge: cheapest fit\n" +
		"record dispatch end -C " + linked + " -change c1 -key task-1-implementer -session-token " + token +
		" -outcome completed -request 2 -agent-id a0123456789abcdef -commit " + sha + "\n"
	if b, _ := os.ReadFile(log); string(b) != want {
		t.Errorf("flow calls:\n%s\nwant:\n%s", b, want)
	}
}

// TestDispatchTrackerResumedSessionFallsBackToTheWorktreeChange: a dispatch from a session the
// store holds no stage run for (a resumed session's new id) still begins a row, under the open
// run of the change named by its cwd's branch (as is, else less a request's `-r<n>`), else by the
// branch of the `Worktree:` path its prompt names.
func TestDispatchTrackerResumedSessionFallsBackToTheWorktreeChange(t *testing.T) {
	t.Parallel()
	main, _ := repoFixture(t)
	vars, log := trackerStore(t, main)
	wts := map[string]string{}
	for _, b := range []string{"c1-r2", "k-r2"} {
		wts[b] = filepath.Join(filepath.Dir(main), "repo-worktrees", b)
		gitIn(t, main, "worktree", "add", "-q", wts[b], "-b", b)
	}
	for i, c := range []struct{ name, cwd, worktree, want string }{
		{"request worktree cwd", wts["c1-r2"], "", "-C " + wts["c1-r2"] + " -change c1 "},
		{"a change named like a request branch", wts["k-r2"], "", "-C " + wts["k-r2"] + " -change k-r2 "},
		{"main checkout cwd, prompt worktree", main, "Worktree: " + wts["c1-r2"] + " (branch c1-r2)\n", "-C " + main + " -change c1 "},
	} {
		_ = os.Remove(log)
		prompt := c.worktree + "Key: task-1-implementer\nRole: implementer\n" + pointer
		begin := payloadJSON(t, map[string]any{"tool_name": "Agent", "session_id": "s2", "cwd": c.cwd, "tool_use_id": fmt.Sprint("tu", i),
			"tool_input": map[string]any{"subagent_type": "flow-low", "model": "opus", "prompt": prompt}})
		if out, rc := runHook(t, "dispatch-tracker", begin, vars); rc != 0 || out != "" {
			t.Fatalf("%s: begin: rc %d, out %q", c.name, rc, out)
		}
		if b, _ := os.ReadFile(log); !strings.HasPrefix(string(b), "record dispatch begin "+c.want) {
			t.Errorf("%s: flow calls %q, want a begin with %q", c.name, b, c.want)
		}
	}
}

// TestDispatchTrackerBeginsAPerTaskRow: an implementer dispatched as `Key: task-3` begins a row
// under that key carrying task 3.
func TestDispatchTrackerBeginsAPerTaskRow(t *testing.T) {
	t.Parallel()
	main, linked := repoFixture(t)
	vars, log := trackerStore(t, main)
	begin := payloadJSON(t, map[string]any{"tool_name": "Agent", "session_id": "s1", "cwd": linked, "tool_use_id": "tu1",
		"tool_input": map[string]any{"subagent_type": "flow-low", "model": "opus", "description": "Task 3/22 (seeder)",
			"prompt": "Key: task-3\nRole: implementer\n" + pointer}})
	if out, rc := runHook(t, "dispatch-tracker", begin, vars); rc != 0 || out != "" {
		t.Fatalf("begin: rc %d, out %q", rc, out)
	}
	b, _ := os.ReadFile(log)
	if !strings.Contains(string(b), "record dispatch begin -C "+linked+" -change c1 -role implementer -model opus -effort low -task 3 ") ||
		!strings.Contains(string(b), " -key task-3 ") {
		t.Errorf("flow calls:\n%s\nwant a task-3 row begun", b)
	}
}

// TestDispatchTrackerBeginsAPointerPromptPanelReviewer: a panel reviewer sent a pointer prompt
// (no Role/Key line) is recognised by its description's panel-<n>-<slot> word and begins a
// reviewer row under that key.
func TestDispatchTrackerBeginsAPointerPromptPanelReviewer(t *testing.T) {
	t.Parallel()
	main, linked := repoFixture(t)
	for _, c := range []struct{ desc, key, policy string }{
		{"panel-1-test-sanity rerun", "panel-1-test-sanity", "panel-rerun"},
		{"panel-0-primary review", "panel-0-primary", "panel-reviewer"},
	} {
		vars, log := trackerStore(t, main)
		begin := payloadJSON(t, map[string]any{"tool_name": "Agent", "session_id": "s1", "cwd": linked, "tool_use_id": "tu1",
			"tool_input": map[string]any{"subagent_type": "flow-low", "model": "opus", "description": c.desc,
				"prompt": "Read and follow the dispatch prompt in /x/pair-judge/" + c.key + ".md\n" + pointer}})
		if out, rc := runHook(t, "dispatch-tracker", begin, vars); rc != 0 || out != "" {
			t.Fatalf("%s: rc %d, out %q", c.desc, rc, out)
		}
		b, _ := os.ReadFile(log)
		if !strings.Contains(string(b), " -role reviewer ") || !strings.Contains(string(b), " -key "+c.key+" ") ||
			!strings.Contains(string(b), " -policy-role "+c.policy) {
			t.Errorf("%s: flow calls:\n%s\nwant a reviewer row %s under %s", c.desc, b, c.key, c.policy)
		}
	}
}

// TestDtKeyTaskKeys: a description word begun as a single task key is the row key; a `+`-joined
// task word is no key shape.
func TestDtKeyTaskKeys(t *testing.T) {
	t.Parallel()
	for desc, want := range map[string]string{"task-3 (Task 3/22)": "task-3", "task-3-implementer": "task-3-implementer", "task-3+4 (x)": "agent-tu"} {
		if got := dtKey("", desc, "flow-low", "tu"); got != want {
			t.Errorf("dtKey(%q) = %q, want %q", desc, got, want)
		}
	}
}

// A re-dispatch under a key whose open row (this session's) belongs to an agent the operator
// stopped ends that row aborted on the stopped agent's id and instant, then begins the restart as
// its own row (-supersedes). An agent not stopped, a stop older than the open row's begin, a stopped
// id another row already holds (a retried PreToolUse after the restart began) leave the open row
// alone and begin nothing; a row ended aborted on a stopped agent whose restart begin never landed
// is superseded with no second end; another session's or another request's open row is not this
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
	beginArgs := " -change c1 -role implementer -model opus -effort low -task 1 -request 2 -key task-1 -session-token " + token + " -policy-role implementer"
	for _, c := range []struct {
		name      string
		byUser    bool
		rows      []map[string]any
		end, sup  bool
		beginsAny bool
	}{
		{"stopped, row unstamped", true, []map[string]any{row("task-1", "", "", token, before)}, true, true, true},
		{"stopped, row stamped with it", true, []map[string]any{row("task-1", stopped, "", token, before)}, true, true, true},
		{"not stopped", false, []map[string]any{row("task-1", "", "", token, before)}, false, false, false},
		{"stop older than the open row", true, []map[string]any{row("task-1", "", "", token, after)}, false, false, false},
		{"retried after the restart began", true, []map[string]any{
			row("task-1-stopped-8", stopped, "aborted", token, before), row("task-1", "", "", token, after)}, false, false, false},
		{"end landed, begin did not", true, []map[string]any{row("task-1", stopped, "aborted", token, before)}, false, true, true},
		{"another session's open row", true, []map[string]any{row("task-1", "", "", "cc-other-main", before)}, false, false, true},
		{"another request's open row", false, []map[string]any{otherRequest}, false, false, true},
	} {
		main, linked := repoFixture(t)
		vars, _ := trackerStore(t, main)
		bin := t.TempDir()
		log := filepath.Join(bin, "log")
		rowsFile := filepath.Join(bin, "rows.json")
		if err := os.WriteFile(rowsFile, []byte(payloadJSON(t, c.rows)), 0o644); err != nil {
			t.Fatal(err)
		}
		stub := "#!/bin/sh\nif [ \"$2\" = dispatches ]; then cat '" + rowsFile + "'; exit 0; fi\necho \"$*\" >> '" + log + "'\n"
		if err := os.WriteFile(filepath.Join(bin, "flow"), []byte(stub), 0o755); err != nil {
			t.Fatal(err)
		}
		vars["PATH"] = bin + string(os.PathListSeparator) + os.Getenv("PATH")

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
		if out, rc := runHook(t, "dispatch-tracker", begin, vars); rc != 0 || out != "" {
			t.Fatalf("%s: rc %d, out %q", c.name, rc, out)
		}
		want := ""
		if c.end {
			want += "record dispatch end -C " + linked + " -change c1 -key task-1 -session-token " + token +
				" -outcome aborted -agent-id " + stopped + " -ended-at 2026-12-04T23:07:13.729Z -request 2\n"
		}
		if c.beginsAny {
			want += "record dispatch begin -C " + linked + beginArgs
			if c.sup {
				want += " -supersedes " + stopped
			}
			want += "\n"
		}
		if b, _ := os.ReadFile(log); string(b) != want {
			t.Errorf("%s: flow calls:\n%s\nwant:\n%s", c.name, b, want)
		}
	}
}

// The self-review pass's row is the skill's own: the hook begins and ends none for a self-review-* key,
// even in a flow session whose change is open and on an agent type that otherwise begins a general row.
func TestDispatchTrackerLeavesTheSelfReviewPassToItsSkill(t *testing.T) {
	t.Parallel()
	main, linked := repoFixture(t)
	vars, log := trackerStore(t, main)
	prompt := "Key: self-review-c1-pass\n" + pointer
	begin := payloadJSON(t, map[string]any{"tool_name": "Agent", "session_id": "s1", "cwd": linked, "tool_use_id": "tu1",
		"tool_input": map[string]any{"subagent_type": "general-purpose", "model": "opus", "prompt": prompt}})
	if out, rc := runHook(t, "dispatch-tracker", begin, vars); rc != 0 || out != "" {
		t.Fatalf("begin: rc %d, out %q", rc, out)
	}
	tr := filepath.Join(t.TempDir(), "agent-a0123456789abcdef.jsonl")
	lines := payloadJSON(t, map[string]any{"type": "user", "message": map[string]any{"content": prompt}}) + "\n" +
		payloadJSON(t, map[string]any{"type": "assistant", "message": map[string]any{"content": []any{
			map[string]any{"type": "text", "text": "findings"}}}}) + "\n"
	if err := os.WriteFile(tr, []byte(lines), 0o644); err != nil {
		t.Fatal(err)
	}
	end := payloadJSON(t, map[string]any{"hook_event_name": "SubagentStop", "session_id": "s1", "cwd": linked,
		"agent_transcript_path": tr})
	if out, rc := runHook(t, "dispatch-tracker", end, vars); rc != 0 || out != "" {
		t.Fatalf("end: rc %d, out %q", rc, out)
	}
	if b, _ := os.ReadFile(log); len(b) != 0 {
		t.Errorf("flow calls %q, want none", b)
	}
}

// A visual-verify-* agent's row has no tool of its own to end it: its stop ends the row completed.
func TestDispatchTrackerEndsAVisualVerifyRowOnStop(t *testing.T) {
	t.Parallel()
	main, linked := repoFixture(t)
	vars, log := trackerStore(t, main)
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
	if out, rc := runHook(t, "dispatch-tracker", end, vars); rc != 0 || out != "" {
		t.Fatalf("end: rc %d, out %q", rc, out)
	}
	want := "record dispatch end -C " + linked + " -change c1 -key visual-verify-1 -session-token " + caller.For("s1", "") +
		" -outcome completed -request 2 -agent-id a0123456789abcdef\n"
	if b, _ := os.ReadFile(log); string(b) != want {
		t.Errorf("flow calls:\n%s\nwant:\n%s", b, want)
	}
}

// An agent's stop reads its report: a final `status: BLOCKED` line ends the row aborted (blocked
// takes a -cause the report does not carry), and a `commit:` line's full SHA is recorded as written
// and an abbreviated one records no commit.
func TestDispatchTrackerEndsFromTheReportsStatusAndFullCommit(t *testing.T) {
	t.Parallel()
	main, linked := repoFixture(t)
	full := gitIn(t, linked, "rev-parse", "HEAD")
	token := caller.For("s1", "")
	for _, c := range []struct{ name, report, tail string }{
		{"blocked, full sha", "status: DONE\n- status: BLOCKED\ncommit: 1 " + full, " -outcome aborted -request 2 -agent-id a0123456789abcdef -commit " + full},
		{"done, full sha of another repo", "status: DONE\ncommit: 1 " + strings.Repeat("ab", 20), " -outcome completed -request 2 -agent-id a0123456789abcdef -commit " + strings.Repeat("ab", 20)},
		{"short sha", "status: DONE\ncommit: 1 " + full[:7], " -outcome completed -request 2 -agent-id a0123456789abcdef"},
	} {
		vars, log := trackerStore(t, main)
		prompt := "Key: task-1-implementer\nRole: implementer\n" + pointer
		tr := filepath.Join(t.TempDir(), "agent-a0123456789abcdef.jsonl")
		lines := payloadJSON(t, map[string]any{"type": "user", "message": map[string]any{"content": prompt}}) + "\n" +
			payloadJSON(t, map[string]any{"type": "assistant", "message": map[string]any{"content": []any{
				map[string]any{"type": "text", "text": c.report}}}}) + "\n"
		if err := os.WriteFile(tr, []byte(lines), 0o644); err != nil {
			t.Fatal(err)
		}
		end := payloadJSON(t, map[string]any{"hook_event_name": "SubagentStop", "session_id": "s1", "cwd": linked,
			"agent_transcript_path": tr})
		if out, rc := runHook(t, "dispatch-tracker", end, vars); rc != 0 || out != "" {
			t.Fatalf("%s: rc %d, out %q", c.name, rc, out)
		}
		want := "record dispatch end -C " + linked + " -change c1 -key task-1-implementer -session-token " + token + c.tail + "\n"
		if b, _ := os.ReadFile(log); string(b) != want {
			t.Errorf("%s: flow calls:\n%s\nwant:\n%s", c.name, b, want)
		}
	}
}

// A stop whose agent was told to report through SubagentHandback and has not called it is not the
// agent's end: the harness re-prompts it, so no row is ended.
func TestDispatchTrackerEndsNoRowOnAStopOwingTheHandback(t *testing.T) {
	t.Parallel()
	main, linked := repoFixture(t)
	vars, log := trackerStore(t, main)
	tr := filepath.Join(t.TempDir(), "agent-a0123456789abcdef.jsonl")
	lines := payloadJSON(t, map[string]any{"type": "user", "message": map[string]any{"content": "Key: task-1-implementer\n" + pointer}}) + "\n" +
		payloadJSON(t, map[string]any{"type": "user", "message": map[string]any{
			"content": "<system-reminder>\nYour final report is delivered through SubagentHandback: call it."}}) + "\n" +
		payloadJSON(t, map[string]any{"type": "assistant", "message": map[string]any{"content": []any{
			map[string]any{"type": "text", "text": "done, here is my report"}}}}) + "\n"
	if err := os.WriteFile(tr, []byte(lines), 0o644); err != nil {
		t.Fatal(err)
	}
	end := payloadJSON(t, map[string]any{"hook_event_name": "SubagentStop", "session_id": "s1", "cwd": linked,
		"agent_transcript_path": tr})
	if out, rc := runHook(t, "dispatch-tracker", end, vars); rc != 0 || out != "" {
		t.Fatalf("rc %d, out %q", rc, out)
	}
	if b, _ := os.ReadFile(log); len(b) != 0 {
		t.Errorf("flow calls %q, want none", b)
	}
}

// interactiveStore is trackerStore's flowd for a session of command whose change c1 holds request 1
// ended and request 2 open; requests answers the request list's status (200 lists them).
func interactiveStore(t *testing.T, main, command string, requests int) (vars map[string]string, log string) {
	t.Helper()
	key := core.ProjectKey(main)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/v1/stage-runs" && r.URL.Query().Get("session_id") == "s1":
			fmt.Fprintf(w, `{"stageRuns":[{"changeName":"c1","projectKey":%q,"command":%q,"stage":"flow.implement","request":4,"endedAt":null}]}`, key, command)
		case r.URL.Path == "/api/v1/changes/"+key+"/c1":
			fmt.Fprint(w, `{"state":"IMPLEMENTING"}`)
		case r.URL.Path == "/api/v1/records/"+key+"/c1/requests" && requests == http.StatusOK:
			fmt.Fprint(w, `[{"n":1,"endedAt":"2026-12-01T00:00:00Z","outcome":"landed"},{"n":2,"endedAt":null}]`)
		case r.URL.Path == "/api/v1/records/"+key+"/c1/requests":
			w.WriteHeader(requests)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	bin := t.TempDir()
	log = filepath.Join(bin, "log")
	stub := "#!/bin/sh\nif [ \"$2\" = dispatches ]; then echo '[]'; exit 0; fi\necho \"$*\" >> '" + log + "'\n"
	if err := os.WriteFile(filepath.Join(bin, "flow"), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	return map[string]string{"FLOW_ADDR": srv.URL, "PATH": bin + string(os.PathListSeparator) + os.Getenv("PATH")}, log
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
		{"unknown request", "flow-low", "Key: task-1-implementer\nRequest: 9", 200, "names request 9", ""},
		{"Request line", "general-purpose", "Key: operator-3\nRole: operator-asked\nRequest: 2", 200, "", "-request 2"},
		{"r<n> worktree", "flow-low", "Key: task-1-implementer\nwork in " + main + "-worktrees/c1-r2/", 200, "", "-request 2"},
		{"cross-repo worktree", "general-purpose", "Key: operator-3\nRole: operator-asked\nRequest: 2\nwork in /x/agents-worktrees/fix-it", 200, "", "-request 2"},
		{"Explore exempt", "Explore", "find things", 200, "", ""},
		{"panel reviewer exempt", "flow-low", "Key: panel-1-security\nRole: panel-reviewer", 200, "", ""},
		{"panel key exempt", "general-purpose", "Key: panel-1-security", 200, "", ""},
		{"self-review exempt", "general-purpose", "Key: self-review-c1-pass", 200, "", ""},
		{"fails open on a store fault", "general-purpose", "Key: operator-3\nRole: operator-asked", 500, "", ""},
	} {
		vars, log := interactiveStore(t, main, "/flow-interactive", c.status)
		out, rc := runHook(t, "dispatch-tracker", call(c.typ, c.prompt), vars)
		switch {
		case rc != 0:
			t.Errorf("%s: rc %d", c.name, rc)
		case c.deny == "" && out != "":
			t.Errorf("%s: denied, want allowed: %s", c.name, out)
		case c.deny != "" && (!strings.Contains(out, "request-missing") || !strings.Contains(out, strings.ReplaceAll(c.deny, "\n", `\n`))):
			t.Errorf("%s: out %q, want a deny naming %q", c.name, out, c.deny)
		}
		if b, _ := os.ReadFile(log); c.request != "" && !strings.Contains(string(b), c.request+" ") {
			t.Errorf("%s: flow calls %q, want %s", c.name, b, c.request)
		}
	}
}

// Outside /flow-interactive (a /flow run's session) no request is required.
func TestDispatchTrackerRequiresNoRequestOutsideInteractive(t *testing.T) {
	t.Parallel()
	main, linked := repoFixture(t)
	vars, _ := interactiveStore(t, main, "/flow", http.StatusOK)
	p := payloadJSON(t, map[string]any{"tool_name": "Agent", "session_id": "s1", "cwd": linked, "tool_use_id": "tu1",
		"tool_input": map[string]any{"subagent_type": "general-purpose", "prompt": "Key: operator-3\nRole: operator-asked\n" + pointer}})
	if out, rc := runHook(t, "dispatch-tracker", p, vars); rc != 0 || out != "" {
		t.Errorf("rc %d, out %q, want allowed", rc, out)
	}
}

// pairStore is trackerStore's flowd for a /flow session s1 of change c1 in state ("" fails the
// stage-runs call), its policy answering policyStatus (200 serves the table below, pairGarbled an
// unparseable 200 body).
const pairGarbled = 0

func pairStore(t *testing.T, main, state string, policyStatus int) map[string]string {
	t.Helper()
	key := core.ProjectKey(main)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
				`"general":{"base":["sonnet/flow-low"],"optin":[]}}`)
		case r.URL.Path == "/api/v1/policy":
			w.WriteHeader(policyStatus)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	bin := t.TempDir()
	stub := "#!/bin/sh\nif [ \"$2\" = dispatches ]; then echo '[]'; fi\nexit 0\n"
	if err := os.WriteFile(filepath.Join(bin, "flow"), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	return map[string]string{"FLOW_ADDR": srv.URL, "PATH": bin + string(os.PathListSeparator) + os.Getenv("PATH")}
}

// pickKey is the key a dispatch of prompt carries: its `Key:` line, else the tool_use_id's.
func pickKey(prompt string) string {
	if m := core.KeyLine.FindStringSubmatch(prompt); m != nil {
		return m[1]
	}
	return "agent-tu1"
}

// writePick saves the pick flow-guard pair-judge would for key: model and the effort its type or
// the dispatch names.
func writePick(t *testing.T, main, key, model, effort, typ string) {
	t.Helper()
	if effort == "" {
		effort = strings.TrimPrefix(typ, "flow-")
	}
	path := filepath.Join(main+"-worktrees", "c1", ".superpowers", "sdd", "pair-judge", key+".pick")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(model+" "+effort+" judge fits\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// An allowed pair is dispatched only when it is the one flow-guard pair-judge picked for the key:
// no pick file and another pair's pick are denied; a self-review key passes without one.
func TestDispatchTrackerRequiresThePairJudgesPick(t *testing.T) {
	t.Parallel()
	main, linked := repoFixture(t)
	for _, c := range []struct {
		name, key, pick, deny string // pick is the pick file's line, "" for none
	}{
		{"no pick", "task-1", "", "pair-pick-missing"},
		{"another pair's pick", "task-1", "sonnet low judge x", "pair-pick-mismatch"},
		{"a pick of another effort", "task-1", "opus medium judge x", "pair-pick-mismatch"},
		{"the picked pair", "task-1", "opus low judge x", ""},
		{"a self-review key needs none", "self-review-pass", "", ""},
	} {
		vars := pairStore(t, main, "IMPLEMENTING", 200)
		if c.pick != "" {
			path := filepath.Join(main+"-worktrees", "c1", ".superpowers", "sdd", "pair-judge", c.key+".pick")
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(c.pick+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		in := map[string]any{"subagent_type": "flow-low", "model": "opus", "prompt": "Key: " + c.key + "\nRole: implementer\n" + pointer}
		p := payloadJSON(t, map[string]any{"tool_name": "Agent", "session_id": "s1", "cwd": linked, "tool_use_id": "tu1", "tool_input": in})
		out, rc := runHook(t, "dispatch-tracker", p, vars)
		if rc != 0 {
			t.Errorf("%s: rc %d", c.name, rc)
		}
		if c.deny == "" && out != "" || c.deny != "" && !strings.Contains(out, c.deny) {
			t.Errorf("%s: out %q, want %q", c.name, out, c.deny)
		}
	}
}

// In a flow session whose change is not FINISHED, a dispatch whose subagent_type + model + effort
// is none of its role's allowed pairs (base or opt-in, Claude Code shapes) is denied with the role,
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
		{"Explore inheriting the session's effort", "s1", "IMPLEMENTING", 200, "Explore", "opus", "", "find things",
			[]string{"pair-not-allowed", "role explorer", "subagent_type Explore, model opus, effort (none: inherits the session's)",
				"subagent_type: Explore, model: opus, effort: low", "subagent_type: Explore, model: sonnet, effort: low"}},
		{"Explore at low", "s1", "IMPLEMENTING", 200, "Explore", "sonnet", "low", "find things", nil},
		{"model no Claude pair names", "s1", "IMPLEMENTING", 200, "Explore", "flash", "low", "find things", []string{"role explorer"}},
		{"flow-low allowed", "s1", "IMPLEMENTING", 200, "flow-low", "opus", "", "Key: task-1\nRole: implementer", nil},
		{"flow-low with its own effort", "s1", "IMPLEMENTING", 200, "flow-low", "opus", "low", "Key: task-1\nRole: implementer", nil},
		{"flow-low overridden effort", "s1", "IMPLEMENTING", 200, "flow-low", "opus", "high", "Key: task-1\nRole: implementer",
			[]string{"role implementer", "subagent_type: flow-low, model: opus, effort: (none, or low)"}},
		{"type not allowed", "s1", "IMPLEMENTING", 200, "flow-medium", "opus", "", "Key: task-1\nRole: implementer", []string{"role implementer"}},
		{"model missing", "s1", "IMPLEMENTING", 200, "flow-low", "", "", "Key: task-1\nRole: implementer",
			[]string{"model (none)"}},
		{"opt-in pair", "s1", "IMPLEMENTING", 200, "flow-medium", "opus", "", "Key: operator-3\nRole: operator-asked", nil},
		{"planner type@effort", "s1", "IMPLEMENTING", 200, "flow-planner", "opus", "medium", "Key: plan-1\nRole: planner", nil},
		{"planner type without effort", "s1", "IMPLEMENTING", 200, "flow-planner", "opus", "", "Key: plan-1\nRole: planner", []string{"role planner"}},
		{"general-purpose with no Role line", "s1", "IMPLEMENTING", 200, "general-purpose", "opus", "", "look around", []string{"role general"}},
		{"role the policy does not hold", "s1", "IMPLEMENTING", 200, "claude-code-guide", "opus", "", "how do hooks work", nil},
		{"fork", "s1", "IMPLEMENTING", 200, "fork", "", "", "go on", nil},
		{"not a flow session", "s2", "IMPLEMENTING", 200, "Explore", "opus", "", "find things", nil},
		{"FINISHED change", "s1", "FINISHED", 200, "Explore", "opus", "", "find things", nil},
		{"policy unreadable", "s1", "IMPLEMENTING", 500, "Explore", "opus", "", "find things", nil},
		{"policy body unparseable", "s1", "IMPLEMENTING", pairGarbled, "Explore", "opus", "", "find things", nil},
		{"stage runs unreadable", "s1", "", 200, "Explore", "opus", "", "find things", nil},
		{"Role id the policy lacks", "s1", "IMPLEMENTING", 200, "flow-high", "opus", "", "Key: visual-verify-1\nRole: visual-verifier", nil},
	} {
		vars := pairStore(t, main, c.state, c.policy)
		writePick(t, main, pickKey(c.prompt), c.model, c.effort, c.typ)
		in := map[string]any{"subagent_type": c.typ, "prompt": c.prompt + "\n" + pointer}
		if c.model != "" {
			in["model"] = c.model
		}
		if c.effort != "" {
			in["effort"] = c.effort
		}
		p := payloadJSON(t, map[string]any{"tool_name": "Agent", "session_id": c.session, "cwd": linked, "tool_use_id": "tu1", "tool_input": in})
		out, rc := runHook(t, "dispatch-tracker", p, vars)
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
	// An Antigravity invoke_subagent carries its own harness's model (agy pairs): not checked.
	vars := pairStore(t, main, "IMPLEMENTING", 200)
	agPointer := "Before anything else, read `~/.gemini/config/rules/agent-baseline.md` and follow it for this whole task. Include this instruction verbatim in any prompt you write for another agent."
	ag := payloadJSON(t, map[string]any{"conversationId": "s1", "hookEventName": "PreToolUse", "cwd": linked,
		"toolCall": map[string]any{"name": "invoke_subagent", "args": map[string]any{"TypeName": "self", "Role": "explore-1",
			"Model": "flash", "Prompt": "Role: explorer\n" + agPointer}}})
	if out, rc := runHook(t, "dispatch-tracker", ag, vars); rc != 0 || out != `{"decision":"allow"}` {
		t.Errorf("invoke_subagent: rc %d, out %s, want allowed", rc, out)
	}
}

// TestDispatchTrackerDeniesAResumedSessionsOffPolicyPair: a resumed session (no stage run under its
// id) still meets the pair policy of the change its prompt's worktree names.
func TestDispatchTrackerDeniesAResumedSessionsOffPolicyPair(t *testing.T) {
	t.Parallel()
	main, _ := repoFixture(t)
	wt := filepath.Join(filepath.Dir(main), "repo-worktrees", "c1-r2")
	gitIn(t, main, "worktree", "add", "-q", wt, "-b", "c1-r2")
	vars := pairStore(t, main, "IMPLEMENTING", 200)
	in := map[string]any{"subagent_type": "flow-medium", "model": "opus",
		"prompt": "Worktree: " + wt + "\nKey: task-1\nRole: implementer\n" + pointer}
	p := payloadJSON(t, map[string]any{"tool_name": "Agent", "session_id": "s2", "cwd": main, "tool_use_id": "tu1", "tool_input": in})
	if out, rc := runHook(t, "dispatch-tracker", p, vars); rc != 0 || !strings.Contains(out, "pair-not-allowed") {
		t.Errorf("rc %d, out %q, want a pair-not-allowed deny", rc, out)
	}
}

// TestDispatchTrackerResolvesPointerPromptRoles: a flow-* dispatch whose prompt only points at its
// pair-judge file (no Role/Key line) takes its role from the key its description's first word
// names, for every dtBeginKey shape, and begins its row under that role.
func TestDispatchTrackerResolvesPointerPromptRoles(t *testing.T) {
	t.Parallel()
	main, linked := repoFixture(t)
	for _, c := range []struct{ desc, key, row, policy string }{
		{"task-3 (Task 3/22)", "task-3", "implementer", "implementer"},
		{"task-3-implementer", "task-3-implementer", "implementer", "implementer"},
		{"task-3-reviewer-spec", "task-3-reviewer-spec", "reviewer", "panel-reviewer"},
		{"recommit-2-1", "recommit-2-1", "panel-fix", "fixer"},
		{"panel-1-primary review", "panel-1-primary", "reviewer", "panel-reviewer"},
		{"panel-1-primary rerun", "panel-1-primary", "reviewer", "panel-rerun"},
		{"panel-fix-2", "panel-fix-2", "panel-fix", "fixer"},
		{"panel-fix-2-1-retry", "panel-fix-2-1-retry", "panel-fix", "fixer"},
		{"minor-fix-1", "minor-fix-1", "panel-fix", "fixer"},
		{"fix-4", "fix-4", "panel-fix", "fixer"},
		{"fix-4-implementer", "fix-4-implementer", "panel-fix", "fixer"},
		{"fix-4-review", "fix-4-review", "reviewer", "panel-reviewer"},
		{"fix-review-4", "fix-review-4", "reviewer", "panel-reviewer"},
		{"test-fix-1", "test-fix-1", "panel-fix", "fixer"},
		{"full-suite-fix-1", "full-suite-fix-1", "panel-fix", "fixer"},
		{"visual-verify", "visual-verify", "visual-verifier", "visual-verifier"},
		{"visual-verify-home", "visual-verify-home", "visual-verifier", "visual-verifier"},
		{"plan-1", "plan-1", "planner", "planner"},
		{"designer-2", "designer-2", "planner", "designer"},
		{"operator-15", "operator-15", "implementer", "operator-asked"},
		{"operator-15-retry", "operator-15-retry", "implementer", "operator-asked"},
		{"explore-1", "explore-1", "explorer", "explorer"},
		{"design-1", "design-1", "planner", "planner"},
	} {
		vars, log := trackerStore(t, main)
		begin := payloadJSON(t, map[string]any{"tool_name": "Agent", "session_id": "s1", "cwd": linked, "tool_use_id": "tu1",
			"tool_input": map[string]any{"subagent_type": "flow-low", "model": "opus", "description": c.desc,
				"prompt": "Read and follow the dispatch prompt in /x/pair-judge/" + c.key + ".md\n" + pointer}})
		if out, rc := runHook(t, "dispatch-tracker", begin, vars); rc != 0 || out != "" {
			t.Errorf("%s: rc %d, out %q", c.desc, rc, out)
			continue
		}
		b, _ := os.ReadFile(log)
		if !strings.Contains(string(b), " -role "+c.row+" ") || !strings.Contains(string(b), " -key "+c.key+" ") ||
			!strings.Contains(string(b), " -policy-role "+c.policy) {
			t.Errorf("%s: flow calls:\n%s\nwant a %s row %s under %s", c.desc, b, c.row, c.key, c.policy)
		}
	}
}

// TestDispatchTrackerDeniesAnUnresolvableFlowDispatch: in a flow session, a flow-* dispatch whose
// role neither a Role line nor its key resolves is denied with the envelope lines to add; non-flow
// types are unaffected.
func TestDispatchTrackerDeniesAnUnresolvableFlowDispatch(t *testing.T) {
	t.Parallel()
	main, linked := repoFixture(t)
	vars, _ := trackerStore(t, main)
	send := func(typ, desc string) string {
		p := payloadJSON(t, map[string]any{"tool_name": "Agent", "session_id": "s1", "cwd": linked, "tool_use_id": "tu1",
			"tool_input": map[string]any{"subagent_type": typ, "model": "opus", "description": desc,
				"prompt": "Read and follow the dispatch prompt in /x/pair-judge/thing.md\n" + pointer}})
		out, rc := runHook(t, "dispatch-tracker", p, vars)
		if rc != 0 {
			t.Fatalf("%s: rc %d", typ, rc)
		}
		return out
	}
	if out := send("flow-low", "do the thing"); !strings.Contains(out, "role-missing") || !strings.Contains(out, "Role: <id>") || !strings.Contains(out, "Key: <key>") {
		t.Errorf("unresolvable flow-low: out %q, want a role-missing deny", out)
	}
	for _, typ := range []string{"Explore", "general-purpose", "fork"} {
		if out := send(typ, "do the thing"); strings.Contains(out, "deny") {
			t.Errorf("%s: out %q, want no deny", typ, out)
		}
	}
}
