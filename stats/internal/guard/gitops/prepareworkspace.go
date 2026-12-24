package gitops

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"github.com/tweety53/agents/stats/internal/guard/core"
)

// flow-guard prepare-workspace — validate the `workspace_isolation` settings of
// a worktree's .flow/project.yaml and export the workspace variables they
// derive.
//
// Usage: flow-guard prepare-workspace [--create] <worktree>
//
// Prints `WORKSPACE_ID=<id>` first -- the id a caller substitutes into the
// commands' `<id>`/`<id_underscored>` -- then one `KEY=value` line per declared
// resource, in declaration order. A `cache index` resource is claimed by probing
// the project's own cache, so it is only named on stderr and exports nothing.
//
// The id comes from the change name alone (WorkspaceID), read from the
// worktree's branch: `flow/<name>`, `<name>-r<n>` or `<name>-t<id>`. A `port` is
// its default plus an offset from the id's suffix; `<id>`, `<id_underscored>`
// and `<value:VARIABLE>` are substituted into the others.
//
// With --create, the create command then runs, and after it succeeds the design
// frames the change's plan and tasks cite are rendered (AfterCreate), output on
// stderr, the KEY=value lines already printed. A render failure is that guard's
// exit (1 frames missing, 2 refused).
//
// Exit 0: the section is absent (nothing printed) or exported cleanly. Exit 1:
// the section breaks a rule (every breach on stdout, then one ISOLATION-INVALID
// line), or the create command fails. Exit 2: usage, not a directory, the
// settings unreadable, invalid or outdated, or the worktree names no change.

func init() { core.Registry["prepare-workspace"] = prepareWorkspace }

// ChangeName is the change a worktree's branch names: the <name> of
// `flow/<name>` , or a parallel executor's `<name>-r<n>` or a /flow task worktree's `<name>-t<id>` whole
// (its own workspace id, so `create` and `remove` name the same one);
// ok false on any other branch, a detached HEAD's "" included.
func ChangeName(branch string) (name string, ok bool) {
	if name, ok = core.TrimChangeBranch(branch); ok {
		return name, true
	}
	return branch, pwExecutorBranch.MatchString(branch)
}

// pwExecutorBranch is a parallel executor's `<name>-r<n>` or a task worktree's `<name>-t<id>` branch.
var pwExecutorBranch = regexp.MustCompile(`^[^/]+-[rt][0-9]+$`)

// prepareWorkspace is `flow-guard prepare-workspace`.
func prepareWorkspace(args []string, env core.Env, stdout, stderr io.Writer) int {
	rc := prepareWorkspaceBase(args, env, stdout, stderr)
	if rc == 0 && AfterCreate != nil && len(args) == 2 && args[0] == "--create" {
		return AfterCreate(env, args[1], stderr)
	}
	return rc
}

// isolationSettings is root's settings in the working tree, nil when they
// declare no `workspace_isolation`.
func isolationSettings(env core.Env, root string) (*core.Project, error) {
	p, err := core.LoadProject(env, root)
	if errors.Is(err, core.ErrProjectNotConfigured) {
		return nil, nil
	}
	if err != nil || p.WorkspaceIsolation == nil {
		return nil, err
	}
	return p, nil
}

// WorkspaceRefusal is why no project command may run in worktree: its settings
// cannot be read, or they declare `workspace_isolation` and WORKSPACE_ID is not
// the id of the worktree's own change branch, so a command could reach another
// workspace's or the default database. "" when commands may run.
func WorkspaceRefusal(env core.Env, worktree string) string {
	p, err := isolationSettings(env, worktree)
	if err != nil {
		return core.Sanitize(err.Error())
	}
	if p == nil {
		return ""
	}
	branch, _ := core.GitOut(env, "-C", worktree, "symbolic-ref", "--quiet", "--short", "HEAD")
	name, ok := ChangeName(strings.TrimSpace(branch))
	if !ok {
		return fmt.Sprintf("%s is on no change branch, so it has no workspace of its own; run this in the change's worktree", worktree)
	}
	if want, got := WorkspaceID(name), env.Getenv("WORKSPACE_ID"); got != want {
		return fmt.Sprintf("WORKSPACE_ID is %q, but the workspace of %s is %q; export what `flow-guard prepare-workspace %s` prints, then re-run", got, worktree, want, worktree)
	}
	return ""
}

// AfterCreate runs after a successful `prepare-workspace --create <worktree>`
// and returns the guard's exit code. The visual package sets it to render the
// change's design frames (it imports this package, so it cannot be called
// directly).
var AfterCreate func(env core.Env, worktree string, stderr io.Writer) int

