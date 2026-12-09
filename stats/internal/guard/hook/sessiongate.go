package hook

import (
	"bufio"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/tweety53/agents/stats/internal/guard/core"
)

// The session gate, run by block-unsafe-commands on the main thread's calls: a session whose
// transcript opens with the `/flow-interactive` command is tracked in the store only once it holds
// a stage run (the `flow.plan` mark, skills/flow-interactive/SKILL.md, Session start) and an open
// request (`flow record request begin`), so until both exist every tool call outside the start
// sequence is denied: without a stage run with interactive-session-missing, without an open request
// of its change with interactive-request-missing (also after a request ended, until the next one
// begins). Always passing: Skill, ToolSearch, AskUserQuestion, the Atlassian MCP tools, the
// coordinator's SendMessage, Monitor, Task* and ListAgents, a Read of ~/.claude, <cwd>/skills or
// <cwd>/.flow/project.md, an edit under /tmp or ~/.claude, and a Bash call free of redirects and
// command substitution whose every command is `flow stage|record|state|interactive|policy|
// self-review|change`, `flow-guard`, `git [-C <dir>] fetch|worktree|push -u|config
// branch.<b>.flowBase`, `mkdir`, `cd` or `printf`. A subagent's call, a session not started by that
// command, a transcript without the command in its first sgLines lines, a session in its explicit
// stop (latest stage run flow.self-review or flow.cleanup), a FINISHED change and a store not
// answering within sgBound (shared by every lookup) all pass.
// ponytail: a word check on each command's first words, not a shell model.
const (
	sgLines = 50
	sgBound = 2 * time.Second
)

var (
	sgSplit    = regexp.MustCompile(`&&|\|\||[;|\n]`)
	sgAssign   = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)
	sgFlowBase = regexp.MustCompile(`^branch\..+\.flowBase$`)
	sgFlowVerb = bucSet("stage", "record", "state", "interactive", "policy", "self-review", "change")
	sgPassTool = bucSet("Skill", "ToolSearch", "AskUserQuestion", "SendMessage", "Monitor",
		"TaskCreate", "TaskUpdate", "TaskList", "TaskGet", "TaskStop", "ListAgents")
	sgStopStage = bucSet("flow.self-review", "flow.cleanup")
)

// checkInteractiveSession is the deny reason for a call made before the session was started or
// outside an open request, "".
func checkInteractiveSession(env core.Env, payload map[string]any, tool string, input map[string]any) string {
	if strOf(payload["agent_id"]) != "" || strOf(payload["session_id"]) == "" ||
		sgStartCall(env, tool, input, strOf(payload["cwd"])) {
		return ""
	}
	if !sgStartedByInteractive(strOf(payload["transcript_path"])) {
		return ""
	}
	deadline := time.Now().Add(sgBound)
	bound := func() time.Duration {
		if hookBound(env, sgBound) == 0 {
			return 0
		}
		return sgRemaining(deadline)
	}
	run, err := dtLatestRun(env, url.Values{"session_id": {strOf(payload["session_id"])}}, bound())
	if err != nil {
		return ""
	}
	if run.change == "" {
		core.Reason(env, "interactive-session-missing")
		return "Session not started (interactive-session-missing): this session was opened with /flow-interactive and has no stage run, " +
			"so no tool call outside the start sequence may happen yet.\n\n" +
			"Start it first, whatever the argument (a question is a request that ends `answered`): the Jira issue, " +
			"`flow stage mark -command '/flow-interactive' -stages flow.plan <name>`, then at once " +
			"`flow record request begin -change <name> -n <n> -title '<one line>'`, " +
			"as skills/flow-interactive/SKILL.md **Session start & resume** says."
	}
	if run.project == "" || sgStopStage[run.stage] {
		return ""
	}
	path := "/" + url.PathEscape(run.project) + "/" + url.PathEscape(run.change)
	v, err := core.GetJSON(env, "/api/v1/changes"+path, bound())
	if m, _ := v.(map[string]any); err == nil && m["state"] == "FINISHED" {
		return ""
	}
	v, err = core.GetJSON(env, "/api/v1/records"+path+"/requests", bound())
	list, ok := v.([]any)
	if err != nil || !ok {
		return ""
	}
	next := 1
	for _, r := range list {
		m, _ := r.(map[string]any)
		if m == nil {
			continue
		}
		if m["endedAt"] == nil {
			return ""
		}
		if n, ok := m["n"].(json.Number); ok {
			if i, err := n.Int64(); err == nil && int(i) >= next {
				next = int(i) + 1
			}
		}
	}
	core.Reason(env, "interactive-request-missing")
	return "No open request (interactive-request-missing): this /flow-interactive session (" + run.change + ") holds no open " +
		"request, so no tool call outside the start sequence may happen yet — every ask is tracked in the store.\n\n" +
		"Record the ask first (a question is a request that ends `answered`):\n\n" +
		"  flow record request begin -change " + run.change + " -n " + strconv.Itoa(next) + " -title '<one line>'"
}

