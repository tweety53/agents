package hook

import (
	"encoding/json"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/tweety53/agents/stats/internal/caller"
	"github.com/tweety53/agents/stats/internal/guard/core"
)

// flow-guard hook dispatch-tracker — registered on PreToolUse (Agent|Task) and SubagentStop.
//
// PreToolUse, in this order:
//
//  1. A fork (subagent_type "fork") inherits the parent's context and passes without the pointer
//     check.
//
//  2. It denies a dispatch whose prompt does not carry the agent-baseline pointer: the rules in
//     ~/.claude/CLAUDE.md are not inherited by a dispatched agent, so the prompt must name
//     agent-baseline.md and the sentence that carries it on verbatim. PreToolUse cannot rewrite
//     the input, so the deny returns the exact text to add.
//
//  3. A dispatch in a flow session whose change is not FINISHED has its row begun with
//     `flow record dispatch begin`, unless one is open under its key or the key is the self-review
//     pass's (`self-review-…`), whose row /flow-self-review opens and closes itself. An open row
//     whose agent the operator stopped (its meta sidecar's stoppedByUser) is ended aborted on that
//     agent's id and last transcript write, and the dispatch begun with `-supersedes <that id>`, so
//     the restart is a row of its own on its own pair (dtStoppedAgent). A key holds one row per
//     request, so only a row of the dispatch's own request counts as open under it. The change, its
//     project and /flow-interactive request are the session's latest open stage run's, else its
//     latest's; the prompt's `Request: <n>` line is the request, else a `<change>-r<n>` worktree
//     the prompt names, else the stage run's.
//
//  4. In a /flow-interactive session (its stage run's command) whose change is not FINISHED, it
//     denies an implementer, operator-asked or general dispatch -- not an Explore or Plan type, a
//     self-review-* or panel-* key -- whose prompt names no request (no `Request: <n>` line, no
//     `<change>-r<n>` worktree) or one the store holds ended or not at all: every operator ask is a
//     request recorded before its work is dispatched, so its dispatches, landing and outcome read
//     under it. The deny gives the `flow record request begin` command and the line to add. A
//     request's work may live in another repository than the session's: with a `Request:` line any
//     worktree path passes. A store that does not answer the request list lets the dispatch through.
//     The key is dtKey's; the role the prompt's `Role:` line, else -- for a flow-* type -- the one
//     role its key's shape names (dtKeyRoles), else explorer (Explore) or general, mapped to the row
//     role dtRowRole gives it; the token caller.For the session and the payload's agent_id; the
//     pair pick the `.superpowers/sdd/pair-judge/<key>.pick` flow-guard pair-judge saved. The row's
//     project is cwd's checkout's when its key is the stage run's, else the `<main>-worktrees/`
//     checkout the prompt names under that key, else the one the store holds (dtChangeMain).
//
//  5. In a flow session whose change is not FINISHED, it denies a dispatch whose subagent_type +
//     model + effort is none of its role's allowed pairs -- base or opt-in, from flowd's
//     /api/v1/policy, Claude Code shapes as core.ClaudePair (pair-judge's parser) reads them;
//     an Antigravity invoke_subagent (antigravityNormalize's marker) is not checked. The role is dtRoleID's
//     (`Role:` line, else a flow-* type's key shape, else explorer for Explore and general for
//     general-purpose/claude/untyped); a flow-* type neither resolves is denied (role-missing) with
//     the `Role:`/`Key:` lines to add, while a non-flow type mapping to no role (Plan,
//     claude-code-guide, ...) or a role the policy does not hold passes. A `<model>/flow-<effort>` pair takes that type with no
//     effort or that effort; a `<model>/<type>@<effort>` pair needs `effort` passed, since an absent
//     one inherits the session's. A missing `model` matches no pair. The deny names the role, what
//     was passed and every allowed subagent_type/model/effort; an operator's other pair is added to
//     the role's allowed pairs first, there is no override. An unreadable store or policy passes.
//     An allowed pair is also the pair `flow-guard pair-judge` picked: the dispatch's key must have
//     the `.superpowers/sdd/pair-judge/<key>.pick` that command saved, naming this model and effort
//     (pair-pick-missing, pair-pick-mismatch); a `self-review-` key, whose skill picks and records
//     its own pair, and an unreadable worktree pass.
//
// SubagentStop: the stopping agent's row is ended `completed` with `flow record dispatch end`,
// under its request (as begin reads it) and the key its transcript's last prompt carrying a `Key:` line names, else dtKey off its
// meta sidecar, its dispatcher's token (caller.For the session and the sidecar's parentAgentId),
// its agent id and the last `commit: <id> <sha>` line of its final message (the payload's
// last_assistant_message, else the transcript's). A self-review key is ended by its
// skill, and a stop with no final message, or one owing the SubagentHandback its harness asked for
// (core.OwesHandback), leaves the row open.
//
// Recording is best-effort: an unreachable store, a failing `flow` or an unparseable answer lets
// the event through with nothing written. Fails open on any fault.
func init() { hooks["dispatch-tracker"] = dispatchTracker }

