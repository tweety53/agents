package hook

import (
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/tweety53/agents/stats/internal/guard/core"
)

// The interactive start gate, run by block-unsafe-commands on every Bash call: the session-start
// mark `flow stage mark -command '/flow-interactive' -stages flow.plan <name>` for a name the store
// does not hold yet (a new session; a resume always passes) is denied
//   - when the name does not start with a project Jira key (`<key>-<n>-`, keys from .flow/project.md
//     `## jira`) and the mark carries no `-no-jira` (interactive-jira-missing);
//   - while the project holds an open interactive session between requests (the board's
//     "Waiting for the next request": not FINISHED, no open stage, no request in progress) and the
//     mark carries no `-new-session '<reason>'` (interactive-session-idle).
// Both flags are recorded in flowd as the mark's end reason (cmd/flow runStageMark). An unreadable
// store passes. ponytail: a word scan of the command, not a shell model.

var isJiraName = regexp.MustCompile(`^([a-z][a-z0-9]*)-[0-9]+-`)

// isMarkValueFlags are the `flow stage mark` flags that take a value.
var isMarkValueFlags = bucSet("addr", "timeout", "C", "harness", "session", "session-token",
	"command", "stages", "change", "jira-key", "new-session")

type isMark struct {
	command, stages, dir, name, newSession string
	noJira                                 bool
}

// checkInteractiveStart is the deny reason for a new session's start mark, "".
func checkInteractiveStart(env core.Env, command, cwd string) string {
	for _, m := range isMarks(command) {
		if m.command != "/flow-interactive" || !strings.Contains(","+m.stages+",", ",flow.plan,") || m.name == "" ||
			strings.ContainsAny(m.name, "$`") {
			// No name, or one only the shell resolves: not looked up, so passed (a resume must never be denied).
			continue
		}
		dir := m.dir
		if dir == "" {
			dir = cwd
		} else if !filepath.IsAbs(dir) {
			dir = filepath.Join(cwd, dir)
		}
		main := isMainCheckout(env, dir)
		if main == "" {
			continue
		}
		bound := hookBound(env, 2*time.Second)
		if !isNewName(env, main, m.name, bound) {
			continue
		}
		if !m.noJira {
			if keys := isJiraKeys(main); len(keys) > 0 && !isKeyed(m.name, keys) {
				return "New session refused (interactive-jira-missing): `" + m.name + "` does not start with a Jira key of this project (" +
					strings.Join(keys, ", ") + "; `<lowercased-key>-<n>-<slug>`).\n\n" +
					"Name the session after its Jira issue (the key in the args, else the latest In Progress `Interactive session` issue, " +
					"else create `Interactive session <YYYY-MM-DD>` and move it to In Progress), or, when the operator said no Jira or " +
					"Jira failed, re-run the mark with `-no-jira` and an `interactive-<YYYYMMDD-HHMM>` name."
			}
		}
		if m.newSession == "" {
			if idle := isIdleSession(env, main, bound); idle != "" {
				return "New session refused (interactive-session-idle): this project's interactive session `" + idle +
					"` is open and waiting for the next request.\n\n" +
					"Resume it (`flow stage mark -command '/flow-interactive' -stages flow.plan " + idle + "`, then **Resume**), or, " +
					"only when the operator chose a separate session, re-run the mark with `-new-session '<operator's reason>'`."
			}
		}
	}
	return ""
}

// isMarks is every `flow stage mark` in command with its flags parsed.
func isMarks(command string) []isMark {
	words, err := bucSplit(strings.ReplaceAll(command, "\\\n", " "))
	if err != nil {
		words = strings.Fields(command)
	}
	var out []isMark
	for i := 0; i+2 < len(words); i++ {
		if filepath.Base(words[i]) != "flow" || words[i+1] != "stage" || words[i+2] != "mark" {
			continue
		}
		var m isMark
		for j := i + 3; j < len(words); j++ {
			w := words[j]
			if strings.Trim(w, "();<>|&") == "" {
				break
			}
			if !strings.HasPrefix(w, "-") || w == "-" {
				m.name = w
				continue
			}
			name, val, hasVal := strings.Cut(strings.TrimLeft(w, "-"), "=")
			if !hasVal && isMarkValueFlags[name] && j+1 < len(words) {
				j++
				val = words[j]
			}
			switch name {
			case "command":
				m.command = val
			case "stages":
				m.stages = val
			case "C":
				m.dir = val
			case "change":
				m.name = val
			case "new-session":
				m.newSession = strings.TrimSpace(val)
			case "no-jira":
				m.noJira = !hasVal || val == "true"
			}
		}
		out = append(out, m)
	}
	return out
}

// isMainCheckout is the main checkout of the repository holding dir, "" outside one.
func isMainCheckout(env core.Env, dir string) string {
	out, rc, err := hookRun(env, hookBound(env, 5*time.Second), "", "git", "-C", dir, "rev-parse", "--path-format=absolute", "--git-common-dir")
	common := strings.TrimSpace(string(out))
	if err != nil || rc != 0 || common == "" {
		return ""
	}
	return filepath.Dir(common)
}

// isNewName is whether the store answers that it holds no change name under main's project.
func isNewName(env core.Env, main, name string, bound time.Duration) bool {
	_, err := core.GetJSON(env, "/api/v1/changes/"+url.PathEscape(core.ProjectKey(main))+"/"+url.PathEscape(name), bound)
	return err != nil && strings.Contains(err.Error(), "HTTP 404")
}

// isJiraKeys is main's Jira project keys, lowercased.
func isJiraKeys(main string) []string {
	var keys []string
	for _, k := range strings.FieldsFunc(core.ProjectSection(filepath.Join(main, ".flow", "project.md"), "jira"), func(r rune) bool {
		return r == ',' || r == ' ' || r == '\n' || r == '\t'
	}) {
		keys = append(keys, strings.ToLower(k))
	}
	return keys
}

func isKeyed(name string, keys []string) bool {
	m := isJiraName.FindStringSubmatch(name)
	if m == nil {
		return false
	}
	for _, k := range keys {
		if m[1] == k {
			return true
		}
	}
	return false
}

// isIdleSession is the name of main's project's open interactive session waiting for its next
// request, "" for none or an unreadable store.
func isIdleSession(env core.Env, main string, bound time.Duration) string {
	now := time.Now().UTC()
	q := url.Values{"project": {core.ProjectKey(main)}, "from": {now.AddDate(-1, 0, 0).Format(time.RFC3339)},
		"to": {now.Add(time.Hour).Format(time.RFC3339)}}
	v, err := core.GetJSON(env, "/api/v1/stats/state-board?"+q.Encode(), bound)
	body, _ := v.(map[string]any)
	rows, _ := body["rows"].([]any)
	if err != nil {
		return ""
	}
	for _, r := range rows {
		row, _ := r.(map[string]any)
		if strOf(row["command"]) != "/flow-interactive" || strOf(row["state"]) == "FINISHED" || strOf(row["currentStage"]) != "" {
			continue
		}
		busy := false
		tasks, _ := row["tasks"].([]any)
		for _, t := range tasks {
			task, _ := t.(map[string]any)
			busy = busy || strOf(task["state"]) == "in progress"
		}
		if !busy {
			return strOf(row["name"])
		}
	}
	return ""
}