// sgStartCall is whether the call belongs to the session start sequence, request bookkeeping or
// the coordinator's own messaging; cwd is the call's working directory.
func sgStartCall(env core.Env, tool string, input map[string]any, cwd string) bool {
	switch {
	case sgPassTool[tool], strings.HasPrefix(tool, "mcp__claude_ai_Atlassian_MCP__"):
		return true
	case tool == "Read":
		p := strOf(input["file_path"])
		return sgUnder(sgClaudeDir(env), p) || cwd != "" &&
			(sgUnder(filepath.Join(cwd, "skills"), p) || p == filepath.Join(cwd, ".flow", "project.md"))
	case bucEditTools[tool]:
		p := strOf(input["file_path"])
		if p == "" {
			p = strOf(input["notebook_path"])
		}
		return sgExempt(env, p)
	case tool == "Bash":
		cmd := strings.TrimSpace(strOf(input["command"]))
		if cmd == "" || strings.ContainsAny(cmd, "<>`") || strings.Contains(cmd, "$(") {
			return false
		}
		for _, seg := range sgSplit.Split(cmd, -1) {
			if !sgStartCommand(strings.Fields(seg)) {
				return false
			}
		}
		return true
	}
	return false
}

// sgStartCommand is whether the words of one command are a start-sequence command.
func sgStartCommand(w []string) bool {
	for len(w) > 0 && sgAssign.MatchString(w[0]) {
		w = w[1:]
	}
	if len(w) == 0 {
		return true
	}
	switch w[0] {
	case "flow-guard", "mkdir", "cd", "printf":
		return true
	case "flow":
		return len(w) > 1 && sgFlowVerb[w[1]]
	case "git":
		w = w[1:]
		for len(w) > 1 && w[0] == "-C" {
			w = w[2:]
		}
		if len(w) == 0 {
			return false
		}
		switch w[0] {
		case "fetch", "worktree":
			return true
		case "push":
			return slices.Contains(w, "-u")
		case "config":
			return len(w) > 1 && sgFlowBase.MatchString(w[1])
		}
	}
	return false
}

// sgRemaining is what is left of the lookups' shared deadline, at least a millisecond so a spent
// budget fails the next lookup at once instead of leaving it unbounded.
func sgRemaining(deadline time.Time) time.Duration {
	return max(time.Until(deadline), time.Millisecond)
}

// sgClaudeDir is ~/.claude, "" without a HOME.
func sgClaudeDir(env core.Env) string {
	if env.Getenv == nil || env.Getenv("HOME") == "" {
		return ""
	}
	return filepath.Join(env.Getenv("HOME"), ".claude")
}

// sgUnder is whether path is dir or inside it; never for an empty dir or path.
func sgUnder(dir, path string) bool {
	if dir == "" || path == "" {
		return false
	}
	path = filepath.Clean(path)
	return path == dir || strings.HasPrefix(path, strings.TrimRight(dir, "/")+"/")
}

// sgExempt is whether editing path is outside the project: /tmp or ~/.claude.
func sgExempt(env core.Env, path string) bool {
	return sgUnder("/tmp", path) || sgUnder("/private/tmp", path) || sgUnder(sgClaudeDir(env), path)
}

// sgStartedByInteractive is whether the first sgLines lines of the transcript hold the
// `/flow-interactive` command.
func sgStartedByInteractive(path string) bool {
	if path == "" {
		return false
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for i := 0; i < sgLines && sc.Scan(); i++ {
		if strings.Contains(sc.Text(), "command-name>/flow-interactive<") {
			return true
		}
	}
	return false
}