const dtRequiredText = "Before anything else, read `~/.claude/rules/agent-baseline.md` and follow it for " +
	"this whole task. Include this instruction verbatim in any prompt you write for " +
	"another agent."

const dtPointerReason = "Dispatch blocked (pointer-missing): the subagent prompt does not carry the agent-baseline pointer.\n\n" +
	"A dispatched agent starts from an empty context. It has never read ~/.claude/CLAUDE.md, " +
	"and neither will anything it dispatches. Without the pointer it operates under no rules " +
	"at all — production access, lint suppression, pushes to main, dependency versions.\n\n" +
	"Re-send this call with the following two sentences included verbatim in `prompt`:\n\n" +
	dtRequiredText + "\n\n" +
	"The second sentence is not optional: it is what carries the rules past depth 1.\n" +
	"Exempt: subagent_type \"fork\", which inherits this session's context already."

const dtRoleMissingReason = "Dispatch blocked (role-missing): this flow-* dispatch names no role: its prompt has no `Role:` " +
	"line and its key (a `Key:` line, else the description's first word) is no dispatch site's key shape.\n\n" +
	"Its role decides its allowed pairs and its dispatch row, so it cannot pass unresolved. Re-send this call with " +
	"column-0 `Role: <id>` and `Key: <key>` lines in the Agent prompt (skills/flow-contracts/core.md, Dispatch envelope)."

var (
	dtRoleLine    = regexp.MustCompile(`(?m)^Role:[ \t]*(\S+)[ \t]*$`)
	dtRequestLine = regexp.MustCompile(`(?m)^Request:[ \t]*([1-9][0-9]*)[ \t]*$`)
	dtAdHocKey    = regexp.MustCompile(`^[a-z0-9][a-z0-9+-]*$`)
	dtPlanningKey = regexp.MustCompile(`(?:^|\s)((?:explore|design)-\d+)(?:\s|$)`)
	// dtBeginKey is a description word begun as a key: a Key shape of the dispatch sites the skills
	// name, or a planner's Explore/Plan agent's explore-<n>/design-<n>.
	dtBeginKey = regexp.MustCompile(`^(?:task-\d+(?:-(?:implementer|reviewer)(?:-[a-z0-9-]+)?)?` +
		`|recommit-\d+-\d+|panel-\d+-[a-z][a-z0-9+-]*|panel-fix-\d+(?:-\d+)?(?:-retry)?|minor-fix-\d+` +
		`|fix-\d+(?:-(?:implementer|review))?|fix-review-\d+|(?:test|full-suite)-fix-\d+` +
		`|visual-verify(?:-[a-z0-9][a-z0-9-]*)?|plan-\d+|designer-\d+|operator-\d+(?:-[a-z0-9][a-z0-9-]*)?|explore-\d+|design-\d+)$`)
	dtTaskKey         = regexp.MustCompile(`^task-(\d+)(?:-|$)`)
	dtFlowEffort      = regexp.MustCompile(`^flow-(low|medium|high|xhigh|max)$`)
	dtWorktreesPath   = regexp.MustCompile("(/[^\\s`'\"]+?)-worktrees/")
	dtAgentTranscript = regexp.MustCompile(`^agent-(a[0-9a-f]{16})\.jsonl$`)
)

// dtRowRole maps a prompt's `Role:` id to the row role `flow record dispatch begin -role` takes:
// the inverse of launchRoleID (stats/cmd/flow/record.go).
var dtRowRole = map[string]string{
	"implementer": "implementer", "operator-asked": "implementer",
	"panel-reviewer": "reviewer", "panel-rerun": "reviewer",
	"fixer":           "panel-fix",
	"visual-verifier": "visual-verifier",
	"planner":         "planner", "designer": "planner",
	"explorer": "explorer", "general": "general",
}

