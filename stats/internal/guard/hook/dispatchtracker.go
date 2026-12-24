package hook

import (
	"encoding/json"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/tweety53/agents/stats/internal/caller"
	"github.com/tweety53/agents/stats/internal/guard/core"
	"github.com/tweety53/agents/stats/internal/records"
)

// flow-guard hook dispatch-tracker — registered on PreToolUse (Agent|Task) and SubagentStop.
//
// A dispatch's role is its prompt's `Role:` line, else explorer for Explore and general for
// general-purpose, claude and an untyped one; any other type has none (dtRoleID). Its key is its
// prompt's `Key:` line (dtKey). "In a flow session" below means the session resolves to a change
// (dtSession) that is not FINISHED.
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
//  4. In a flow session, a dispatch whose role records.KeyShapes holds is denied (key-invalid)
//     unless its key is one of that role's shapes. A role with no shape gets no row.
//
//  5. In a flow session run by /flow-interactive, an implementer, operator-asked or general dispatch
//     -- not an Explore or Plan type -- is denied (request-missing) unless its
//     prompt names an open request, by a `Request: <n>` line or a `<change>-r<n>` worktree: every
//     operator ask is recorded before its work is dispatched, so its dispatches, landing and outcome
//     read under it. A request's work may live in another repository than the session's, so with a
//     `Request:` line any worktree path passes.
//
//  6. In a flow session, a dispatch whose subagent_type + model + effort is none of its role's
//     allowed pairs in flowd's /api/v1/policy is denied (pair-not-allowed); an opt-in pair counts
//     only when the prompt's `Pair:` line names it. A `<model>/flow-<effort>` pair takes that type
//     with no effort or that effort; a `<model>/<type>@<effort>` pair needs `effort` passed, since an
//     absent one inherits the session's. A missing `model` matches no pair. An Antigravity dispatch
//     is checked by its `Model` (none is `inherit`) against its role's base `agy/<tier>` pairs; an
//     opt-in pair is a Claude Code one. A dispatch with no role, one whose role the policy does not
//     hold and one whose role has no pair for its harness pass.
//
//  7. In a flow session, a dispatch whose role records.KeyShapes holds is denied (stage-missing)
//     when the change has no open stage run its row can link to: one of the dispatch's request or of
//     none, or any when the dispatch has no request -- the store's own rule.
//
//  8. In a flow session, a dispatch whose role records.KeyShapes holds has its row begun with `flow
//     record dispatch begin`, unless one of its own request is open under its key. An open row whose agent
//     the operator stopped (dtStoppedAgent) is ended aborted first, so the restart begins after that
//     end and is the key's next attempt. The request is the prompt's, else the stage run's.
//
// SubagentStop: the stopping agent's row is ended with `flow record dispatch end`, `aborted` when
// the last `status:` line of its final message is BLOCKED and `completed` otherwise, with its agent
// id and the message's last `commit: <sha>` line. The key is dtKey's, off the transcript's prompt. A
// stop with no final message, or one still owing its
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
	dtFlowEffort      = regexp.MustCompile(`^flow-(low|medium|high|xhigh|max)$`)
	dtWorktreesPath   = regexp.MustCompile("(/[^\\s`'\"]+?)-worktrees/")
	dtAgentTranscript = regexp.MustCompile(`^agent-(a[0-9a-f]{16})\.jsonl$`)
)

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
	if run.change == "" || run.project == "" || dtFinished(env, run.project, run.change) {
		return
	}
	for _, deny := range []func(core.Env, map[string]any, map[string]any, dtRun) string{dtKeyDeny, dtRequestDeny, dtPairDeny, dtStageDeny} {
		if reason := deny(env, payload, in, run); reason != "" {
			_, _ = io.WriteString(stdout, hookDenyJSON(reason))
			return
		}
	}
	if args := dtBegin(env, payload, in, run); args != nil {
		_, _, _ = hookRun(env, hookBound(env, 10*time.Second), "", "flow", args...)
	}
}