func prepareWorkspaceBase(args []string, env core.Env, stdout, stderr io.Writer) int {
	runCreate := false
	if len(args) > 0 && args[0] == "--create" {
		runCreate = true
		args = args[1:]
	}
	if len(args) != 1 {
		fmt.Fprint(stderr, "Usage: flow-guard prepare-workspace [--create] <worktree>\n")
		core.Reason(env, "usage")
		return 2
	}
	worktree := args[0]
	abs := worktree
	if !filepath.IsAbs(abs) {
		abs = filepath.Join(env.Dir, abs)
	}
	// `[ -d "" ]` is false: an empty argument is never the cwd.
	if st, err := os.Stat(abs); worktree == "" || err != nil || !st.IsDir() {
		fmt.Fprintf(stderr, "prepare-workspace: %s is not a directory\n", worktree)
		core.Reason(env, "not-a-directory")
		return 2
	}

	p, err := isolationSettings(env, worktree)
	if err != nil {
		fmt.Fprintf(stderr, "prepare-workspace: %s\n", core.Sanitize(err.Error()))
		core.Reason(env, "project-settings-refused")
		return 2
	}
	if p == nil {
		return 0
	}
	if found := isolationViolations(p); len(found) > 0 {
		cfg := worktree + "/.flow/project.yaml"
		for _, v := range found {
			fmt.Fprintln(stdout, core.Sanitize(fmt.Sprintf("%s:%d: %s", cfg, v.line, v.msg)))
		}
		fmt.Fprintln(stdout, core.Sanitize(fmt.Sprintf("ISOLATION-INVALID: %s — %d violation(s) in `workspace_isolation`", cfg, len(found))))
		core.Reason(env, "isolation-findings")
		return 1
	}
	resources := p.WorkspaceIsolation.Resources

	branch, _ := core.Trimmed(core.Git(env, 0)("-C", worktree, "symbolic-ref", "--quiet", "--short", "HEAD"))
	name, ok := ChangeName(branch)
	if !ok {
		got := branch
		if got == "" {
			got = "detached HEAD"
		}
		fmt.Fprintf(stderr, "prepare-workspace: %s is not on a flow/<name>, <name>-r<n> or <name>-t<id> branch (got '%s') — cannot derive a workspace id without the change name; check out the change's branch in that worktree and re-run\n", worktree, got)
		core.Reason(env, "not-on-a-flow-name")
		return 2
	}

	// The id is locale-independent by construction.
	id := WorkspaceID(name)
	idUnderscored := strings.ReplaceAll(id, "-", "_")
	digest, _ := strconv.ParseUint(id[len(id)-4:], 16, 64)
	offset := int64(digest%400+1) * 10

	// First the values a `url` may reference, which the validation has
	// confirmed: `database`, `bucket` and `port`.
	ids := []string{"<id>", id, "<id_underscored>", idUnderscored}
	substituteID := strings.NewReplacer(ids...).Replace
	values := map[string]string{}
	refs := ids
	for _, r := range resources {
		switch r.Kind {
		case "database", "bucket":
			values[r.Variable] = substituteID(r.Workspace)
		case "port":
			// Base 10 whatever the leading zeros: `0070` is 70, not octal.
			n, _ := strconv.ParseInt(r.Default, 10, 64)
			values[r.Variable] = strconv.FormatInt(n+offset, 10)
		case "cache index":
			fmt.Fprintf(stderr, "prepare-workspace: `%s` (cache index) is not derived from the workspace id, so it is not exported — claim a free index by probing the project's own cache before anything reads `%s`.\n", r.Variable, r.Variable)
			continue
		default:
			continue
		}
		refs = append(refs, "<value:"+r.Variable+">", values[r.Variable])
	}
	resolveURL := strings.NewReplacer(refs...).Replace

	// Print in declaration order, after the id.
	exported := []string{"WORKSPACE_ID=" + id}
	for _, r := range resources {
		switch r.Kind {
		case "cache index":
			continue
		case "url":
			values[r.Variable] = resolveURL(r.Workspace)
		}
		exported = append(exported, r.Variable+"="+values[r.Variable])
	}
	for _, kv := range exported {
		fmt.Fprintln(stdout, kv)
	}
	if create := strings.TrimSpace(string(p.WorkspaceIsolation.Create)); runCreate && create != "" {
		expanded := substituteID(create)
		r := core.Stream(env, core.Call{Name: "bash", Args: []string{"-c", expanded}, Dir: abs,
			Env: append(core.ChildEnv(env), exported...)}, stderr, stderr)
		if r.Code != 0 || r.Err != nil {
			fmt.Fprintf(stderr, "prepare-workspace: create command failed (%s): %s\n", expanded, lastErr(r))
			core.Reason(env, "create-failed")
			return 1
		}
	}
	return 0
}

var (
	isolationVariable = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	isolationToken    = regexp.MustCompile(`<[A-Za-z0-9_:.-]+>`)
	isolationBracket  = regexp.MustCompile(`<[^<>]*>`)
	isolationKnown    = regexp.MustCompile(`^<(id|id_underscored|offset|value:[A-Za-z_][A-Za-z0-9_]*)>$`)
)