// dtKeyRoles maps a dispatch key's shape (dtKey) to the one role that dispatch site sends, for a
// flow-* prompt with no `Role:` line; first match wins.
var dtKeyRoles = []struct {
	key  *regexp.Regexp
	role string
}{
	{regexp.MustCompile(`^task-\d+(?:-implementer(?:-resume-\d+)?)?$`), "implementer"},
	{regexp.MustCompile(`^recommit-\d+-\d+$`), "fixer"},
	{regexp.MustCompile(`^(?:test|full-suite)-fix-\d+$`), "fixer"},
	{regexp.MustCompile(`^fix-\d+(?:-implementer)?$`), "fixer"},
	{regexp.MustCompile(`^(?:fix-review-\d+|fix-\d+-review)$`), "panel-reviewer"},
	{regexp.MustCompile(`^panel-fix-\d+(?:-\d+)?(?:-retry)?$`), "fixer"},
	{regexp.MustCompile(`^(?:minor-fix-\d+|panel-\d+-minor-fix)$`), "fixer"},
	{regexp.MustCompile(`^(?:panel-\d+-[a-z][a-z0-9+-]*|task-\d+-reviewer(?:-[a-z0-9-]+)?)$`), "panel-reviewer"},
	{regexp.MustCompile(`^visual-verify(?:-[a-z0-9][a-z0-9-]*)?$`), "visual-verifier"},
	{regexp.MustCompile(`^triage-\d+$`), "general"},
	{regexp.MustCompile(`^designer-\d+$`), "designer"},
	{regexp.MustCompile(`^plan-\d+$`), "planner"},
	{regexp.MustCompile(`^operator-\d+(?:-[a-z0-9][a-z0-9-]*)?$`), "operator-asked"},
	{regexp.MustCompile(`^explore-\d+$`), "explorer"},
	{regexp.MustCompile(`^design-\d+$`), "planner"},
}

func dispatchTracker(env core.Env, payload map[string]any, stdout, _ io.Writer) {
	if payload == nil {
		return
	}
	if payload["hook_event_name"] == "SubagentStop" {
		dtEnd(env, payload)
		return
	}
	if t := payload["tool_name"]; t != "Agent" && t != "Task" {
		return
	}
	in, _ := payload["tool_input"].(map[string]any)
	prompt, typ := strOf(in["prompt"]), strOf(in["subagent_type"])
	if typ == "fork" {
		return
	}
	if lowered := strings.ToLower(prompt); !strings.Contains(lowered, "agent-baseline.md") || !strings.Contains(lowered, "verbatim") {
		_, _ = io.WriteString(stdout, hookDenyJSON(dtPointerReason))
		return
	}
	run := dtSession(env, strOf(payload["session_id"]), strOf(payload["cwd"]), prompt)
	if reason := dtRequestDeny(env, payload, in, run); reason != "" {
		_, _ = io.WriteString(stdout, hookDenyJSON(reason))
		return
	}
	if reason := dtPairDeny(env, payload, in, run); reason != "" {
		_, _ = io.WriteString(stdout, hookDenyJSON(reason))
		return
	}
	if args := dtBegin(env, payload, in, run); args != nil {
		_, _, _ = hookRun(env, hookBound(env, 10*time.Second), "", "flow", args...)
	}
}