// dtKeyDeny is the deny reason for a dispatch whose role gets a row and whose key is none of that
// role's shapes, "" when it passes.
func dtKeyDeny(_ core.Env, _, in map[string]any, _ dtRun) string {
	prompt := strOf(in["prompt"])
	role := dtRoleID(prompt, strOf(in["subagent_type"]))
	if _, ok := records.KeyShapes[role]; !ok {
		return ""
	}
	_, err := records.ParseKey(role, dtKey(prompt))
	if err == nil {
		return ""
	}
	return "Dispatch blocked (key-invalid): " + err.Error() + ".\n\n" +
		"The key names the dispatch's row. Re-send this call with a column-0 `Key: <key>` line in the " +
		"prompt, in one of those forms; if the role is wrong, correct its `Role: <id>` line too."
}

// dtStageDeny is the deny reason for a dispatch whose role gets a row while its change has no open
// stage run that row can link to, by the rule of the store's dispatchLink; "" when it passes. A
// store that does not answer passes it.
func dtStageDeny(env core.Env, _, in map[string]any, run dtRun) string {
	prompt := strOf(in["prompt"])
	key, err := records.ParseKey(dtRoleID(prompt, strOf(in["subagent_type"])), dtKey(prompt))
	if err != nil {
		return "" // no row is begun
	}
	request := dtRequest(prompt, run)
	limit := 1 // any open run will do
	if request != "" {
		limit = 500 // other requests' open runs may come first
	}
	runs, err := dtStageRuns(env, url.Values{"name": {run.change}, "project_key": {run.project}, "open": {"true"}}, limit, hookBound(env, 2*time.Second))
	if err != nil {
		return ""
	}
	for _, r := range runs {
		if n := dtRowRequest(r); r["endedAt"] == nil && (request == "" || n == "" || n == request) {
			return ""
		}
	}
	command, of, flag := run.command, "", ""
	if command == "" {
		command = "/flow"
	}
	if request != "" {
		of, flag = " for request "+request, " -request "+request
	}
	return "Dispatch blocked (stage-missing): change " + run.change + " has no open stage" + of + ".\n\n" +
		"A dispatch's time and cost are recorded under an open stage. Open it, then re-send this call:\n\n" +
		"  flow stage begin -command '" + command + "' -stage " + key.Stage + flag + " " + run.change + "\n\n" +
		"Name another stage if the dispatch belongs to one."
}

