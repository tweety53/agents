package hook

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/tweety53/agents/stats/internal/guard/core"
)

// flow-guard hook steps-sync — PostToolUse (Bash): after a state-changing
// `flow` or `flow-guard` command runs on the coordinator (never subagents),
// fetches the change's derived abstract step list from flowd (RecordsAddr)
// and emits it as additionalContext so the orchestrator mirrors it into its
// harness task list without an extra shell call. Fails open (empty stdout) on
// any non-matching command, subagent call, missing session, or unreachable daemon.
func init() { hooks["steps-sync"] = stepsSync }

// stepsSyncCmdRE matches actual flow / flow-guard CLI invocations at the start
// of a shell command or after a shell command separator (&&, ||, ;, |, newline),
// avoiding false positives inside commit messages or grep patterns.
var stepsSyncCmdRE = regexp.MustCompile(`(?:^|&&|\|\||[;|\n])\s*(?:(?:/[^\s]+/)?flow\s+(?:stage\s|tasks\s+tick\b|record\s|state\s+set\b|interactive\s+(?:land|close)\b)|(?:/[^\s]+/)?flow-guard\s+(?:plan-check|integrate-change)\b)`)

func stepsSyncMatches(cmd string) bool {
	return stepsSyncCmdRE.MatchString(cmd)
}

func stepsSync(env core.Env, payload map[string]any, stdout, _ io.Writer) {
	if payload == nil || strOf(payload["tool_name"]) != "Bash" {
		return
	}
	// Subagents do not own the coordinator's task list.
	if strOf(payload["agent_id"]) != "" {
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
	project, change, ok := stepsSyncSessionChange(env, session, bound)
	if !ok {
		return
	}
	path := "/api/v1/changes/" + url.PathEscape(project) + "/" + url.PathEscape(change) + "/steps"
	raw, err := getRecordsJSON(env, path, bound)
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

func stepsSyncSessionChange(env core.Env, session string, bound time.Duration) (string, string, bool) {
	q := url.Values{
		"session_id": {session},
		"sort":       {"-started_at"},
		"limit":      {"1"},
	}
	raw, err := getRecordsJSON(env, "/api/v1/stage-runs?"+q.Encode(), bound)
	if err != nil {
		return "", "", false
	}
	m, _ := raw.(map[string]any)
	runs, _ := m["stageRuns"].([]any)
	if len(runs) == 0 {
		return "", "", false
	}
	r, _ := runs[0].(map[string]any)
	project, change := strOf(r["projectKey"]), strOf(r["changeName"])
	if project == "" || change == "" {
		return "", "", false
	}
	return project, change, true
}

func getRecordsJSON(env core.Env, path string, bound time.Duration) (any, error) {
	addr := strings.TrimRight(core.RecordsAddr(env), "/")
	ctx := context.Background()
	if bound > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, bound)
		defer cancel()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, addr+path, nil)
	if err != nil {
		return nil, err
	}
	hc := &http.Client{Timeout: bound, Transport: env.HTTP}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("status %d", resp.StatusCode)
	}
	var out any
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, err
	}
	return out, nil
}
