// Package caller is the identity of the agent making a `flow` or `flow-guard` call, and the session
// token derived from it: cc-<session id>-<agent id, or main>, never stored; an explicit -session-token wins.
// Subagents share their parent's session id, and the store closes a token's open stage run as
// `superseded` on its next begin, so a subagent passes a leading `-caller-agent <id>`, which each
// binary strips (Strip) and exports as AgentEnv to its children. No harness session id, no token.
package caller

import (
	"cmp"
	"os"
)

const (
	// Flag is the leading argument naming the calling agent.
	Flag = "-caller-agent"
	// AgentEnv carries the agent id to the process and its children.
	AgentEnv = "FLOW_CALLER_AGENT"
	// SessionEnv is the harness session id every agent of a session shares.
	SessionEnv = "CLAUDE_CODE_SESSION_ID"
	// AntigravitySessionEnv is Antigravity CLI's conversation id, shared by the session's shell calls.
	AntigravitySessionEnv = "ANTIGRAVITY_CONVERSATION_ID"
)

// SessionID is the active harness's session id from the environment:
// CLAUDE_CODE_SESSION_ID, else ANTIGRAVITY_CONVERSATION_ID, else "".
func SessionID(getenv func(string) string) string {
	return cmp.Or(getenv(SessionEnv), getenv(AntigravitySessionEnv))
}

// For is the token of agent (empty: the main thread) in session; empty when session is.
func For(session, agent string) string {
	if session == "" {
		return ""
	}
	if agent == "" {
		agent = "main"
	}
	return "cc-" + session + "-" + agent
}

// Token is the calling agent's token: AgentEnv, else the main thread.
func Token(getenv func(string) string) string {
	return For(SessionID(getenv), getenv(AgentEnv))
}

// Strip removes every leading `-caller-agent <id>` from args, returning the rest and the first
// id, so no pair reaches the command as an unknown argument.
func Strip(args []string) ([]string, string) {
	agent := ""
	for len(args) >= 2 && args[0] == Flag {
		agent = cmp.Or(agent, args[1])
		args = args[2:]
	}
	return args, agent
}

// Export strips args and, when they named an agent, sets AgentEnv for this process and every
// process it starts.
func Export(args []string) []string {
	rest, agent := Strip(args)
	if agent != "" {
		_ = os.Setenv(AgentEnv, agent)
	}
	return rest
}
