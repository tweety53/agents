package hook

import (
	"bufio"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/tweety53/agents/stats/internal/guard/core"
)

// The session gate, run by block-unsafe-commands on the main thread's calls: a session whose
// transcript opens with the `/flow-interactive` command and holds no stage run in the store has
// not started its session (skills/flow-interactive/SKILL.md, Session start), so its file edits
// (Edit / Write / MultiEdit / NotebookEdit, but for /tmp and ~/.claude) and its
// Bash `git commit` / `git push` are denied with the start sequence (interactive-session-missing).
// A subagent's call, a session not started by that command, a transcript without the command in
// its first sgLines lines and an unreadable store all pass. ponytail: a word check on the git verb,
// not a shell model.
const sgLines = 200

var sgGitWrite = regexp.MustCompile(`(^|[;&|\n(]|\s)git(\s+-\S+(\s+\S+)?)*\s+(commit|push)\b`)

// checkInteractiveSession is the deny reason for a call made before the session was started, "".
func checkInteractiveSession(env core.Env, payload map[string]any, tool string, input map[string]any) string {
	if strOf(payload["agent_id"]) != "" || strOf(payload["session_id"]) == "" {
		return ""
	}
	switch {
	case bucEditTools[tool]:
		p := strOf(input["file_path"])
		if p == "" {
			p = strOf(input["notebook_path"])
		}
		if sgExempt(env, p) {
			return ""
		}
	case tool == "Bash":
		if !sgGitWrite.MatchString(strOf(input["command"])) {
			return ""
		}
	default:
		return ""
	}
	if !sgStartedByInteractive(strOf(payload["transcript_path"])) {
		return ""
	}
	q := url.Values{"session_id": {strOf(payload["session_id"])}, "limit": {"1"}}
	v, err := core.GetJSON(env, "/api/v1/stage-runs?"+q.Encode(), hookBound(env, 2*time.Second))
	body, _ := v.(map[string]any)
	list, ok := body["stageRuns"].([]any)
	if err != nil || !ok || len(list) > 0 {
		return ""
	}
	return "Session not started (interactive-session-missing): this session was opened with /flow-interactive and has no stage run, " +
		"so no edit or commit may happen yet.\n\n" +
		"Start it first, whatever the argument (a question is a request that ends `answered`): the Jira issue, the route and " +
		"handoff checks, `git fetch`, the session worktree and `flow stage mark -command '/flow-interactive' -stages flow.plan <name>`, " +
		"as skills/flow-interactive/SKILL.md **Session start & resume** says; then record the ask with `flow record request begin`."
}

// sgExempt is whether editing path is outside the project: /tmp or ~/.claude.
func sgExempt(env core.Env, path string) bool {
	if path == "" {
		return false
	}
	dirs := []string{"/tmp", "/private/tmp"}
	if env.Getenv != nil {
		if home := env.Getenv("HOME"); home != "" {
			dirs = append(dirs, filepath.Join(home, ".claude"))
		}
	}
	for _, d := range dirs {
		if d != "" && (path == d || strings.HasPrefix(path, strings.TrimRight(d, "/")+"/")) {
			return true
		}
	}
	return false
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
