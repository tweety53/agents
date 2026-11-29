package hook

import (
	"io"
	"strings"

	"github.com/tweety53/agents/stats/internal/caller"
	"github.com/tweety53/agents/stats/internal/guard/core"
)

// The block-unsafe-commands hook's second job: name the agent making a `flow` call.
//
// Subagents share their parent's CLAUDE_CODE_SESSION_ID, and only a hook payload names the agent
// (`agent_id`, absent on the main thread). The hook never rewrites the call to carry it: an
// `updatedInput` voids the auto-mode check the harness already ran on the command, and the call is
// refused. It records the agent beside the command instead (caller.Record, under
// $HOME/.cache/flow/caller-agent), for every Bash call whose text names `flow` — the main thread's
// as "", so its own call never reads a subagent's identical one — and the `flow` or `flow-guard`
// process finds its record through the shell the harness ran it in (internal/caller/record.go).
// Recording writes nothing to stdout and never fails the call.

// recordCallerAgent records a Bash call naming flow under its session and agent.
func recordCallerAgent(env core.Env, payload map[string]any) {
	session, _ := payload["session_id"].(string)
	agent, _ := payload["agent_id"].(string)
	input, _ := payload["tool_input"].(map[string]any)
	command, _ := input["command"].(string)
	if env.Getenv == nil || payload["tool_name"] != "Bash" || !strings.Contains(command, "flow") {
		return
	}
	_ = caller.Record(caller.Dir(env.Getenv("HOME")), session, agent, command)
}

// withCallerAgent records the caller of a flow call, then runs hook.
func withCallerAgent(hook func(core.Env, map[string]any, io.Writer, io.Writer)) func(core.Env, map[string]any, io.Writer, io.Writer) {
	return func(env core.Env, payload map[string]any, stdout, stderr io.Writer) {
		if payload != nil {
			recordCallerAgent(env, payload)
		}
		hook(env, payload, stdout, stderr)
	}
}
