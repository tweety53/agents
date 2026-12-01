package hook

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/tweety53/agents/stats/internal/caller"
	"github.com/tweety53/agents/stats/internal/guard/core"
)

// flow-guard hook dispatch-tracker — registered on PreToolUse (Agent|Task) and SubagentStop.
//
// PreToolUse, in this order:
//
//  1. It denies a fork (subagent_type "fork") in a flow session -- one whose transcript records a
//     /flow, /flow-interactive, /flow-plan or /flow-self-review command or a Skill call on a flow
//     skill, or whose session holds a stage run in the store -- or one whose prompt names a flow
//     skill: a flow dispatch is a fresh agent whose prompt carries the paths it needs. A fork
//     outside a flow session inherits the parent's context and passes.
//  2. It denies a dispatch whose prompt does not carry the agent-baseline pointer: the rules in
//     ~/.claude/CLAUDE.md are not inherited by a dispatched agent, so the prompt must name
//     agent-baseline.md and the sentence that carries it on verbatim. PreToolUse cannot rewrite
//     the input, so the deny returns the exact text to add.
//  3. A prompt with a `Key: pipeline-fix-<k>-…` or `Key: self-review-…` line is a fix loop's
//     dispatch: `flow-guard check-loop-dispatch` records its row under the loop's change
//     (LOOP_DISPATCH_CHECK names another checker, for this hook's tests). A failure is logged to
//     stderr, never a deny.
//  4. Any other dispatch in a flow session whose change is not FINISHED has its row begun with
//     `flow record dispatch begin`, unless one is open under its key. The change, its project and
//     /flow-interactive request are the session's latest open stage run's, else its latest's,
//     skipping a loop's own changes; a `<change>-r<n>` worktree the prompt names is the request.
//     The key is dtKey's; the role the prompt's `Role:` line, else -- for a flow-* type -- the one
//     role its Key shape names (dtKeyRoles), else explorer (Explore) or general, mapped to the row
//     role dtRowRole gives it; the token caller.For the session and the payload's agent_id; the
//     pair pick the `.superpowers/sdd/pair-judge/<key>.pick` flow-guard pair-judge saved. The row's
//     project is cwd's checkout's when its key is the stage run's, else the `<main>-worktrees/`
//     checkout the prompt names under that key, else the one the store holds (dtChangeMain).
//
// SubagentStop: the stopping agent's row is ended `completed` with `flow record dispatch end`,
// under the key its transcript's last prompt carrying a `Key:` line names, else dtKey off its
// meta sidecar, its dispatcher's token (caller.For the session and the sidecar's parentAgentId),
// its agent id and the last `commit: <id> <sha>` line of its final message (the payload's
// last_assistant_message, else the transcript's). A loop or visual-verify key is ended by its own
// tool, and a stop with no final message, or one owing the SubagentHandback its harness asked for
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
	"Exempt: subagent_type \"fork\" outside a flow session, which inherits this session's " +
	"context already."

const dtForkReason = "Dispatch blocked (fork-refused): no flow phase, and no loop a phase or the self-review runs, " +
	"dispatches subagent_type \"fork\".\n\n" +
	"Re-send this call as a fresh agent on the pair its contract names, its prompt carrying " +
	"what it needs -- paths to the run's artifacts, reports and records -- never this " +
	"session's context."