// dtBegin is the `flow record dispatch begin` argv for the dispatch under run, nil when none is
// owed.
func dtBegin(env core.Env, payload, in map[string]any, run dtRun) []string {
	prompt, typ := strOf(in["prompt"]), strOf(in["subagent_type"])
	role := dtRoleID(prompt, typ)
	key := dtKey(prompt)
	session, cwd := strOf(payload["session_id"]), strOf(payload["cwd"])
	if _, ok := records.KeyShapes[role]; !ok || session == "" || cwd == "" {
		return nil
	}
	main, dir := dtChangeMain(env, cwd, run.project, prompt)
	if main == "" {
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
	request := dtRequest(prompt, run)
	for _, r := range rows {
		// A key holds one row per request: another request's row under it is not this one's.
		if r["key"] != key || strOf(r["sessionToken"]) != token || dtRowRequest(r) != request {
			continue
		}
		if strOf(r["outcome"]) != "" {
			continue // an ended attempt
		}
		since, _ := time.Parse(time.RFC3339Nano, strOf(r["startedAt"]))
		stopped, at := dtStoppedAgent(strOf(payload["transcript_path"]), key, strOf(r["agentId"]), since, held)
		if stopped == "" {
			return nil // a row is open under the key, its agent not stopped
		}
		end := []string{"record", "dispatch", "end", "-C", dir, "-change", run.change, "-key", key,
			"-session-token", token, "-outcome", "aborted",
			"-agent-id", stopped, "-ended-at", at.UTC().Format(time.RFC3339Nano)}
		if request != "" {
			end = append(end, "-request", request)
		}
		if _, rc, err := hookRun(env, hookBound(env, 10*time.Second), "", "flow", end...); err != nil || rc != 0 {
			return nil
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
	if request != "" {
		args = append(args, "-request", request)
	}
	return append(args, "-key", key, "-session-token", token)
}

// dtRowRequest is a dispatch row's or stage run's request as the hook passes one, "" for none.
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
			StoppedByUser bool `json:"stoppedByUser"`
		}
		b, err := os.ReadFile(strings.TrimSuffix(p, ".jsonl") + ".meta.json")
		if err != nil || json.Unmarshal(b, &meta) != nil || !meta.StoppedByUser {
			continue
		}
		prompt, _, _ := core.AgentTranscript(p)
		st, err := os.Stat(p)
		if dtKey(prompt) != key || err != nil || !st.ModTime().After(at) || (rowAgent == "" && st.ModTime().Before(since)) {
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

// dtRequest is the dispatch's request: the prompt's, else run's; "" for none.
func dtRequest(prompt string, run dtRun) string {
	if n := dtPromptRequest(prompt, run.change); n != "" {
		return n
	}
	return run.request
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
	if typ == "Explore" || typ == "Plan" || run.command != "/flow-interactive" {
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

// dtPairDeny is the deny reason for a dispatch whose pair -- subagent_type + model + effort, on
// Antigravity its model alone -- is none of its role's allowed pairs, "" when it passes. An
// unreadable policy passes it.
func dtPairDeny(env core.Env, payload, in map[string]any, _ dtRun) string {
	typ, model, effort := strOf(in["subagent_type"]), strOf(in["model"]), strOf(in["effort"])
	role := dtRoleID(strOf(in["prompt"]), typ)
	if role == "" {
		return ""
	}
	v, err := core.GetJSON(env, "/api/v1/policy", hookBound(env, 2*time.Second))
	table, _ := v.(map[string]any)
	row, ok := table[role].(map[string]any)
	if err != nil || !ok {
		return ""
	}
	if payload["antigravity"] == true {
		return dtAgyPairDeny(role, model, row)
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

// dtAgyPairDeny is dtPairDeny for an Antigravity call of role passing model, under role's policy
// row.
func dtAgyPairDeny(role, model string, row map[string]any) string {
	if model == "" {
		model = "inherit"
	}
	var lines []string
	base, _ := row["base"].([]any)
	for _, p := range base {
		tier, ok := core.AgyPair(strOf(p))
		if !ok {
			continue // another harness's pair
		}
		if tier == model {
			return ""
		}
		lines = append(lines, "  model: "+tier)
	}
	if len(lines) == 0 {
		return ""
	}
	return "Dispatch blocked (pair-not-allowed): this dispatch is role " + role + ", and model " + model +
		" is none of its allowed pairs.\n\n" +
		"Every dispatch runs on a pair its role allows (`flow policy get`); " +
		"pick one with `flow-guard pair-judge --harness antigravity " + role + " <prompt file>` and re-send this call with exactly one of:\n\n" +
		strings.Join(lines, "\n") + "\n\n" +
		"To run this dispatch on another pair, the operator adds it to " + role + "'s allowed pairs in the Agent roles view first."
}

// dtKey is a dispatch's row key: the prompt's column-0 `Key:` line, "" for none.
func dtKey(prompt string) string {
	if m := core.KeyLine.FindStringSubmatch(prompt); m != nil {
		return m[1]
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
		Parent string `json:"parentAgentId"`
	}
	b, _ := os.ReadFile(strings.TrimSuffix(transcript, ".jsonl") + ".meta.json")
	_ = json.Unmarshal(b, &meta)
	key := dtKey(prompt)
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
	request := dtRequest(prompt, run)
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

type dtRun struct{ change, project, request, command string }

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
	runs, err := dtStageRuns(env, q, 50, bound)
	var run map[string]any
	for _, m := range runs {
		if run == nil {
			run = m
		}
		if m["endedAt"] == nil {
			run = m
			break
		}
	}
	return dtRun{change: strOf(run["changeName"]), project: strOf(run["projectKey"]), request: dtRowRequest(run), command: strOf(run["command"])}, err
}

// dtStageRuns is the limit latest stage runs q filters to, newest first; err when the store does
// not answer within bound.
func dtStageRuns(env core.Env, q url.Values, limit int, bound time.Duration) ([]map[string]any, error) {
	q.Set("sort", "-started_at")
	q.Set("limit", strconv.Itoa(limit))
	v, err := core.GetJSON(env, "/api/v1/stage-runs?"+q.Encode(), bound)
	if err != nil {
		return nil, err
	}
	body, _ := v.(map[string]any)
	list, _ := body["stageRuns"].([]any)
	var runs []map[string]any
	for _, r := range list {
		if m, ok := r.(map[string]any); ok {
			runs = append(runs, m)
		}
	}
	return runs, nil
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
func dtFinished(env core.Env, project, change string) bool {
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
