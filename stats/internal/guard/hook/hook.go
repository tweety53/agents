package hook

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os/exec"
	"strings"
	"time"

	"github.com/tweety53/agents/stats/internal/guard/core"
	"github.com/tweety53/agents/stats/internal/records"
)

// flow-guard hook <name> — run the Claude Code hook <name> on the event payload on stdin. Each
// hook is registered on ~/.claude/hooks/flow-guard-hook, the binary `setup.sh global` builds from
// stats/cmd/flow-guard-hook (install_hook_binary), as
// `"$HOME/.claude/hooks/flow-guard-hook" hook <name> || true`. Two hooks exist:
// block-unsafe-commands (blockunsafe.go) and dispatch-tracker (dispatchtracker.go); a hook's
// contract is the leading comment of its file. Every hook writes its JSON with hookJSON and exits
// 0: a hook fault, a panic included, lets the event through. With Env.HookRuns set (flow-guard's
// and flow-guard-hook's main set it to records.HookRunsPath) each run appends its wall time to
// that local file.
//
// An unknown hook name -- a registration an older install left in settings.json for a hook since
// deleted -- exits 0 with no output: it lets the event through, never blocks it. A missing name is
// a usage error, exit 2.
//
// An Antigravity payload (camelCase, conversationId/toolCall/hookEventName) is read as the Claude
// Code payload it stands for, and the hook's PreToolUse answer written back in Antigravity's
// `{"decision": …}` shape (antigravity*).
func init() { core.Registry["hook"] = hook }

// hooks maps a hook's name to its body: the decoded payload (nil when stdin is no JSON object).
var hooks = map[string]func(env core.Env, payload map[string]any, stdout, stderr io.Writer){}

func hook(args []string, env core.Env, stdout, stderr io.Writer) int {
	if len(args) != 1 {
		core.Reason(env, "usage")
		_, _ = io.WriteString(stderr, "usage: flow-guard hook <name>\n")
		return 2
	}
	body := hooks[args[0]]
	if body == nil {
		return 0 // fail open: a deleted hook's stale registration never blocks a call
	}
	if env.HookRuns != "" {
		start := time.Now()
		defer appendHookRun(env.HookRuns, args[0], start) // runs after the recover below
	}
	defer func() { _ = recover() }() // fail open: a hook fault never blocks work
	var raw []byte
	if env.Stdin != nil {
		raw, _ = io.ReadAll(env.Stdin)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var payload map[string]any
	var v any
	if dec.Decode(&v) == nil && !dec.More() {
		payload, _ = v.(map[string]any)
	}
	if antigravityPayload(payload) {
		var buf bytes.Buffer
		body(env, antigravityNormalize(payload), &buf, stderr)
		antigravityOutput(buf.Bytes(), stdout)
		return 0
	}
	body(env, payload, stdout, stderr)
	return 0
}

// appendHookRun appends hook's run, start to now, to path as one records.HookRun line.
func appendHookRun(path, hook string, start time.Time) {
	now := time.Now()
	records.AppendJSONLine(path, records.HookRun{Hook: hook, DurationUS: now.Sub(start).Microseconds(), At: now.UTC()})
}

// antigravityPayload is whether payload came from Antigravity rather than Claude Code.
func antigravityPayload(p map[string]any) bool {
	_, conv := p["conversationId"]
	_, tool := p["toolCall"]
	_, event := p["hookEventName"]
	return conv || tool || event
}

// antigravityNormalize is an Antigravity PreToolUse payload as the Claude Code payload the hooks
// read: its session, transcript and cwd, and its run_command, edit_file, write_file or
// invoke_subagent call as Bash, Edit, Write or Agent.
func antigravityNormalize(p map[string]any) map[string]any {
	out := map[string]any{"session_id": strOf(p["conversationId"]), "transcript_path": strOf(p["transcriptPath"]),
		"cwd": strOf(p["cwd"]), "hook_event_name": strOf(p["hookEventName"])}
	if ws, ok := p["workspacePaths"].([]any); ok && len(ws) > 0 && out["cwd"] == "" {
		out["cwd"] = strOf(ws[0])
	}
	tc, _ := p["toolCall"].(map[string]any)
	args, _ := tc["args"].(map[string]any)
	in := map[string]any{}
	switch strOf(tc["name"]) {
	case "run_command":
		out["tool_name"], in["command"] = "Bash", strOf(args["CommandLine"])
	case "edit_file":
		out["tool_name"], in["file_path"] = "Edit", strOf(args["Path"])
	case "write_file":
		out["tool_name"], in["file_path"] = "Write", strOf(args["Path"])
	case "invoke_subagent":
		out["tool_name"], out["antigravity"] = "Agent", true
		in["prompt"], in["model"], in["description"], in["subagent_type"] =
			strOf(args["Prompt"]), strOf(args["Model"]), strOf(args["Role"]), strOf(args["TypeName"])
	}
	out["tool_input"] = in
	return out
}

// antigravityOutput is a hook's Claude Code PreToolUse answer as Antigravity's: deny with its
// reason, else allow.
func antigravityOutput(raw []byte, stdout io.Writer) {
	var decoded struct {
		HSO struct {
			Decision string `json:"permissionDecision"`
			Reason   string `json:"permissionDecisionReason"`
		} `json:"hookSpecificOutput"`
	}
	_ = json.Unmarshal(raw, &decoded)
	resp := map[string]any{"decision": "allow"}
	if decoded.HSO.Decision == "deny" {
		resp = map[string]any{"decision": "deny", "reason": decoded.HSO.Reason}
	}
	_, _ = io.WriteString(stdout, hookJSON(resp))
}

// hookJSON is v as one line of JSON, HTML characters unescaped so a raw transcript reads as the
// reason was written.
func hookJSON(v any) string {
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		panic(err)
	}
	return strings.TrimSuffix(b.String(), "\n")
}