var (
	dtFlowCommand  = regexp.MustCompile(`<command-name>/flow(?:-fast|-interactive|-plan|-self-review)?</command-name>`)
	dtFlowSkills   = []string{"flow", "flow-interactive", "flow-plan", "flow-self-review"}
	dtLoopKey      = regexp.MustCompile(`(?m)^[ \t]*Key:[ \t]*((?:pipeline-fix-[0-9]+|self-review-\S+)-\S+)[ \t]*$`)
	dtLoopPrefixes = []string{"pipeline-fix-", "self-review-"}
	dtRoleLine     = regexp.MustCompile(`(?m)^Role:[ \t]*(\S+)[ \t]*$`)
	dtAdHocKey     = regexp.MustCompile(`^[a-z0-9][a-z0-9+-]*$`)
	dtPlanningKey  = regexp.MustCompile(`(?:^|\s)((?:explore|design)-\d+)(?:\s|$)`)
	// dtBeginKey is a description word begun as a key: a Key shape of the dispatch sites the skills
	// name, or a planner's Explore/Plan agent's explore-<n>/design-<n>.
	dtBeginKey = regexp.MustCompile(`^(?:task-\d+(?:\+\d+)*-(?:implementer|reviewer)(?:-[a-z0-9-]+)?` +
		`|panel-\d+-[a-z][a-z0-9+-]*|panel-fix-\d+(?:-\d+)?(?:-retry)?|fix-\d+-(?:implementer|review)` +
		`|full-suite-fix-\d+|visual-verify(?:-[a-z0-9][a-z0-9-]*)?|plan-\d+|designer-\d+|operator-\d+(?:-[a-z0-9][a-z0-9-]*)?|explore-\d+|design-\d+)$`)
	dtTaskKey         = regexp.MustCompile(`^task-(\d+)-`)
	dtFlowEffort      = regexp.MustCompile(`^flow-(low|medium|high|xhigh|max)$`)
	dtWorktreesPath   = regexp.MustCompile("(/[^\\s`'\"]+?)-worktrees/")
	dtAgentTranscript = regexp.MustCompile(`^agent-(a[0-9a-f]{16})\.jsonl$`)
)

// dtRowRole maps a prompt's `Role:` id to the row role `flow record dispatch begin -role` takes:
// the inverse of launchRoleID (stats/cmd/flow/record.go).
var dtRowRole = map[string]string{
	"implementer": "implementer", "operator-asked": "implementer",
	"panel-reviewer": "reviewer", "panel-rerun": "reviewer",
	"panel-fix": "panel-fix", "minor-fix": "panel-fix", "no-progress-fixer": "panel-fix",
	"visual-verifier": "verifier",
	"planner":         "planner", "plan-designer": "planner", "designer": "planner",
	"explorer": "explorer", "general": "general",
}

// dtKeyRoles maps a `Key:` line's shape to the one role that dispatch site sends, for a flow-*
// prompt with no `Role:` line.
var dtKeyRoles = []struct {
	key  *regexp.Regexp
	role string
}{
	{regexp.MustCompile(`^task-\d+(?:\+\d+)*-implementer(?:-resume-\d+)?$`), "implementer"},
	{regexp.MustCompile(`^fix-\d+-implementer$`), "implementer"},
	{regexp.MustCompile(`^fix-\d+-review$`), "panel-reviewer"},
	{regexp.MustCompile(`^panel-fix-\d+(?:-\d+)?(?:-retry)?$`), "panel-fix"},
	{regexp.MustCompile(`^panel-\d+-minor-fix$`), "minor-fix"},
	{regexp.MustCompile(`^visual-verify(?:-[a-z0-9][a-z0-9-]*)?$`), "visual-verifier"},
	{regexp.MustCompile(`^triage-\d+$`), "general"},
	{regexp.MustCompile(`^base-conflict-\d+$`), "minor-fix"},
	{regexp.MustCompile(`^designer-\d+$`), "designer"},
	{regexp.MustCompile(`^plan-\d+$`), "planner"},
	{regexp.MustCompile(`^operator-\d+(?:-[a-z0-9][a-z0-9-]*)?$`), "operator-asked"},
}

// dtLoopTimeout bounds check-loop-dispatch, under the 300 s the hook is registered with, so the
// hook gives up and logs what went unrecorded before the harness kills it.
const dtLoopTimeout = 240 * time.Second