// dtBegin is the `flow record dispatch begin` argv for the dispatch under run, nil when none is
// owed.
func dtBegin(env core.Env, payload, in map[string]any, run dtRun) []string {
	prompt, typ := strOf(in["prompt"]), strOf(in["subagent_type"])
	roleID := dtRoleID(prompt, strOf(in["description"]), typ)
	role := dtRowRole[roleID]
	key := dtKey(prompt, strOf(in["description"]), typ, strOf(payload["tool_use_id"]))
	unkeyed := strings.HasPrefix(key, "agent-") && typ != "Explore" && typ != "Plan" && role != "explorer" && role != "general"
	session, cwd := strOf(payload["session_id"]), strOf(payload["cwd"])
	if role == "" || key == "" || unkeyed || strings.HasPrefix(key, "self-review-") ||
		session == "" || cwd == "" {
		return nil
	}
	if run.change == "" {
		return nil
	}
	main, dir := dtChangeMain(env, cwd, run.project, prompt)
	if main == "" || dtFinished(env, run.project, main, run.change) {
		return nil
	}
	out, rc, err := hookRun(env, hookBound(env, 5*time.Second), "", "flow", "record", "dispatches", "-change", run.change, "-C", dir)
	var rows []map[string]any
	if err != nil || rc != 0 || json.Unmarshal(out, &rows) != nil || rows == nil {
		return nil
	}
	token := caller.For(session, strOf(payload["agent_id"]))
	held := map[string]bool{} // agent ids some row of the change already names
	for _, r := range rows {
		if id := strOf(r["agentId"]); id != "" {
			held[id] = true
		}
	}
	request := dtPromptRequest(prompt, run.change)
	if request == "" {
		request = run.request
	}
	supersedes := ""
	for _, r := range rows {
		// A key holds one row per request (0137): another request's row under it is not this one's.
		if r["key"] != key || strOf(r["sessionToken"]) != token || dtRowRequest(r) != request {
			continue
		}
		rowAgent := strOf(r["agentId"])
		switch strOf(r["outcome"]) {
		case "":
			since, _ := time.Parse(time.RFC3339Nano, strOf(r["startedAt"]))
			stopped, at := dtStoppedAgent(strOf(payload["transcript_path"]), key, rowAgent, since, held)
			if stopped == "" {
				return nil // a row is open under the key, its agent not stopped
			}
			// The operator stopped the row's agent and this is its restart: the stopped attempt keeps
			// its own row, ended aborted, and the restart is begun as a row of its own.
			end := []string{"record", "dispatch", "end", "-C", dir, "-change", run.change, "-key", key,
				"-session-token", token, "-outcome", "aborted",
				"-agent-id", stopped, "-ended-at", at.UTC().Format(time.RFC3339Nano)}
			if request != "" {
				end = append(end, "-request", request)
			}
			if _, rc, err := hookRun(env, hookBound(env, 10*time.Second), "", "flow", end...); err != nil || rc != 0 {
				return nil
			}
			supersedes = stopped
		case "aborted":
			// Ended aborted on a stopped agent by an earlier restart whose begin never landed.
			if rowAgent != "" {
				if stopped, _ := dtStoppedAgent(strOf(payload["transcript_path"]), key, rowAgent, time.Time{}, nil); stopped != "" {
					supersedes = stopped
				}
			}
		}
	}
	effort := strOf(in["effort"])
	if m := dtFlowEffort.FindStringSubmatch(typ); m != nil {
		effort = m[1]
	}
	if effort == "" {
		effort = "default"
	}
	model := strOf(in["model"])
	if model == "" {
		model = "unknown (agent-defined)"
	}
	args := []string{"record", "dispatch", "begin", "-C", dir, "-change", run.change, "-role", role, "-model", model, "-effort", effort}
	if m := dtTaskKey.FindStringSubmatch(key); m != nil {
		args = append(args, "-task", m[1])
	}
	if request != "" {
		args = append(args, "-request", request)
	}
	args = append(args, "-key", key, "-session-token", caller.For(session, strOf(payload["agent_id"])), "-policy-role", roleID)
	if pick := dtReadPick(core.SDDReadPath(filepath.Join(main+"-worktrees", run.change), "pair-judge", key+".pick")); pick != "" {
		args = append(args, "-pair-pick", pick)
	}
	if supersedes != "" {
		args = append(args, "-supersedes", supersedes)
	}
	return args
}

// dtRowRequest is a `flow record dispatches` row's request as the hook passes one, "" for none.
func dtRowRequest(r map[string]any) string {
	switch n := r["request"].(type) {
	case float64:
		return strconv.Itoa(int(n))
	case json.Number:
		return n.String()
	}
	return ""
}

// dtStoppedAgent is the agent the operator stopped under key in the session whose transcript is
// session, and when its transcript last changed: the row's own agent when it names one, else the
// latest-stopped agent under key whose transcript last changed at or after since (the row's begin)
// and whose id no row holds -- never a stale stop from an earlier attempt. "" when none.
func dtStoppedAgent(session, key, rowAgent string, since time.Time, held map[string]bool) (string, time.Time) {
	if session == "" {
		return "", time.Time{}
	}
	paths, _ := filepath.Glob(filepath.Join(strings.TrimSuffix(session, ".jsonl"), "subagents", "agent-*.jsonl"))
	id, at := "", time.Time{}
	for _, p := range paths {
		m := dtAgentTranscript.FindStringSubmatch(filepath.Base(p))
		if m == nil || (rowAgent != "" && m[1] != rowAgent) || (rowAgent == "" && held[m[1]]) {
			continue
		}
		var meta struct {
			Description   string `json:"description"`
			AgentType     string `json:"agentType"`
			ToolUseID     string `json:"toolUseId"`
			StoppedByUser bool   `json:"stoppedByUser"`
		}
		b, err := os.ReadFile(strings.TrimSuffix(p, ".jsonl") + ".meta.json")
		if err != nil || json.Unmarshal(b, &meta) != nil || !meta.StoppedByUser {
			continue
		}
		prompt, _, _ := core.AgentTranscript(p)
		k := ""
		if km := core.KeyLine.FindStringSubmatch(prompt); km != nil {
			k = km[1]
		} else {
			k = dtKey("", meta.Description, meta.AgentType, meta.ToolUseID)
		}
		st, err := os.Stat(p)
		if k != key || err != nil || !st.ModTime().After(at) || (rowAgent == "" && st.ModTime().Before(since)) {
			continue
		}
		id, at = m[1], st.ModTime()
	}
	return id, at
}