type isolationViolation struct {
	line int
	msg  string
}

// isolationViolations is every rule p's `workspace_isolation` breaks, in file
// order. Nothing it reads is executed. A message is one line, whatever it
// quotes; the caller sanitizes its other control characters.
func isolationViolations(p *core.Project) []isolationViolation {
	var found []isolationViolation
	add := func(line int, format string, args ...any) {
		// A quoted line break would forge an output line of the guard.
		msg := strings.ReplaceAll(fmt.Sprintf(format, args...), "\n", " ")
		found = append(found, isolationViolation{line, msg})
	}
	w := p.WorkspaceIsolation

	// A reference may name a resource declared after it.
	kinds := map[string]string{}
	for _, r := range w.Resources {
		if _, ok := kinds[r.Variable]; !ok {
			kinds[r.Variable] = r.Kind
		}
	}
	// tokens checks the tokens of text, which belongs to who. refs is whether
	// text may hold `<value:X>`.
	tokens := func(line int, who, text string, refs bool) {
		// A token with a space in it is read as literal text. Only a near miss
		// of a known token is refused: `cmd < in.txt > out.txt` is ordinary.
		for _, run := range isolationBracket.FindAllString(text, -1) {
			if tok := strings.Join(strings.Fields(run), ""); tok != run && isolationKnown.MatchString(tok) {
				add(line, "%s: `%s` has whitespace inside its brackets — write `%s`", who, run, tok)
			}
		}
		for _, tok := range isolationToken.FindAllString(text, -1) {
			if tok == "<id>" || tok == "<id_underscored>" {
				continue
			}
			name, isRef := strings.CutPrefix(strings.TrimSuffix(tok, ">"), "<value:")
			switch {
			case !isRef:
				add(line, "%s: unknown token `%s`", who, tok)
			case !refs:
				add(line, "%s: `%s` is allowed only in a `url` resource", who, tok)
			default:
				switch kinds[name] {
				case "database", "bucket", "port":
				default:
					add(line, "%s: `%s` must name a `database`, `bucket` or `port` resource", who, tok)
				}
			}
		}
	}

	kindLine, variableLine := map[string]int{}, map[string]int{}
	for i, r := range w.Resources {
		line := p.Node("workspace_isolation.resources").Content[i].Line
		who := "resource `" + r.Variable + "`"

		if !isolationVariable.MatchString(r.Variable) {
			add(line, "%s: variable must match `%s`", who, isolationVariable)
		} else if first, ok := variableLine[r.Variable]; ok {
			add(line, "%s: variable already declared at line %d", who, first)
		} else {
			variableLine[r.Variable] = line
		}

		switch r.Kind {
		case "database", "bucket", "cache index":
			if first, ok := kindLine[r.Kind]; ok {
				add(line, "%s: a second `%s`, the first is at line %d", who, r.Kind, first)
			} else {
				kindLine[r.Kind] = line
			}
		case "port", "url":
		default:
			add(line, "%s: kind `%s` is not `database`, `bucket`, `cache index`, `port` or `url`", who, r.Kind)
			continue
		}

		if r.Kind == "port" || r.Kind == "cache index" {
			// ParseUint takes digits alone, without a sign.
			if _, err := strconv.ParseUint(r.Default, 10, 32); err != nil {
				add(line, "%s: default `%s` is not an integer", who, r.Default)
			}
			want := "+<offset>"
			if r.Kind == "cache index" {
				want = "probed"
			}
			if r.Workspace != want {
				add(line, "%s: workspace is `%s`, a `%s` takes exactly `%s`", who, r.Workspace, r.Kind, want)
			}
			continue
		}
		if strings.TrimSpace(r.Workspace) == "" {
			add(line, "%s: workspace is empty", who)
		}
		// A line break would print, and so export, a second variable.
		if strings.ContainsFunc(r.Workspace, unicode.IsControl) {
			add(line, "%s: workspace `%s` holds a control character", who, r.Workspace)
		}
		tokens(line, who, r.Workspace, r.Kind == "url")
	}

	commands := 0
	for _, c := range []struct {
		key string
		cmd core.Command
	}{{"create", w.Create}, {"remove", w.Remove}, {"orphans", w.Orphans}} {
		n := p.Node("workspace_isolation." + c.key)
		if n == nil {
			continue
		}
		commands++
		who := "command `" + c.key + "`"
		// An empty command would read as one that is not declared.
		if strings.TrimSpace(string(c.cmd)) == "" {
			add(n.Line, "%s is empty", who)
		}
		tokens(n.Line, who, string(c.cmd), false)
	}
	if len(w.Resources) == 0 && commands == 0 {
		add(p.Node("workspace_isolation").Line, "`workspace_isolation` declares neither resources nor commands")
	}
	return found
}
