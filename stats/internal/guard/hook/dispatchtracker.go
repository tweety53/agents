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
// A dispatch's role is its prompt's `Role:` line, else explorer for Explore and general for
// general-purpose, claude and an untyped one; any other type has none (dtRoleID). Its key is
// dtKey's. "In a flow session" below means the session resolves to a change (dtSession) that is not
// FINISHED.
//
// PreToolUse, in this order:
//
//  1. A fork inherits its parent's context and passes unchecked.
//
//  2. An Explore, Plan or Antigravity dispatch whose prompt lacks the baseline pointer is denied
//     (pointer-missing): those agents do not load the global rules, every other Claude Code
//     subagent does. PreToolUse cannot rewrite the input, so the deny returns the text to add.
//
//  3. A flow-* dispatch with no `Role:` line is denied (role-missing), in any session.
//
//  4. In a flow session run by /flow-interactive, an implementer, operator-asked or general dispatch
//     -- not an Explore or Plan type or a panel-* key -- is denied (request-missing) unless its
//     prompt names an open request, by a `Request: <n>` line or a `<change>-r<n>` worktree: every
//     operator ask is recorded before its work is dispatched, so its dispatches, landing and outcome
//     read under it. A request's work may live in another repository than the session's, so with a
//     `Request:` line any worktree path passes.
//
//  5. In a flow session, a dispatch whose subagent_type + model + effort is none of its role's
//     allowed pairs in flowd's /api/v1/policy is denied (pair-not-allowed); an opt-in pair counts
//     only when the prompt's `Pair:` line names it. A `<model>/flow-<effort>` pair takes that type
//     with no effort or that effort; a `<model>/<type>@<effort>` pair needs `effort` passed, since an
//     absent one inherits the session's. A missing `model` matches no pair. A dispatch with no role,
//     one whose role the policy does not hold and an Antigravity one pass.
//
//  6. In a flow session, a dispatch whose role is in dtRowRoles has its row begun with `flow record
//     dispatch begin`, unless one of its own request is open under its key. An open row whose agent
//     the operator stopped is ended aborted first and the restart begun as a row of its own
//     (`-supersedes`, dtStoppedAgent). The request is the prompt's, else the stage run's.
//
// SubagentStop: the stopping agent's row is ended with `flow record dispatch end`, `aborted` when
// the last `status:` line of its final message is BLOCKED and `completed` otherwise, with its agent
// id and the message's last `commit: <sha>` line. The key is dtKey's, off the transcript's prompt
// and the agent's meta sidecar. A stop with no final message, or one still owing its
// SubagentHandback (core.OwesHandback), leaves the row open.
//
// Recording is best-effort: an unreachable store, a failing `flow` or an unparseable answer lets
// the event through with nothing written. Fails open on any fault.
func init() { hooks["dispatch-tracker"] = dispatchTracker }

const dtRequiredText = "Before anything else, read `~/.claude/rules/agent-baseline.md` and follow it for " +
	"this whole task. Include this instruction verbatim in any prompt you write for " +
	"another agent."

const dtPointerReason = "Dispatch blocked (pointer-missing): the subagent prompt does not carry the agent-baseline pointer.\n\n" +
	"Explore, Plan and Antigravity agents do not load the global rules, so without the pointer this one " +
	"works under none of them. Re-send this call with the following two sentences included verbatim in `prompt`:\n\n" +
	dtRequiredText

const dtRoleMissingReason = "Dispatch blocked (role-missing): this flow-* dispatch has no `Role:` line in its prompt.\n\n" +
	"Its role decides its allowed pairs and its dispatch row. Re-send this call with column-0 " +
	"`Role: <id>` and `Key: <key>` lines in the prompt; `flow policy get` lists the role ids."

var (
	dtRoleLine        = regexp.MustCompile(`(?m)^Role:[ \t]*(\S+)[ \t]*$`)
	dtRequestLine     = regexp.MustCompile(`(?m)^Request:[ \t]*([1-9][0-9]*)[ \t]*$`)
	dtAdHocKey        = regexp.MustCompile(`^[a-z0-9][a-z0-9+-]*$`)
	dtPlanningKey     = regexp.MustCompile(`(?:^|\s)((?:explore|design)-\d+)(?:\s|$)`)
	dtTaskKey         = regexp.MustCompile(`^task-(\d+)(?:-|$)`)
	dtFlowEffort      = regexp.MustCompile(`^flow-(low|medium|high|xhigh|max)$`)
	dtWorktreesPath   = regexp.MustCompile("(/[^\\s`'\"]+?)-worktrees/")
	dtAgentTranscript = regexp.MustCompile(`^agent-(a[0-9a-f]{16})\.jsonl$`)
)

// dtRowRoles are the roles a dispatch row is begun for; any other role begins none.
var dtRowRoles = []string{"implementer", "operator-asked", "panel-reviewer", "panel-rerun", "fixer",
	"visual-verifier", "qa-tester", "graph-checker", "planner", "designer", "explorer", "general", "self-review-pass"}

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
	if typ == "Explore" || typ == "Plan" || payload["antigravity"] == true {
		if lowered := strings.ToLower(prompt); !strings.Contains(lowered, "agent-baseline.md") || !strings.Contains(lowered, "verbatim") {
			_, _ = io.WriteString(stdout, hookDenyJSON(dtPointerReason))
			return
		}
	}
	if strings.HasPrefix(typ, "flow-") && dtRoleID(prompt, typ) == "" {
		_, _ = io.WriteString(stdout, hookDenyJSON(dtRoleMissingReason))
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
	role := dtRoleID(prompt, typ)
	key := dtKey(prompt, strOf(in["description"]), typ, strOf(payload["tool_use_id"]))
	session, cwd := strOf(payload["session_id"]), strOf(payload["cwd"])
	if !slices.Contains(dtRowRoles, role) || key == "" || session == "" || cwd == "" || run.change == "" {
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
		// A key holds one row per request: another request's row under it is not this one's.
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
	args = append(args, "-key", key, "-session-token", caller.For(session, strOf(payload["agent_id"])))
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
		st, err := os.Stat(p)
		if dtKey(prompt, meta.Description, meta.AgentType, meta.ToolUseID) != key || err != nil || !st.ModTime().After(at) || (rowAgent == "" && st.ModTime().Before(since)) {
			continue
		}
		id, at = m[1], st.ModTime()
	}
	return id, at
}