func dispatchTracker(env core.Env, payload map[string]any, stdout, stderr io.Writer) {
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
	prompt, typ, session := strOf(in["prompt"]), strOf(in["subagent_type"]), strOf(payload["session_id"])
	if typ == "fork" {
		if strings.Contains(prompt, "skills/flow") || dtTranscriptHasFlowCommand(strOf(payload["transcript_path"])) ||
			dtSession(env, session).change != "" {
			_, _ = io.WriteString(stdout, hookDenyJSON(dtForkReason))
		}
		return
	}
	if lowered := strings.ToLower(prompt); !strings.Contains(lowered, "agent-baseline.md") || !strings.Contains(lowered, "verbatim") {
		_, _ = io.WriteString(stdout, hookDenyJSON(dtPointerReason))
		return
	}
	if m := dtLoopKey.FindStringSubmatch(prompt); m != nil {
		dtLoop(env, payload, in, m[1], stderr)
		return
	}
	if args := dtBegin(env, payload, in); args != nil {
		_, _, _ = hookRun(env, hookBound(env, 10*time.Second), "", "flow", args...)
	}
}

// dtLoop hands a loop dispatch to check-loop-dispatch, logging a failure.
func dtLoop(env core.Env, payload, in map[string]any, key string, stderr io.Writer) {
	repo := env.Getenv("FLOW_GUARD_REPO_ROOT")
	typ := strOf(in["subagent_type"])
	if eff := strOf(in["effort"]); eff != "" && !dtFlowEffort.MatchString(typ) {
		typ += "@" + eff // a type naming no effort carries the call's
	}
	role := ""
	if r := dtRoleLine.FindStringSubmatch(strOf(in["prompt"])); r != nil {
		role = r[1]
	}
	check, args := env.Getenv("LOOP_DISPATCH_CHECK"), []string{repo, key, typ, strOf(in["model"]), role}
	if check == "" {
		check, args = filepath.Join(repo, "scripts", "flow-guard"), append([]string{"check-loop-dispatch"}, args...)
	}
	cwd := strOf(payload["cwd"])
	if st, err := os.Stat(cwd); err != nil || !st.IsDir() {
		cwd = ""
	}
	out, rc, err := hookRun(env, hookBound(env, dtLoopTimeout), cwd, check, args...)
	if err != nil || rc != 0 {
		fmt.Fprintf(stderr, "dispatch-tracker: %s not recorded (check-loop-dispatch exit %d, %v):\n%s\n", key, rc, err, out)
	}
}