// dtRoleID is the dispatch's policy role id: the prompt's `Role:` line, else -- for a flow-* type --
// the one role its key (dtKey: the `Key:` line, else the description's key word) names in
// dtKeyRoles, a panel reviewer's being panel-rerun when the description says "rerun"; else explorer
// (Explore) or general. "" for a flow-* type neither resolves.
func dtRoleID(prompt, description, typ string) string {
	if m := dtRoleLine.FindStringSubmatch(prompt); m != nil {
		return m[1]
	}
	if strings.HasPrefix(typ, "flow-") {
		key := dtKey(prompt, description, typ, "")
		for _, kr := range dtKeyRoles {
			if !kr.key.MatchString(key) {
				continue
			}
			if kr.role == "panel-reviewer" && slices.Contains(strings.Fields(description), "rerun") {
				return "panel-rerun"
			}
			return kr.role
		}
		return ""
	}
	return map[string]string{"Explore": "explorer", "general-purpose": "general", "claude": "general", "": "general"}[typ]
}

// dtPromptRequest is the request the prompt names: its `Request: <n>` line, else the n of a
// `<change>-r<n>` worktree it names; "" for none.
func dtPromptRequest(prompt, change string) string {
	if m := dtRequestLine.FindStringSubmatch(prompt); m != nil {
		return m[1]
	}
	if m := regexp.MustCompile(`-worktrees/` + regexp.QuoteMeta(change) + `-r(\d+)(?:[^A-Za-z0-9_-]|$)`).FindStringSubmatch(prompt); m != nil {
		return m[1]
	}
	return ""
}

// dtRequestDeny is the deny reason for a /flow-interactive dispatch whose request is not open in
// the store, "" when it passes (see the header's step 4).
func dtRequestDeny(env core.Env, payload, in map[string]any, run dtRun) string {
	prompt, typ := strOf(in["prompt"]), strOf(in["subagent_type"])
	switch dtRoleID(prompt, strOf(in["description"]), typ) {
	case "implementer", "operator-asked", "general":
	default:
		return ""
	}
	key := dtKey(prompt, strOf(in["description"]), typ, strOf(payload["tool_use_id"]))
	if typ == "Explore" || typ == "Plan" || strings.HasPrefix(key, "self-review-") || strings.HasPrefix(key, "panel-") {
		return ""
	}
	if run.command != "/flow-interactive" || run.change == "" || run.project == "" ||
		dtFinished(env, run.project, "", run.change) {
		return ""
	}
	v, err := core.GetJSON(env, "/api/v1/records/"+url.PathEscape(run.project)+"/"+url.PathEscape(run.change)+"/requests", hookBound(env, 2*time.Second))
	list, ok := v.([]any)
	if err != nil || !ok {
		return ""
	}
	want, next := dtPromptRequest(prompt, run.change), 1
	for _, r := range list {
		m, _ := r.(map[string]any)
		n, _ := m["n"].(json.Number)
		i, nerr := n.Int64()
		if nerr != nil {
			continue
		}
		if int(i) >= next {
			next = int(i) + 1
		}
		if want != "" && n.String() == want && m["endedAt"] == nil {
			return ""
		}
	}
	wt := strOf(payload["cwd"])
	if wt == "" {
		wt = "<session-worktree>"
	}
	why := "names no request (no `Request: <n>` line, no " + run.change + "-r<n> worktree)"
	if want != "" {
		why = "names request " + want + ", which the store holds ended or not at all"
	}
	return "Dispatch blocked (request-missing): this /flow-interactive dispatch " + why + ".\n\n" +
		"Every operator ask is a request recorded before its work is dispatched, so its dispatches, " +
		"landing and outcome read under it. Record it, then re-send this call with the line added:\n\n" +
		"  flow record request begin -C " + wt + " -change " + run.change + " -n " + strconv.Itoa(next) + " -title '<one line>'\n\n" +
		"  Request: " + strconv.Itoa(next) + "\n\n" +
		"(For an ask already recorded and still open, add `Request: <its n>` instead.) A request whose " +
		"work lives in another repository passes with any worktree path once the prompt carries its " +
		"`Request:` line."
}

