package hook

import (
	"fmt"
	"io"
	"net/url"
	"strings"
	"time"

	"github.com/tweety53/agents/stats/internal/guard/core"
)

// flow-guard hook steps-sync — PostToolUse (Bash): after a state-changing
// `flow` or `flow-guard` command runs in a flow session, fetches the change's
// derived abstract step list from flowd and emits it as additionalContext so
// the orchestrator mirrors it into its harness task list without an extra
// shell call. Fails open (empty stdout) on any non-matching command, missing
// session, or unreachable daemon.
func init() { hooks["steps-sync"] = stepsSync }

var stepsSyncTriggers = []string{
	"flow stage ",
	"flow tasks tick",
	"flow record ",
	"flow state set",
	"flow-guard plan-check",
	"flow-guard integrate-change",
}

func stepsSyncMatches(cmd string) bool {
	for _, pat := range stepsSyncTriggers {
		if strings.Contains(cmd, pat) {
			return true
		}
	}
	return false
}

func stepsSync(env core.Env, payload map[string]any, stdout, _ io.Writer) {
	if payload == nil || strOf(payload["tool_name"]) != "Bash" {
		return
	}
	input, _ := payload["tool_input"].(map[string]any)
	cmd := strOf(input["command"])
	if !stepsSyncMatches(cmd) {
		return
	}
	session := strOf(payload["session_id"])
	if session == "" {
		return
	}
	bound := hookBound(env, 1500*time.Millisecond)
	run, err := dtLatestRun(env, url.Values{"session_id": {session}}, bound)
	if err != nil || run.project == "" || run.change == "" {
		return
	}
	path := "/api/v1/changes/" + url.PathEscape(run.project) + "/" + url.PathEscape(run.change) + "/steps"
	raw, err := core.GetJSON(env, path, bound)
	if err != nil {
		return
	}
	m, _ := raw.(map[string]any)
	stepsAny, _ := m["steps"].([]any)
	if len(stepsAny) == 0 {
		return
	}
	var b strings.Builder
	b.WriteString("Flow steps (mirror into your task list):\n")
	for _, item := range stepsAny {
		s, _ := item.(map[string]any)
		st := strOf(s["status"])
		title := strOf(s["title"])
		if st == "" || title == "" {
			continue
		}
		if detail := strOf(s["detail"]); detail != "" {
			fmt.Fprintf(&b, "[%s] %s (%s)\n", st, title, detail)
		} else {
			fmt.Fprintf(&b, "[%s] %s\n", st, title)
		}
	}
	_, _ = io.WriteString(stdout, hookJSON(map[string]any{
		"hookSpecificOutput": map[string]any{
			"hookEventName":     "PostToolUse",
			"additionalContext": strings.TrimRight(b.String(), "\n"),
		},
	}))
}