// hookDenyJSON is a PreToolUse deny decision.
func hookDenyJSON(reason string) string {
	return hookJSON(map[string]any{"hookSpecificOutput": map[string]any{
		"hookEventName":            "PreToolUse",
		"permissionDecision":       "deny",
		"permissionDecisionReason": reason,
	}})
}

// strOf is v when it is a string, else "".
func strOf(v any) string {
	s, _ := v.(string)
	return s
}

// hookTestsUnbounded is set by this package's TestMain alone (main_test.go), so every in-package
// test runs unbounded whatever core.Env it builds.
var hookTestsUnbounded bool

// hookBound is a hook's wall-clock bound on a store or subprocess call: d, or 0 (none) under
// FLOW_HOOK_UNBOUNDED=1 or hookTestsUnbounded -- the bound is production's fail-open, not under test.
func hookBound(env core.Env, d time.Duration) time.Duration {
	if hookTestsUnbounded || env.Getenv("FLOW_HOOK_UNBOUNDED") == "1" {
		return 0
	}
	return d
}

// hookRun runs name (a path, else looked up on env's PATH) with args in dir ("" is the hook's
// own), returning its stdout and exit code; err when it could not start or outran bound.
func hookRun(env core.Env, bound time.Duration, dir, name string, args ...string) ([]byte, int, error) {
	path := name
	if !strings.Contains(name, "/") {
		var ok bool
		if path, ok = core.LookPath(env, name); !ok {
			return nil, 0, errors.New(name + ": not found")
		}
	}
	ctx := context.Background()
	if bound > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, bound)
		defer cancel()
	}
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Dir = dir
	if env.Environ != nil {
		cmd.Env = env.Environ()
	}
	cmd.WaitDelay = time.Second
	var out bytes.Buffer
	cmd.Stdout = &out
	err := cmd.Run()
	if ctx.Err() != nil {
		return nil, 0, ctx.Err()
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return out.Bytes(), ee.ExitCode(), nil
	}
	return out.Bytes(), 0, err
}