// dtPairDeny is the deny reason for a dispatch in a flow session whose change is not FINISHED and
// whose subagent_type + model + effort is none of its role's allowed pairs, "" when it passes (see
// the header's step 5).
func dtPairDeny(env core.Env, payload, in map[string]any, run dtRun) string {
	typ, model, effort := strOf(in["subagent_type"]), strOf(in["model"]), strOf(in["effort"])
	role := dtRoleID(strOf(in["prompt"]), strOf(in["description"]), typ)
	if (role == "" && !strings.HasPrefix(typ, "flow-")) || payload["antigravity"] == true {
		return ""
	}
	if run.change == "" || run.project == "" || dtFinished(env, run.project, "", run.change) {
		return ""
	}
	if role == "" {
		return dtRoleMissingReason
	}
	v, err := core.GetJSON(env, "/api/v1/policy", hookBound(env, 2*time.Second))
	table, _ := v.(map[string]any)
	row, ok := table[role].(map[string]any)
	if err != nil || !ok {
		return ""
	}
	var lines []string
	for _, list := range []any{row["base"], row["optin"]} {
		l, _ := list.([]any)
		for _, p := range l {
			pm, pt, pe, fixed, ok := core.ClaudePair(strOf(p))
			if !ok {
				continue // another harness's pair
			}
			if model != "" && strings.EqualFold(pm, model) && pt == typ && (effort == pe || (fixed && effort == "")) {
				return dtPickDeny(env, payload, in, run, role, typ, model, effort)
			}
			if fixed {
				pe = "(none, or " + pe + ")"
			}
			lines = append(lines, "  subagent_type: "+pt+", model: "+pm+", effort: "+pe)
		}
	}
	if len(lines) == 0 {
		return ""
	}
	passedModel, passedEffort := model, effort
	if passedModel == "" {
		passedModel = "(none)"
	}
	if passedEffort == "" {
		passedEffort = "(none: inherits the session's)"
		if m := dtFlowEffort.FindStringSubmatch(typ); m != nil {
			passedEffort = "(none: " + m[1] + " by its type)"
		}
	}
	return "Dispatch blocked (pair-not-allowed): this dispatch is role " + role + ", and subagent_type " + typ +
		", model " + passedModel + ", effort " + passedEffort + " is none of its allowed pairs.\n\n" +
		"Every dispatch runs on a pair its role allows (`flow policy get`, skills/flow-contracts/model-policy.md); " +
		"pick one with `flow-guard pair-judge " + role + " <prompt file>` and re-send this call with exactly one of:\n\n" +
		strings.Join(lines, "\n") + "\n\n" +
		"`model` is required; an Explore or `@<effort>` type takes `effort` explicitly, else it inherits the session's. " +
		"To run this dispatch on another pair, the operator adds it to " + role + "'s allowed pairs in the Agent roles view first."
}

// dtPickDeny is the deny reason for an allowed pair that is not the one flow-guard pair-judge picked
// for the dispatch's key, "" when it is (see the header's step 5).
func dtPickDeny(env core.Env, payload, in map[string]any, run dtRun, role, typ, model, effort string) string {
	prompt := strOf(in["prompt"])
	key := dtKey(prompt, strOf(in["description"]), typ, strOf(payload["tool_use_id"]))
	if strings.HasPrefix(key, "self-review-") {
		return ""
	}
	main, _ := dtChangeMain(env, strOf(payload["cwd"]), run.project, prompt)
	if main == "" {
		return ""
	}
	if effort == "" {
		if m := dtFlowEffort.FindStringSubmatch(typ); m != nil {
			effort = m[1]
		}
	}
	path := core.SDDReadPath(filepath.Join(main+"-worktrees", run.change), "pair-judge", key+".pick")
	how := "write the prompt to " + strings.TrimSuffix(path, ".pick") + ".md, run `flow-guard pair-judge " + role + " " +
		strings.TrimSuffix(path, ".pick") + ".md`, carry a column-0 `Key: " + key + "` line in the prompt, and dispatch on the pair it prints"
	b, err := os.ReadFile(path)
	if err != nil {
		return "Dispatch blocked (pair-pick-missing): this dispatch is role " + role + " and key " + key + ", and flow-guard pair-judge has not picked its pair.\n\n" +
			"Every dispatch runs on the pair pair-judge picks, never one chosen by hand: " + how + "."
	}
	line, _, _ := strings.Cut(string(b), "\n")
	if f := strings.Fields(line); len(f) >= 2 && strings.EqualFold(f[0], model) && f[1] == effort {
		return ""
	}
	return "Dispatch blocked (pair-pick-mismatch): this dispatch is role " + role + " and key " + key + " on model " + model + ", effort " + effort +
		", but flow-guard pair-judge picked `" + line + "`.\n\nRe-send it on the picked pair, or re-run the pick: " + how + "."
}

