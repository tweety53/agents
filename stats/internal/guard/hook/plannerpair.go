package hook

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/tweety53/agents/stats/internal/guard/core"
)

// bucPlanStageBeginRE matches a shell command starting the flow.plan stage
// (`flow stage begin ... -stage flow.plan` or `--stage=flow.plan`).
var bucPlanStageBeginRE = regexp.MustCompile(`\bflow\s+stage\s+begin\b[^\n]*--?stage(?:=|\s+)['"]?flow\.plan['"]?(?:\s|$|;|&|\|)`)

// bucInteractiveCommandRE matches a stage mark of `/flow-interactive`, whose
// flow.plan is the coordinator's look step: nothing is planned there.
var bucInteractiveCommandRE = regexp.MustCompile(`--?command(?:=|\s+)['"]?/flow-interactive\b`)

// startsPlanning reports whether any simple command in command starts a
// flow.plan stage that plans.
func startsPlanning(command string) bool {
	for _, part := range strings.FieldsFunc(command, func(r rune) bool { return strings.ContainsRune(";&|\n", r) }) {
		if bucPlanStageBeginRE.MatchString(part) && !bucInteractiveCommandRE.MatchString(part) {
			return true
		}
	}
	return false
}

// checkPlannerPair verifies that a main-session `flow stage begin -stage flow.plan`
// call, other than `/flow-interactive`'s, runs on one of the `planner` role's
// allowed pairs (base or opt-in) from `flow policy get`. On mismatch, it returns a denial reason telling the agent to
// stop and warn the operator to switch model/effort. Fails open on any missing
// transcript, missing model, or unreachable policy.
func checkPlannerPair(env core.Env, payload map[string]any, command string) string {
	if strOf(payload["agent_id"]) != "" || !startsPlanning(command) {
		return ""
	}
	model, effort := lastMainModelEffort(strOf(payload["transcript_path"]))
	if model == "" {
		return ""
	}
	allowed := plannerAllowedPairs(env)
	if len(allowed) == 0 {
		return ""
	}
	for _, pair := range allowed {
		if pairMatchesSession(pair, model, effort) {
			return ""
		}
	}
	active := model
	if effort != "" {
		active += " (effort: " + effort + ")"
	}
	return fmt.Sprintf(
		"Planner pair mismatch: this session is running %s, which is not in planner's allowed pairs (%s).\n\n"+
			"Stop here and warn the operator to switch the session's model/effort to an allowed planner pair "+
			"(or add this pair under `planner` in Agent roles) before continuing /flow planning.",
		active, strings.Join(allowed, ", "),
	)
}

// lastMainModelEffort reads the latest main-thread model and effort from a
// Claude Code or Antigravity JSONL transcript.
func lastMainModelEffort(path string) (model, effort string) {
	if path == "" {
		return "", ""
	}
	f, err := os.Open(path)
	if err != nil {
		return "", ""
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for sc.Scan() {
		var row struct {
			Type        string `json:"type"`
			IsSidechain bool   `json:"isSidechain"`
			Effort      string `json:"effort"`
			Model       string `json:"model"`
			Message     struct {
				Model string `json:"model"`
			} `json:"message"`
		}
		if json.Unmarshal(sc.Bytes(), &row) != nil || row.IsSidechain {
			continue
		}
		if row.Type == "assistant" && row.Message.Model != "" {
			model = row.Message.Model
			if row.Effort != "" {
				effort = row.Effort
			}
			continue
		}
		if row.Model != "" {
			m, e := splitTrailingEffort(row.Model)
			model = m
			if e != "" {
				effort = e
			}
		}
	}
	return model, effort
}

// splitTrailingEffort splits an Antigravity model string's trailing effort
// suffix (`gemini-4-neon-medium` -> `gemini-4-neon`, `medium`).
func splitTrailingEffort(raw string) (string, string) {
	for _, e := range []string{"low", "medium", "high", "xhigh"} {
		if m, ok := strings.CutSuffix(raw, "-"+e); ok && m != "" {
			return m, e
		}
	}
	return raw, ""
}

// plannerAllowedPairs returns planner's base + opt-in pairs from `flow policy get`.
func plannerAllowedPairs(env core.Env) []string {
	out, rc, err := hookRun(env, hookBound(env, 2*time.Second), "", "flow", "policy", "get")
	if err != nil || rc != 0 {
		return nil
	}
	var policy map[string]struct {
		Base  []string `json:"base"`
		Optin []string `json:"optin"`
	}
	if json.Unmarshal(out, &policy) != nil {
		return nil
	}
	p, ok := policy["planner"]
	if !ok {
		return nil
	}
	return append(append([]string{}, p.Base...), p.Optin...)
}

// pairMatchesSession reports whether a policy pair (`<model>/<type>[@<effort>]`)
// allows a main session running (sessionModel, sessionEffort).
func pairMatchesSession(pair, sessionModel, sessionEffort string) bool {
	pairModel, rest, ok := strings.Cut(pair, "/")
	if !ok || pairModel == "" {
		return false
	}
	pairEffort := ""
	if _, e, hasAt := strings.Cut(rest, "@"); hasAt {
		pairEffort = e
	} else {
		_, pairEffort = splitTrailingEffort(rest)
	}
	if !modelMatchesPair(pairModel, sessionModel) {
		return false
	}
	if pairEffort == "" || sessionEffort == "" {
		return true
	}
	return strings.EqualFold(pairEffort, sessionEffort)
}

func modelMatchesPair(pairModel, sessionModel string) bool {
	pm := strings.ToLower(pairModel)
	sm := strings.ToLower(sessionModel)
	if sm == pm || strings.HasPrefix(sm, pm+"-") || strings.Contains(sm, "-"+pm+"-") || strings.HasSuffix(sm, "-"+pm) {
		return true
	}
	// Antigravity tiers (`agy/pro`, `agy/flash`, `agy/inherit`) match Antigravity models.
	if pm == "agy" && !strings.Contains(sm, "claude") {
		return true
	}
	return false
}