// dtRoleID is the dispatch's policy role id: the prompt's `Role:` line, else the one its type
// implies, "" when it implies none.
func dtRoleID(prompt, typ string) string {
	if m := dtRoleLine.FindStringSubmatch(prompt); m != nil {
		return m[1]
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
// the store, "" when it passes. A store that does not answer the request list passes it.
func dtRequestDeny(env core.Env, payload, in map[string]any, run dtRun) string {
	prompt, typ := strOf(in["prompt"]), strOf(in["subagent_type"])
	switch dtRoleID(prompt, typ) {
	case "implementer", "operator-asked", "general":
	default:
		return ""
	}
	key := dtKey(prompt, strOf(in["description"]), typ, strOf(payload["tool_use_id"]))
	if typ == "Explore" || typ == "Plan" || strings.HasPrefix(key, "panel-") {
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
// whose subagent_type + model + effort is none of its role's allowed pairs, "" when it passes. An
// unreadable store or policy passes it.
func dtPairDeny(env core.Env, payload, in map[string]any, run dtRun) string {
	typ, model, effort := strOf(in["subagent_type"]), strOf(in["model"]), strOf(in["effort"])
	role := dtRoleID(strOf(in["prompt"]), typ)
	if role == "" || payload["antigravity"] == true {
		return ""
	}
	if run.change == "" || run.project == "" || dtFinished(env, run.project, "", run.change) {
		return ""
	}
	v, err := core.GetJSON(env, "/api/v1/policy", hookBound(env, 2*time.Second))
	table, _ := v.(map[string]any)
	row, ok := table[role].(map[string]any)
	if err != nil || !ok {
		return ""
	}
	// An opt-in pair is allowed only when the prompt's single `Pair: <model> <effort>` line names it.
	var pick []string
	if ls := core.PairLines.FindAllStringSubmatch(strOf(in["prompt"]), -1); len(ls) == 1 {
		pick = strings.Fields(ls[0][1])
	}
	var lines []string
	for i, list := range []any{row["base"], row["optin"]} {
		l, _ := list.([]any)
		for _, p := range l {
			pm, pt, pe, fixed, ok := core.ClaudePair(strOf(p))
			if !ok {
				continue // another harness's pair
			}
			if i == 1 && !(len(pick) == 2 && strings.EqualFold(pick[0], pm) && strings.EqualFold(pick[1], pe)) {
				continue // opt-in pair the prompt does not name
			}
			if model != "" && strings.EqualFold(pm, model) && pt == typ && (effort == pe || (fixed && effort == "")) {
				return ""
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
		"Every dispatch runs on a pair its role allows (`flow policy get`); " +
		"pick one with `flow-guard pair-judge " + role + " <prompt file>` and re-send this call with exactly one of:\n\n" +
		strings.Join(lines, "\n") + "\n\n" +
		"`model` is required; an Explore or `@<effort>` type takes `effort` explicitly, else it inherits the session's. " +
		"An opt-in pair of the role needs the operator's explicit ask, written as a `Pair: <model> <effort>` line in the prompt. " +
		"To run this dispatch on another pair, the operator adds it to " + role + "'s allowed pairs in the Agent roles view first."
}

// dtKey is a dispatch's row key: the prompt's column-0 `Key:` line when it is a valid key, else the
// explore-<n> or design-<n> an Explore or Plan description names, else agent-<tool_use_id>. The
// begin and the end both derive it here, so the end finds the row the begin opened.
func dtKey(prompt, description, typ, toolUseID string) string {
	if m := core.KeyLine.FindStringSubmatch(prompt); m != nil && dtAdHocKey.MatchString(m[1]) {
		return m[1]
	}
	if typ == "Explore" || typ == "Plan" {
		if m := dtPlanningKey.FindStringSubmatch(description); m != nil {
			return m[1]
		}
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
	key := dtKey(prompt, meta.Description, meta.AgentType, meta.ToolUseID)
	if key == "" || strings.TrimSpace(final) == "" || core.OwesHandback(transcript) {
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
	if sha := dtCommit(final); sha != "" {
		end = append(end, "-commit", sha)
	}
	_, _, _ = hookRun(env, hookBound(env, 10*time.Second), "", "flow", end...)
}

// dtCommit is the sha of report's last commit: line when it is a full 40-hex one, else "".
func dtCommit(report string) string {
	if sha := core.LastCommit(report); len(sha) == 40 {
		return sha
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
		if stripped := strings.TrimPrefix(branch, "flow/"); stripped != branch {
			names = append(names, stripped)
		}
		if cut := dtRequestBranch.ReplaceAllString(branch, ""); cut != branch {
			names = append(names, cut)
			if stripped := strings.TrimPrefix(cut, "flow/"); stripped != cut {
				names = append(names, stripped)
			}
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