// dtKey is a dispatch's row key: the prompt's column-0 `Key:` line, else the description's
// explore-/design- word, else -- for an agent not of a planning type (Explore, Plan) -- its first
// word when dtBeginKey matches it, else agent-<tool_use_id>. The begin and the end derive it alike.
func dtKey(prompt, description, typ, toolUseID string) string {
	if m := core.KeyLine.FindStringSubmatch(prompt); m != nil && dtAdHocKey.MatchString(m[1]) {
		return m[1]
	}
	if m := dtPlanningKey.FindStringSubmatch(description); m != nil {
		return m[1]
	}
	if w := strings.Fields(description); typ != "Explore" && typ != "Plan" && len(w) > 0 && dtBeginKey.MatchString(w[0]) {
		return w[0]
	}
	if toolUseID != "" {
		return "agent-" + toolUseID
	}
	return ""
}

// dtEnd ends the stopping agent's row.
func dtEnd(env core.Env, payload map[string]any) {
	transcript, session := strOf(payload["agent_transcript_path"]), strOf(payload["session_id"])
	prompt, final, err := core.AgentTranscript(transcript)
	if err != nil || session == "" {
		return
	}
	if f := strOf(payload["last_assistant_message"]); strings.TrimSpace(f) != "" {
		final = f
	}
	var meta struct {
		Description string `json:"description"`
		AgentType   string `json:"agentType"`
		ToolUseID   string `json:"toolUseId"`
		Parent      string `json:"parentAgentId"`
	}
	b, _ := os.ReadFile(strings.TrimSuffix(transcript, ".jsonl") + ".meta.json")
	_ = json.Unmarshal(b, &meta)
	key := ""
	if m := core.KeyLine.FindStringSubmatch(prompt); m != nil {
		key = m[1]
	} else {
		key = dtKey("", meta.Description, meta.AgentType, meta.ToolUseID)
	}
	if key == "" || strings.TrimSpace(final) == "" || core.OwesHandback(transcript) ||
		strings.HasPrefix(key, "self-review-") {
		return
	}
	run := dtSession(env, session, strOf(payload["cwd"]), prompt)
	_, dir := dtChangeMain(env, strOf(payload["cwd"]), run.project, prompt)
	if run.change == "" || dir == "" {
		return
	}
	// A BLOCKED report ends the row aborted: `-outcome blocked` needs a -cause its report does not
	// carry.
	outcome := "completed"
	if core.Blocked(final) {
		outcome = "aborted"
	}
	end := []string{"record", "dispatch", "end", "-C", dir, "-change", run.change, "-key", key,
		"-session-token", caller.For(session, meta.Parent), "-outcome", outcome}
	request := dtPromptRequest(prompt, run.change)
	if request == "" {
		request = run.request
	}
	if request != "" {
		end = append(end, "-request", request) // the key holds a row per request; end this one's
	}
	if m := dtAgentTranscript.FindStringSubmatch(filepath.Base(transcript)); m != nil {
		end = append(end, "-agent-id", m[1]) // lets a resumed agent's later stop move the row's end
	}
	if sha := dtCommit(env, final, strOf(payload["cwd"]), dir); sha != "" {
		end = append(end, "-commit", sha)
	}
	_, _, _ = hookRun(env, hookBound(env, 10*time.Second), "", "flow", end...)
}

// dtCommit is the full sha of report's last commit: line: a full one as written, an abbreviated
// one resolved by git in the worktree its line names, else cwd, else dir; "" when none resolves.
func dtCommit(env core.Env, report, cwd, dir string) string {
	wt, sha := core.LastCommit(report)
	if len(sha) == 40 || sha == "" {
		return sha
	}
	for _, d := range []string{wt, cwd, dir} {
		if d == "" {
			continue
		}
		out, rc, err := hookRun(env, hookBound(env, 5*time.Second), "", "git", "-C", d, "rev-parse", "-q", "--verify", sha+"^{commit}")
		if full := strings.TrimSpace(string(out)); err == nil && rc == 0 && len(full) == 40 {
			return full
		}
	}
	return ""
}

type dtRun struct{ change, project, request, command, stage string }