// dtBegin is the `flow record dispatch begin` argv for the dispatch, nil when none is owed.
func dtBegin(env core.Env, payload, in map[string]any) []string {
	prompt, typ := strOf(in["prompt"]), strOf(in["subagent_type"])
	roleID := ""
	if m := dtRoleLine.FindStringSubmatch(prompt); m != nil {
		roleID = m[1]
	} else if k := core.KeyLine.FindStringSubmatch(prompt); k != nil && strings.HasPrefix(typ, "flow-") {
		for _, kr := range dtKeyRoles {
			if kr.key.MatchString(k[1]) {
				roleID = kr.role
				break
			}
		}
	}
	if roleID == "" {
		roleID = map[string]string{"Explore": "explorer", "general-purpose": "general", "claude": "general", "": "general"}[typ]
	}
	role := dtRowRole[roleID]
	key := dtKey(prompt, strOf(in["description"]), typ, strOf(payload["tool_use_id"]))
	unkeyed := strings.HasPrefix(key, "agent-") && typ != "Explore" && typ != "Plan" && role != "explorer" && role != "general"
	session, cwd := strOf(payload["session_id"]), strOf(payload["cwd"])
	if role == "" || key == "" || unkeyed || slices.ContainsFunc(dtLoopPrefixes, func(p string) bool { return strings.HasPrefix(key, p) }) ||
		session == "" || cwd == "" {
		return nil
	}
	run := dtSession(env, session)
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
	for _, r := range rows {
		if r["key"] == key && strOf(r["outcome"]) == "" {
			return nil // a row is open under the key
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
	request := run.request
	if m := regexp.MustCompile(`-worktrees/` + regexp.QuoteMeta(run.change) + `-r(\d+)(?:[^A-Za-z0-9_-]|$)`).FindStringSubmatch(prompt); m != nil {
		request = m[1]
	}
	if request != "" {
		args = append(args, "-request", request)
	}
	args = append(args, "-key", key, "-session-token", caller.For(session, strOf(payload["agent_id"])), "-policy-role", roleID)
	if pick := dtReadPick(filepath.Join(main+"-worktrees", run.change, ".superpowers", "sdd", "pair-judge", key+".pick")); pick != "" {
		args = append(args, "-pair-pick", pick)
	}
	return args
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
		slices.ContainsFunc(append(dtLoopPrefixes, "visual-verify"), func(p string) bool { return strings.HasPrefix(key, p) }) {
		return
	}
	run := dtSession(env, session)
	_, dir := dtChangeMain(env, strOf(payload["cwd"]), run.project, prompt)
	if run.change == "" || dir == "" {
		return
	}
	end := []string{"record", "dispatch", "end", "-C", dir, "-change", run.change, "-key", key,
		"-session-token", caller.For(session, meta.Parent), "-outcome", "completed"}
	if m := dtAgentTranscript.FindStringSubmatch(filepath.Base(transcript)); m != nil {
		end = append(end, "-agent-id", m[1]) // lets a resumed agent's later stop move the row's end
	}
	end = append(end, core.LastCommit(final)...)
	_, _, _ = hookRun(env, hookBound(env, 10*time.Second), "", "flow", end...)
}

type dtRun struct{ change, project, request string }

// dtSession is the session's latest open stage run, else its latest, skipping a loop's own
// changes; all "" when the store does not answer.
func dtSession(env core.Env, session string) dtRun {
	if session == "" {
		return dtRun{}
	}
	// ponytail: an open run older than the 50 latest is missed; filter ended_at server-side if that bites.
	q := url.Values{"session_id": {session}, "sort": {"-started_at"}, "limit": {"50"}}
	v, err := core.GetJSON(env, "/api/v1/stage-runs?"+q.Encode(), hookBound(env, 2*time.Second))
	body, _ := v.(map[string]any)
	list, _ := body["stageRuns"].([]any)
	var run map[string]any
	for _, r := range list {
		m, _ := r.(map[string]any)
		if m == nil || err != nil || slices.ContainsFunc(dtLoopPrefixes, func(p string) bool { return strings.HasPrefix(strOf(m["changeName"]), p) }) {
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
	out := dtRun{change: strOf(run["changeName"]), project: strOf(run["projectKey"])}
	if n, ok := run["request"].(json.Number); ok && n.String() != "0" {
		out.request = n.String()
	}
	return out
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

// dtTranscriptHasFlowCommand is whether the session transcript records a typed flow command (a
// user turn with string content) or a Skill call on a flow skill.
func dtTranscriptHasFlowCommand(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	r := bufio.NewReader(f)
	for {
		line, err := r.ReadBytes('\n')
		if bytes.Contains(line, []byte("<command-name>/flow")) || bytes.Contains(line, []byte(`"Skill"`)) {
			var entry struct {
				Type    string `json:"type"`
				Message struct {
					Content json.RawMessage `json:"content"`
				} `json:"message"`
			}
			_ = json.Unmarshal(line, &entry)
			var s string
			if entry.Type == "user" && json.Unmarshal(entry.Message.Content, &s) == nil && dtFlowCommand.MatchString(s) {
				return true
			}
			var blocks []dtBlock
			if entry.Type == "assistant" && json.Unmarshal(entry.Message.Content, &blocks) == nil &&
				slices.ContainsFunc(blocks, func(b dtBlock) bool {
					return b.Type == "tool_use" && b.Name == "Skill" && slices.Contains(dtFlowSkills, b.Input.Skill)
				}) {
				return true
			}
		}
		if err != nil {
			return false
		}
	}
}

// dtBlock is one content block of a transcript's assistant turn.
type dtBlock struct {
	Type  string `json:"type"`
	Name  string `json:"name"`
	Input struct {
		Skill string `json:"skill"`
	} `json:"input"`
}
