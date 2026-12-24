package guard

import (
	"testing"

	"github.com/tweety53/agents/stats/internal/guard/core"
)

// EnvHarness: $FLOW_HARNESS, else claude-code under CLAUDECODE=1, else "".
func TestEnvHarness(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ flow, cc, ag, agConv, want string }{
		{"codex", "1", "1", "ag-1", "codex"},
		{"", "1", "", "", "claude-code"},
		{"", "", "1", "", "antigravity"},
		{"", "", "", "ag-1", "antigravity"},
		{"", "", "", "", ""},
	} {
		env := core.Env{Getenv: func(k string) string {
			return map[string]string{
				"FLOW_HARNESS":                c.flow,
				"CLAUDECODE":                  c.cc,
				"ANTIGRAVITY_AGENT":           c.ag,
				"ANTIGRAVITY_CONVERSATION_ID": c.agConv,
			}[k]
		}}
		if got := core.EnvHarness(env); got != c.want {
			t.Errorf("%+v: envHarness = %q, want %q", c, got, c.want)
		}
	}
}

// EnvToken: $FLOW_SESSION_TOKEN, else the token of the agent named, else the main thread's, else "".
func TestEnvToken(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ flow, session, agSession, agent, want string }{
		{"mf-x", "s", "", "a", "mf-x"},
		{"", "s", "", "a", "cc-s-a"},
		{"", "s", "", "", "cc-s-main"},
		{"", "", "ag-1", "", "cc-ag-1-main"},
		{"", "", "", "a", ""},
	} {
		env := core.Env{Getenv: func(k string) string {
			return map[string]string{
				"FLOW_SESSION_TOKEN":          c.flow,
				"CLAUDE_CODE_SESSION_ID":      c.session,
				"ANTIGRAVITY_CONVERSATION_ID": c.agSession,
				"FLOW_CALLER_AGENT":           c.agent,
			}[k]
		}}
		if got := core.EnvToken(env); got != c.want {
			t.Errorf("%+v: envToken = %q, want %q", c, got, c.want)
		}
	}
}

func TestCannotAnswerCodes(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]int{
		"plan-check":    2,
		"no-such-guard": 2,
		"":              2,
	} {
		if got := core.CannotAnswer(name); got != want {
			t.Errorf("CannotAnswer(%q) = %d, want %d", name, got, want)
		}
	}
}