// dtSession is the session's latest open stage run, else its latest. When the session holds none
// (a resumed session runs under a new id), it is the same of the change named by the branch of
// cwd, else of a `<main>-worktrees/<dir>` path the prompt names — the branch as is, else with a
// request branch's `-r<n>` cut — under that checkout's project. All "" when none resolves or the
// store does not answer.
func dtSession(env core.Env, session, cwd, prompt string) dtRun {
	if session != "" {
		if run, err := dtLatestRun(env, url.Values{"session_id": {session}}, hookBound(env, 2*time.Second)); run.change != "" || err != nil {
			return run
		}
	}
	for _, d := range append([]string{cwd}, dtWorktreeDir.FindAllString(prompt, -1)...) {
		if d == "" {
			continue
		}
		out, rc, err := hookRun(env, hookBound(env, 5*time.Second), "", "git", "-C", d, "branch", "--show-current")
		branch := strings.TrimSpace(string(out))
		main, _ := dtChangeMain(env, d, "", "")
		if err != nil || rc != 0 || branch == "" || main == "" {
			continue
		}
		names := []string{branch}
		if cut := dtRequestBranch.ReplaceAllString(branch, ""); cut != branch {
			names = append(names, cut)
		}
		for _, name := range names {
			if run, err := dtLatestRun(env, url.Values{"name": {name}, "project_key": {core.ProjectKey(main)}}, hookBound(env, 2*time.Second)); run.change != "" || err != nil {
				return run
			}
		}
	}
	return dtRun{}
}

var (
	// dtRequestBranch is a /flow-interactive request branch's `-r<n>` suffix.
	dtRequestBranch = regexp.MustCompile(`-r\d+$`)
	// dtWorktreeDir is a `<main>-worktrees/<dir>` path a prompt names.
	dtWorktreeDir = regexp.MustCompile("/[^\\s`'\"]+?-worktrees/[^\\s`'\"/]+")
)

// dtLatestRun is the latest open stage run q filters to, else its latest; all "" and err when the
// store does not answer within bound.
func dtLatestRun(env core.Env, q url.Values, bound time.Duration) (dtRun, error) {
	// ponytail: an open run older than the 50 latest is missed; filter ended_at server-side if that bites.
	q.Set("sort", "-started_at")
	q.Set("limit", "50")
	v, err := core.GetJSON(env, "/api/v1/stage-runs?"+q.Encode(), bound)
	body, _ := v.(map[string]any)
	list, _ := body["stageRuns"].([]any)
	var run map[string]any
	for _, r := range list {
		m, _ := r.(map[string]any)
		if m == nil || err != nil {
			continue
		}
		if run == nil {
			run = m
		}
		if m["endedAt"] == nil {
			run = m
			break
		}
	}
	out := dtRun{change: strOf(run["changeName"]), project: strOf(run["projectKey"]), command: strOf(run["command"]), stage: strOf(run["stage"])}
	if n, ok := run["request"].(json.Number); ok && n.String() != "0" {
		out.request = n.String()
	}
	return out, err
}

// dtChangeMain is the main checkout of the session's change and the directory a `flow record`
// call takes as -C: cwd's main checkout and cwd when project is "" or that checkout's key; else
// the first `<main>-worktrees/` path the prompt names whose key is project, else the checkout the
// store holds for project, twice. "" when none is.
func dtChangeMain(env core.Env, cwd, project, prompt string) (main, dir string) {
	out, rc, err := hookRun(env, hookBound(env, 5*time.Second), "", "git", "-C", cwd, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err == nil && rc == 0 && cwd != "" {
		main = realpath(filepath.Dir(filepath.Clean(strings.TrimSpace(string(out)))))
	}
	if project == "" || core.ProjectKey(main) == project {
		return main, cwd
	}
	for _, m := range dtWorktreesPath.FindAllStringSubmatch(prompt, -1) {
		if cand := realpath(m[1]); core.ProjectKey(cand) == project {
			return cand, cand
		}
	}
	root := core.ProjectRoots(env, hookBound(env, 2*time.Second))[project]
	return root, root
}

// dtFinished is whether the store holds change FINISHED; false when it does not answer.
func dtFinished(env core.Env, project, main, change string) bool {
	if project == "" {
		project = core.ProjectKey(main)
	}
	v, err := core.GetJSON(env, "/api/v1/changes/"+url.PathEscape(project)+"/"+url.PathEscape(change), hookBound(env, 2*time.Second))
	m, _ := v.(map[string]any)
	return err == nil && m["state"] == "FINISHED"
}

// dtReadPick is the `<source>: <reason>` of the `<model> <effort> <source> <reason…>` line
// flow-guard pair-judge saved, "" when the file is absent or its first line does not parse.
func dtReadPick(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	line, _, _ := strings.Cut(string(b), "\n")
	f := strings.Fields(line)
	if len(f) < 4 {
		return ""
	}
	return f[2] + ": " + strings.Join(f[3:], " ")
}

// realpath is p with every symlink resolved; a tail that does not exist is kept below its nearest
// existing ancestor's resolved path.
func realpath(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	parent := filepath.Dir(p)
	if parent == p {
		return p
	}
	return filepath.Join(realpath(parent), filepath.Base(p))
}
