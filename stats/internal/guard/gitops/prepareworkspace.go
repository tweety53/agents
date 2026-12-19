package gitops

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"unicode"
	"unicode/utf8"

	"github.com/tweety53/agents/stats/internal/guard/core"
)

// The contract below moved here from the header of the deleted
// scripts/prepare-workspace.sh shim (KAN-1058).
//
// flow-guard prepare-workspace — validate a worktree's `## workspace isolation`
// declaration and export the workspace variables it derives.
//
// Usage: flow-guard prepare-workspace [--create] <worktree>
//
// With --create, after the create command succeeds, the guard also renders
// the design frames the worktree's change plan and tasks cite (AfterCreate;
// `design repo`, `mockups` and `regression checkout` declared, a plan or
// tasks file present; else nothing). The render's output goes to stderr, a
// render failure is that guard's non-zero exit (1 frames missing, 2 refused),
// and the KEY=value lines are already printed by then.
//
// This is exactly what `/flow`'s implement phase used to do by hand, in prose:
// validate the worktree's isolation table in-process first — fail loudly
// and stop if it fails — then derive and export the workspace variables the
// project's `## workspace isolation` section declares, resolved against the
// workspace id. Every rule this script applies is stated once, and canonical,
// elsewhere: the id derivation and what it derives under **The workspace id**
// and **What the id derives** (skills/flow-contracts/workspace.md),
// and the `## workspace isolation` row shapes — the four `In a workspace`
// forms, the `<id>`, `<id_underscored>` and `<value:VARIABLE>` tokens — under
// **Project configuration — workspace isolation** (skills/flow-contracts/project-configuration-isolation.md).
// This script re-derives none of that reasoning; it applies the rule.
//
// Prints `WORKSPACE_ID=<id>` first -- the id a caller substitutes into the
// command table's `<id>`/`<id_underscored>` -- then one `KEY=value` line per
// exported variable, one per declared row that carries a value (see the
// cache-index exception below), so a caller reads exactly what was exported
// without re-deriving anything itself.
//
// THE WORKSPACE ID NEEDS THE CHANGE NAME, AND THIS SCRIPT TAKES ONLY A
// WORKTREE. The id is derived from the change name and from nothing else, per
// **The workspace id**, so this script reads the name from the worktree's own
// branch: every apply worktree is created on `flow/<name>`, per
// skills/flow/implement.md, and that branch is the one place the name is
// already recorded where a script can read it without being handed it
// separately. A parallel executor's `<name>-r<n>` branch is its name whole, as
// it needs a workspace of its own. A
// worktree on none of these — detached HEAD, or checked out on something else —
// cannot be resolved, and this script refuses rather than guessing at a name.
//
// THE CACHE INDEX IS THE ONE ROW THIS SCRIPT DOES NOT EXPORT. Per **The cache
// index** (skills/flow-contracts/workspace.md), a `cache index`
// row is claimed by probing the project's own cache, not derived from the id —
// and `/flow` claims it, by probing, when it exports the workspace's variables.
// Probing means holding a client for whatever cache technology the project
// actually runs, which is exactly the kind of project-specific knowledge a
// script shipped into every project alike cannot carry. So a declared
// `cache index` row is reported by name on stderr — never silently dropped —
// and exports nothing; claiming it stays the operator's or the agent's own
// step, done against the real service, same as it was before this script
// existed.
//
// Exit 0 when the section is absent (no-op: nothing exported, nothing
// printed) or when isolation resolved and exported cleanly. When the
// validation fails, the exit code is its own — 1 (a dropped row) or 2 (it
// could not answer at all) — and its stdout is relayed verbatim before
// exiting. Exit 2 additionally covers a worktree this script cannot derive a
// change name from.
//
// A project declaring no `## workspace isolation` section is the ordinary
// case for a repository with no runnable application, and is never reported
// as a misconfiguration, per **The empty id**
// (skills/flow-contracts/workspace.md).
//
// Ported to Go (KAN-873): the body's reasoning for every step is in
// stats/internal/guard/gitops/prepareworkspace.go, beside the code.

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

// pwHeading is the bash's `grep -qiE '^##[[:space:]]+workspace
// isolation[[:space:]]*$'`, matched against the ASCII-lowered line.
var pwHeading = regexp.MustCompile(`^##[ \t\n\v\f\r]+workspace isolation[ \t\n\v\f\r]*$`)

// pwRow is one resource row of the `## workspace isolation` table, as the
// guard's `#ROW` line reported it, plus the value this guard derives for it.
type pwRow struct{ Res, Variable, Def, cell, value string }

// prepareWorkspace is `flow-guard prepare-workspace`. Its contract —
// arguments, the KEY=value lines, the cache-index exception and the exit
// codes — is the script's header; the reasoning behind each step is here.
func prepareWorkspace(args []string, env core.Env, stdout, stderr io.Writer) int {
	rc := prepareWorkspaceBase(args, env, stdout, stderr)
	if rc == 0 && AfterCreate != nil && len(args) == 2 && args[0] == "--create" {
		return AfterCreate(env, args[1], stderr)
	}
	return rc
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

	// Validate first, in-process, and before resolving a single row. Its
	// stdout is captured so a violation report can be relayed after this
	// guard's own exit code is decided; its stderr passes through. The rows
	// come from the validator's own walk of the resource table, so
	// `.flow/project.md` is parsed once.
	var guardOut strings.Builder
	var rows []pwRow
	if rc := checkWorkspaceIsolation([]string{worktree}, env, &guardOut, stderr, &rows); rc != 0 {
		if out := strings.TrimRight(guardOut.String(), "\n"); out != "" {
			fmt.Fprintf(stdout, "%s\n", out)
		}
		core.Reason(env, "isolation-refused")
		return rc
	}

	// No `.flow/project.md`, or one declaring no `## workspace isolation`
	// section, is a no-op: nothing exported, nothing printed. The guard above
	// already confirmed this file — if present — is well formed — so the only
	// question left here is whether the section exists at all, exactly
	// mirroring the guard's own no-op case for a project with no such
	// section. An unreadable file reads as no section, as the bash's
	// `grep -q` failing did.
	cfg, err := os.ReadFile(filepath.Join(abs, ".flow", "project.md"))
	if err != nil {
		return 0
	}
	found := false
	for _, l := range strings.Split(string(cfg), "\n") {
		if pwHeading.MatchString(core.ASCIILower(l)) {
			found = true
			break
		}
	}
	if !found {
		return 0
	}

	// The change name, read from the worktree's own branch. Every apply
	// worktree is created on `flow/<name>` per skills/flow/implement.md, a
	// parallel executor's on `<name>-r<n>` and a task worktree's on `<name>-t<id>`, its name whole. The id is derived from the change name
	// and nothing else, per **The workspace id**
	// (skills/flow-contracts/workspace.md).
	branch, _ := core.Trimmed(core.Git(env, 0)("-C", worktree, "symbolic-ref", "--quiet", "--short", "HEAD"))
	name, ok := ChangeName(branch)
	if !ok {
		got := branch
		if got == "" {
			got = "detached HEAD"
		}
		fmt.Fprintf(stderr, "prepare-workspace: %s is not on a flow/<name>, <name>-r<n> or <name>-t<id> branch (got '%s') — cannot derive a workspace id without the change name\n", worktree, got)
		core.Reason(env, "not-on-a-flow-name")
		return 2
	}

	// The workspace id — prefix and digest joined by '-' — derived exactly
	// as **The workspace id** (skills/flow-contracts/workspace.md)
	// states: WorkspaceID, locale-independent by construction.
	id := WorkspaceID(name)
	idUnderscored := strings.ReplaceAll(id, "-", "_")
	digest, _ := strconv.ParseUint(id[len(id)-4:], 16, 64)
	offset := int64(digest%400+1) * 10

	// A row with no variable is skipped; the `create` command row is one.
	createCmd := ""
	for _, r := range rows {
		if r.Res == "create" {
			createCmd = r.cell
		}
	}
	kept := rows[:0]
	for _, r := range rows {
		if r.Variable != "" {
			kept = append(kept, r)
		}
	}
	rows = kept

	// substituteID — <id> and <id_underscored>, the two tokens every
	// `database`, `bucket` and `url` cell may carry, per **What the id
	// derives** (skills/flow-contracts/workspace.md). The two
	// tokens never overlap as literal substrings, so the order they are
	// replaced in does not matter.
	substituteID := func(cell string) string {
		cell = strings.ReplaceAll(cell, "<id_underscored>", idUnderscored)
		return strings.ReplaceAll(cell, "<id>", id)
	}

	// Pass 1 — every row a `url` row may reference: `database`, `bucket`,
	// `port`. `cache index` is resolved in this same pass in the sense that
	// it is recognised and reported; it never receives a value, and no `url`
	// row may reference it (the guard already refuses one that tries).
	for i := range rows {
		r := &rows[i]
		switch r.Res {
		case "database", "bucket":
			r.value = substituteID(r.cell)
		case "port":
			// Parsed base 10. The bash had to force `10#` because its
			// arithmetic reads a leading-zero literal as octal — a declared
			// default of `0070` would silently become the wrong port (`0070 +
			// 20` is `76`, not `90`), and `0080` is not even valid octal. The
			// guard's own `Default` rule for a `port` row is only "a bare
			// integer" (`^[0-9]+$`), which admits a leading zero, so this
			// guard — not the table's author — is the one place that has to
			// fix the base.
			n, err := strconv.ParseInt(r.Def, 10, 64)
			if err != nil {
				fmt.Fprintf(stderr, "prepare-workspace: `%s` (port) default %q is not a base-10 integer\n", r.Variable, r.Def)
				core.Reason(env, "port-default-not-integer")
				return 1
			}
			r.value = strconv.FormatInt(n+offset, 10)
		case "cache index":
			fmt.Fprintf(stderr, "prepare-workspace: `%s` (cache index) is claimed by probing the project's own cache, not derived from the workspace id — `/flow` claims it, by probing, when it exports the workspace's variables. This script does not carry a client for the project's cache, so this row is reported rather than exported; claim it against the real service before anything reads `%s`.\n", r.Variable, r.Variable)
		}
	}

	// Pass 2 — `url` rows, which may reference the values pass 1 just
	// resolved.
	for i := range rows {
		if rows[i].Res != "url" {
			continue
		}
		v, err := pwResolveValueRefs(substituteID(rows[i].cell), rows)
		if err != nil {
			fmt.Fprintf(stderr, "prepare-workspace: %v\n", err)
			core.Reason(env, "value-ref-unresolved")
			return 2
		}
		rows[i].value = v
	}

	// Print, in declaration order — the same order the project wrote the
	// table in, so a KEY=value line's position in the section is the same
	// position it prints in, after the id. The bash also exported each one, into a process
	// that exited straight after; the printed lines were always the whole of
	// what a caller received.
	fmt.Fprintf(stdout, "WORKSPACE_ID=%s\n", id)
	exported := []string{"WORKSPACE_ID=" + id}
	for _, r := range rows {
		if r.Res == "cache index" {
			continue
		}
		kv := r.Variable + "=" + r.value
		exported = append(exported, kv)
		fmt.Fprintln(stdout, kv)
	}
	if runCreate && createCmd != "" {
		expanded := substituteID(createCmd)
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

// pwResolveValueRefs resolves every `<value:VARIABLE>` reference in a `url`
// cell against the already-computed value of the row named VARIABLE. The
// guard has already confirmed every reference names a `database`, `bucket`
// or `port` row in this same table, so this is resolution, not
// re-validation — but it is checked again here rather than trusted blindly,
// because a resolution bug that only ever checked the NAME would be silent
// rather than loud: `database`, `bucket` and `port` rows are the only ones
// pass 1 gives a value before this runs, so a reference resolving to any
// other kind — a `url` row (forbidden per the **In a workspace**
// column, skills/flow-contracts/project-configuration-isolation.md
// — a `url` row may never reference another `url` row, so a table read
// cleanly by definition never produces one) or a `cache index` row (never
// given a value at all, per **The cache index**) — would still find the
// VARIABLE by name and substitute whatever value it currently holds: the
// empty string every row starts with. That is a wrong value printed with no
// error at all, so the kind is checked here too, and a reference this guard
// cannot resolve stops the run rather than printing an empty substitution.
func pwResolveValueRefs(cell string, rows []pwRow) (string, error) {
	for {
		start := strings.Index(cell, "<value:")
		if start < 0 || !strings.Contains(cell[start+len("<value:"):], ">") {
			return cell, nil
		}
		rest := cell[start+len("<value:"):]
		name := rest[:strings.Index(rest, ">")]
		token := "<value:" + name + ">"
		val := ""
		for _, r := range rows {
			if r.Variable != name {
				continue
			}
			switch r.Res {
			case "database", "bucket", "port":
			default:
				return "", fmt.Errorf("<value:%s> resolves to `%s`, a `%s` row — a reference may only name a `database`, `bucket` or `port` row, per the **In a workspace** column (skills/flow-contracts/project-configuration-isolation.md) — refusing rather than substituting an empty or stale value", name, r.Variable, r.Res)
			}
			val = r.value
			break
		}
		// A reference naming no row leaves val empty: the guard already
		// refuses one, so that empty substitution is unreachable on a
		// validated file — kept anyway rather than looping forever on a token
		// that never resolves.
		cell = strings.Replace(cell, token, val, 1)
	}
}

// The contract below moved here from the header of the deleted
// scripts/check-workspace-isolation.sh shim (KAN-1058).
//
// the in-process workspace-isolation check (prepare-workspace) — validate a project's `## workspace isolation`
// declaration against the contract that defines it.
//
// Usage: the in-process workspace-isolation check (prepare-workspace) [<project root> ...]
//
// With no arguments it checks FLOW_GUARD_REPO_ROOT, the checkout flow-guard was built from. Each argument
// is a PROJECT ROOT — the directory holding `.flow/project.md` — never the
// configuration file itself, because that is the path every caller already has.
//
// WHO RUNS IT, AND WHY THAT IS TWO CALLERS RATHER THAN ONE. `/flow`'s implement
// phase runs it against each apply worktree before it resolves or exports a
// single row — skills/flow/implement.md — and that is the call that reaches
// every project flow is installed into, because the read happens in the
// project rather than here. This repository ALSO lists it in its own `## lint`,
// which is a self-check on this repository's own `## workspace isolation`
// section and nothing more: a green lint run says nothing about any other
// project. Reading the lint entry as the enforcement was exactly the shape of
// false pass every branch below is written against, one level up.
//
// Prints one violation line per finding, then ONE verdict line per project:
//   ISOLATION-OK:      <path> — <what was checked>
//   ISOLATION-INVALID: <path> — <n> violation(s)
//
// Exit 0 when every project checked is well formed, 1 when any violation was
// found, 2 when it cannot answer at all — a project root that is not a
// directory, a `.flow/project.md` that is not a regular file (a directory, a
// fifo, a dangling symlink) or cannot be read, or a scan of it that failed
// rather than found nothing. The violations
// are on stdout and the refusals on stderr, so a caller reading stdout is
// reading findings and never an excuse for their absence.
//
// NEVER FAIL OPEN — the rule every branch below is written to. A project that
// declares no section passes SILENTLY, and that is the overwhelmingly common
// case, so every OTHER way of ending up with nothing to check has to be told
// apart from it: an unreadable configuration refuses, a duplicated heading is a
// violation, a table whose header this guard does not recognise is a violation,
// and a row whose column count does not match its header is a violation. Reading
// "declares nothing" out of any of those would report every malformed project
// valid, which is the failure this guard exists to prevent.
//
// A COMMAND'S FAILURE IS NEVER READ AS ITS NEGATIVE ANSWER, which is the same
// invariant one level down. `-r` is true of a directory and `grep -q` then fails
// with the same exit status it uses for "no match", so a `.flow/project.md`
// that is a directory once answered "declares no section" and exited 0. Every
// test below therefore says which question it is answering: the file type is
// tested before its readability, and each `grep` exit status is read as three
// outcomes — matched, did not match, could not look — rather than as two.
//
// WHAT IS CANONICAL, AND WHAT THIS FILE IS. Every rule enforced here is stated
// by **Project configuration — workspace isolation** (`skills/flow-contracts/project-configuration-isolation.md`), which wins on
// any disagreement — under its "How a `## workspace isolation` section is
// written" paragraph and the two bullets that follow "An isolation row resolves
// under the same rules this file applies to everything else it consumes". This
// file restates none of the reasoning behind a rule; it cites the paragraph and
// enforces the rule. Which rules are mechanical and which remain the agent's to
// apply is recorded in that same file, under "Which of these rules a script
// checks, and which are left to the agent", so the contract does not imply that
// all of them are checked.
//
// THE PARAGRAPH NAMES ABOVE ARE PROSE, NOT CITATIONS, AND THAT IS DELIBERATE.
// flow-guard check-references resolves a bold token against the REAL HEADINGS of the
// file it names, and project-configuration.md is structured almost entirely as
// bold lead-in paragraphs rather than headings. A bold token naming one of those
// would be a stale reference the moment anything checked it. The paragraph names
// here are unbolded for that reason, and the only bold tokens are ones that
// resolve to a heading of that file. No COUNT of its headings is written here:
// one was — "exactly one, its title" — and it went stale the first time a
// heading was added to that file.
//
// THE INPUT IS ATTACKER-INFLUENCED. `.flow/project.md` is tracked in the
// repository and editable in any pull request. NOTHING read here is executed:
// this guard never runs a project's `create`, `remove` or `orphans` command,
// never resolves a path out of the file, and never interpolates a cell into a
// shell. The whole of the parsing happens inside one function (ValidateIsolation in
// stats/internal/guard/gitops/prepareworkspace.go) whose only input is the file's
// text — which is also why its cell splitter is a character walk rather than a
// field split.
//
// THE PARSER'S HAZARDS: a `|` inside a cell, written `\|`, must not split the
// row; a row may omit its trailing `|`; a file may arrive with CRLF line
// endings; and a row may be indented (IsolationParse.splitCells). The heading rule,
// the token shape and the display escaping are shared Go values (CleanupHeading,
// ccUnknownToken in stats/internal/guard/gitops/worktree.go, Sanitize in
// stats/internal/guard/core/text.go).
//
// A FENCED EXAMPLE INSIDE THE SECTION IS PARSED AS A REAL TABLE, and that is a
// known limitation rather than an oversight. This guard carries no fence
// tracker, so a project that
// writes a specimen table inside the section will have it validated. The failure
// direction is the safe one — a specimen is reported rather than silently
// skipped — and the remedy is to put the example outside the section, where
// nothing reads it.
//
// Ported to Go (KAN-842): the body's reasoning for every step is in
// stats/internal/guard/gitops/prepareworkspace.go, beside the code.

const (
	wiResourceHeader = "resource|variable|default|in a workspace"
	wiCommandHeader  = "command|runs"
)

var (
	IsolationVariable = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	wiInteger         = regexp.MustCompile(`^[0-9]+$`)
	wiBracket         = regexp.MustCompile(`<[^<>]*>`)
	wiValueRef        = regexp.MustCompile(`^value:[A-Za-z_][A-Za-z0-9_]*$`)
	wiDelim           = regexp.MustCompile(`^:?-+:?$`)
)

// checkWorkspaceIsolation is `the in-process workspace-isolation check (prepare-workspace)`: the comment above carries the contract.
//
// Divergences from the bash, each on input the bash read by accident of its
// tools rather than by its contract:
//   - Under a UTF-8 locale macOS awk aborts ("towc: multibyte conversion
//     failure") on a line that is not valid UTF-8, so the bash refused the
//     whole file as "the validator did not run to completion"; this port
//     reads such bytes as bytes.
//   - The heading rule is CleanupHeading over ASCII-lowercased text. The bash's
//     grep and awk also took U+00A0 for the space in a heading under a UTF-8
//     locale, so a `#<U+00A0>other` line also ended the section there and
//     does not here.
//   - awk -v processed backslash escapes in the configuration's path before
//     quoting it in a violation line; the path is quoted here as given.
func checkWorkspaceIsolation(args []string, env core.Env, stdout, stderr io.Writer, rows *[]pwRow) int {
	refuse := func(id, msg string) int {
		core.Reason(env, id)
		fmt.Fprintln(stderr, "check-workspace-isolation: "+msg)
		return 2
	}
	// rows, when non-nil, receives each validated resource row of a project
	// that reached its verdict — prepare-workspace derives the workspace
	// variables from the same parse rather than opening `.flow/project.md` again.
	printRows := rows != nil

	// With no argument the root is FLOW_GUARD_REPO_ROOT, the checkout
	// root flow-guard was built from, as setup.sh's `pwd` spelled it (logical, symlinks kept). Every other caller passes an
	// explicit project root and never reads it (F11).
	if len(args) == 0 {
		root := env.Getenv("FLOW_GUARD_REPO_ROOT")
		if root == "" {
			return refuse("repo-root-unset", "FLOW_GUARD_REPO_ROOT is unset — run flow-guard prepare-workspace, which sets it")
		}
		args = []string{root}
	}

	utf8Locale := core.UTF8Locale(env)
	total := 0
	for _, root := range args {
		if !core.IsDir(WorkspaceAbs(env, root)) {
			return refuse("not-a-directory", root+" is not a directory — cannot tell whether it declares a workspace isolation section")
		}
		cfg := root + "/.flow/project.md"
		path := WorkspaceAbs(env, cfg)

		// THE ABSENT CASE IS AN LSTAT, not a test that follows symlinks. A
		// `.flow/project.md` pointing at a path that does not exist would
		// otherwise read as a project that declares nothing — a link anyone
		// able to edit the repository can create, resolving to the one
		// verdict this guard must never give away. The file is optional: a
		// project with no `.flow/project.md` is a supported, ordinary case.
		if _, err := os.Lstat(path); err != nil {
			fmt.Fprintf(stdout, "ISOLATION-OK: %s — no .flow/project.md, so nothing is declared\n", root)
			continue
		}
		// A REGULAR FILE, TESTED BEFORE READABILITY, because readability
		// ANSWERS ABOUT A DIRECTORY TOO: the bash's `grep` then failed with
		// "Is a directory" while its exit status was indistinguishable from
		// "no match", so `ln -s somedir .flow/project.md` produced
		// ISOLATION-OK and exit 0. IsFile follows symlinks, so a configuration
		// that IS a symlink to a real file is still read; what it excludes is
		// a directory, a fifo (which a read would block on forever), a device
		// and a dangling link.
		if !core.IsFile(path) {
			return refuse("not-a-regular-file", cfg+" is not a regular file — cannot validate what it declares")
		}
		// A file that exists but cannot be read is NOT "declares no
		// isolation". Reading absence out of a path that was never readable
		// is the false pass this guard exists to prevent.
		if syscall.Access(path, 4) != nil {
			return refuse("exists-but-is-not-readable", cfg+" exists but is not readable — cannot validate what it declares")
		}
		// A COMMAND'S FAILURE IS NEVER READ AS ITS NEGATIVE ANSWER. The bash
		// read each grep's status as three outcomes — matched, did not match,
		// could not look; a read that fails here is the third, and refuses
		// with the message the bash gave it.
		body, err := os.ReadFile(path)
		if err != nil {
			return refuse("grep-failed", "grep exited 2 while looking for the '## workspace isolation' heading in "+cfg+" — that is a failure to look rather than an absence, so nothing was validated")
		}
		// grep and awk alike ended a line at its first NUL.
		recs := core.Lines(body)
		for i := range recs {
			recs[i], _, _ = strings.Cut(recs[i], "\x00")
		}

		// The heading rule, written once (CleanupHeading) and used by the presence
		// test, the duplicate count and the extraction alike. Two spellings of
		// it would be two answers to "is this project isolated?", and the
		// extraction's would win silently.
		count := 0
		for _, l := range recs {
			if CleanupHeading.MatchString(core.ASCIILower(l)) {
				count++
			}
		}
		if count == 0 {
			fmt.Fprintf(stdout, "ISOLATION-OK: %s — declares no `## workspace isolation` section\n", cfg)
			continue
		}
		// TWO DECLARATIONS ARE NOT A DECLARATION. The file is hand-written, so
		// a heading duplicated by a bad merge or a copied block is a realistic
		// mistake, and the two sections can name two different commands
		// against two different services. The declaration is not well formed:
		// an ambiguous one never is. The count is reported because
		// "you have two" is what the operator has to fix. Neither section is
		// validated: validating both would report each row twice, and
		// validating the first would be this guard picking the winner the
		// contract declines to pick.
		if count > 1 {
			fmt.Fprintf(stdout, "%s:0: the file declares %d `## workspace isolation` sections — a second declaration is an ambiguous declaration rather than a merge, so neither was validated and neither of their commands would be run\n", cfg, count)
			total++
			fmt.Fprintf(stdout, "ISOLATION-INVALID: %s — 1 violation(s) in the `## workspace isolation` section\n", cfg)
			continue
		}

		// The whole of the validation. ValidateIsolation returns one violation line
		// per finding plus the row counts; the verdict is decided here, per
		// project, so a caller passing several project roots gets one verdict
		// per project. The bash ran its validator as an awk program and
		// refused when that printed no `#SUMMARY` sentinel (no awk on the
		// machine, a syntax error, a signal); this validator is in-process
		// code with no such way to stop short.
		p := ValidateIsolation(cfg, recs, IsolationSpace(utf8Locale), utf8Locale, printRows)
		if len(p.Viol) > 0 {
			// Sanitized at the ONE point they reach stdout, rather than at each
			// of the twenty places a cell is interpolated into a message: a
			// chokepoint covers the next message somebody adds. The count is
			// taken from the unsanitized text because the escaping never adds
			// or removes a line.
			findings := strings.Join(p.Viol, "\n")
			fmt.Fprint(stdout, core.Sanitize(findings+"\n"))
			n := strings.Count(findings, "\n") + 1
			total += n
			fmt.Fprintf(stdout, "ISOLATION-INVALID: %s — %d violation(s) in the `## workspace isolation` section\n", cfg, n)
		} else {
			fmt.Fprintf(stdout, "ISOLATION-OK: %s — %d resource row(s) and %d command row(s) validated\n", cfg, p.nres, p.ncmd)
		}
		if rows != nil {
			*rows = append(*rows, p.Rows...)
		}
	}
	if total != 0 {
		core.Reason(env, "isolation-findings")
		return 1
	}
	return 0
}

var (
	ccUnknownToken = regexp.MustCompile(`<[A-Za-z0-9_:.-]+>`)
	CleanupHeading = regexp.MustCompile(`^##[ \t\n\v\f\r]+workspace isolation[ \t\n\v\f\r]*$`)
	ccAnyHeading   = regexp.MustCompile(`^#+[ \t\n\v\f\r]`)
)

type wiRef struct {
	name, row, tok string
	line           int
}

// IsolationParse is the state of one validation: the port of the bash's awk
// program, whose only input was the file's text. THE INPUT IS
// ATTACKER-INFLUENCED — `.flow/project.md` is tracked in the repository and
// editable in any pull request — and NOTHING read here is executed: this
// guard never runs a project's `create`, `remove` or `orphans` command,
// never resolves a path out of the file, and never interpolates a cell into a
// shell.
type IsolationParse struct {
	cfg        string
	space      func(rune) bool // awk's [[:space:]] under the caller's locale
	utf8       bool
	printRows  bool
	Viol       []string
	Rows       []pwRow
	nres, ncmd int
	ntable     int
	resSeen    map[string]int
	varKind    map[string]string
	varLine    map[string]int
	cmdSeen    map[string]int
	refs       []wiRef
}

func ValidateIsolation(cfg string, recs []string, space func(rune) bool, utf8Locale, printRows bool) *IsolationParse {
	p := &IsolationParse{cfg: cfg, space: space, utf8: utf8Locale, printRows: printRows,
		resSeen: map[string]int{}, varKind: map[string]string{}, varLine: map[string]int{}, cmdSeen: map[string]int{}}
	inSec, isoLine := false, 0
	var blk []string
	var blkNo []int
	flush := func() {
		if blk != nil {
			p.flushBlock(blk, blkNo)
			blk, blkNo = nil, nil
		}
	}
	for i, line := range recs {
		// A heading of any level ends the section: a project configuration
		// is a human-written Markdown file of sections, not a nested document.
		if ccAnyHeading.MatchString(line) {
			flush()
			inSec = CleanupHeading.MatchString(core.ASCIILower(line))
			if inSec {
				isoLine = i + 1
			}
			continue
		}
		if !inSec {
			continue
		}
		// One contiguous run of table rows is one block.
		if strings.HasPrefix(strings.TrimLeftFunc(strings.ReplaceAll(line, "\r", ""), p.space), "|") {
			blk, blkNo = append(blk, line), append(blkNo, i+1)
			continue
		}
		flush()
	}
	flush()
	p.resolveRefs()
	// A HEADING WITH NO TABLE UNDER IT DECLARED NOTHING. That is how a
	// mistyped header actually presents — the tables are there and neither
	// was recognised — and it is also what a section holding only prose is.
	// Passing it would report a project isolated that declared nothing, which
	// is the one answer that must be reserved for a project carrying no
	// heading at all.
	if p.ntable == 0 && len(p.Viol) == 0 {
		p.violation(isoLine, "the `## workspace isolation` section carries neither the resource table nor the command table — a heading with nothing under it declares nothing, and a project that is not isolated says so by carrying no heading")
	}
	return p
}

func (p *IsolationParse) violation(line int, msg string) {
	p.Viol = append(p.Viol, fmt.Sprintf("%s:%d: %s", p.cfg, line, msg))
}

// splitCells is the cell splitter: a character walk, not a field split,
// because a realistic cell contains a `|` written `\|`, and a split on `|`
// would cut the row there and leave a shorter row that still looks well
// formed. A row may omit its trailing `|`, a file may arrive with CRLF line
// endings, and a row may be indented. The walk is over bytes, as awk's
// length and substr counted them.
func (p *IsolationParse) splitCells(line string) []string {
	line = strings.TrimFunc(strings.ReplaceAll(line, "\r", ""), p.space)
	if !strings.HasPrefix(line, "|") {
		return nil
	}
	line = line[1:]
	var cells []string
	var cur strings.Builder
	for i := 0; i < len(line); i++ {
		ch := line[i]
		if ch == '\\' && i < len(line)-1 {
			if nxt := line[i+1]; nxt == '|' || nxt == '\\' {
				cur.WriteByte(nxt)
				i++
				continue
			}
			cur.WriteByte(ch)
			continue
		}
		if ch == '|' {
			cells = append(cells, cur.String())
			cur.Reset()
			continue
		}
		cur.WriteByte(ch)
	}
	cells = append(cells, cur.String())
	// A trailing `|` leaves one empty trailing field; a row that omits it
	// leaves a real one. Dropping only the empty one accepts both shapes.
	if len(cells) > 1 && cur.Len() == 0 {
		cells = cells[:len(cells)-1]
	}
	return cells
}

// trim is the cell as the contract reads it: without its surrounding
// whitespace and without the backticks a project writes around a literal.
func (p *IsolationParse) trim(c string) string {
	return strings.TrimFunc(c, func(r rune) bool { return r == '`' || p.space(r) })
}

// fold is a header cell (or a Resource word, or a verb), folded for
// comparison: lowercased, with internal runs of whitespace collapsed, so
// `In  a workspace` and `In a workspace` are one heading and `In a
// workspace` and `Workspace` are two. awk's tolower folded every letter
// under a UTF-8 locale and ASCII alone otherwise.
func (p *IsolationParse) fold(c string) string {
	c = p.trim(c)
	var b strings.Builder
	inSpace := false
	for i := 0; i < len(c); {
		r, n := utf8.DecodeRuneInString(c[i:])
		switch {
		case r == utf8.RuneError && n <= 1:
			b.WriteByte(c[i])
			inSpace = false
		case p.space(r):
			if !inSpace {
				b.WriteByte(' ')
			}
			inSpace = true
		default:
			if p.utf8 || r < utf8.RuneSelf {
				r = unicode.ToLower(r)
			}
			b.WriteRune(r)
			inSpace = false
		}
		i += n
	}
	return b.String()
}

func (p *IsolationParse) header(cells []string) string {
	folded := make([]string, len(cells))
	for i, c := range cells {
		folded[i] = p.fold(c)
	}
	return strings.Join(folded, "|")
}

// isDelimiter is a markdown delimiter row (`|----|----|`), which carries no
// data.
func (p *IsolationParse) isDelimiter(cells []string) bool {
	for _, c := range cells {
		if !wiDelim.MatchString(p.trim(c)) {
			return false
		}
	}
	return len(cells) > 0
}

// flushBlock reads one contiguous run of table rows. Its first row is the
// header, and the header is what says which of the two tables this is.
func (p *IsolationParse) flushBlock(blk []string, blkNo []int) {
	hdr := p.header(p.splitCells(blk[0]))
	kind, want := "", 0
	switch hdr {
	case wiResourceHeader:
		kind, want = "resource", 4
	case wiCommandHeader:
		kind, want = "command", 2
	}
	// A HEADER THIS GUARD DOES NOT RECOGNISE IS A VIOLATION, never a table
	// it skips. Skipping is the fail-open this guard exists to prevent: a
	// reordered header leaves every cell present and every one meaning
	// something else, and a section whose only table was skipped would
	// declare nothing and pass. The two column lists are stated in the
	// message because what the author has to see is the order they were
	// meant to be in.
	if kind == "" {
		p.violation(blkNo[0], "a table under `## workspace isolation` whose header is `"+hdr+"` — the section holds one resource table (`Resource | Variable | Default | In a workspace`, in that order) and one command table (`Command | Runs`), and nothing else in it is read")
		return
	}
	p.ntable++
	for i := 1; i < len(blk); i++ {
		cells := p.splitCells(blk[i])
		if p.isDelimiter(cells) {
			continue
		}
		// A SECOND HEADER INSIDE ONE BLOCK IS TWO TABLES THAT MERGED.
		// Markdown separates tables with a blank line, and two written back
		// to back are one contiguous run of rows to the scanner — so this
		// parser read the FIRST header and would go on to evaluate the second
		// table rows against the first table columns. It did exactly that
		// before this branch existed: a resource table with a command table
		// under it emitted four "cell count mismatch" violations, one per
		// command row, and named nothing that would lead the author to the
		// missing blank line.
		//
		// The block is ABANDONED here rather than split into two. Splitting
		// would be this guard repairing input the contract says to report,
		// and every row below this line belongs to a table whose header this
		// parser never started reading.
		if other := p.header(cells); other == wiResourceHeader || other == wiCommandHeader {
			p.violation(blkNo[i], "a second table header (`"+other+"`) begins here, inside the table that started at line "+strconv.Itoa(blkNo[0])+" — two tables written with no blank line or prose between them are one block to this parser, so it read only the first header and stopped here rather than reading the rows below against the wrong columns; separate the two tables with a blank line")
			return
		}
		// A ROW THAT DOES NOT LINE UP WITH ITS HEADER CANNOT BE READ AGAINST
		// IT. Reading a short row would report the wrong rule broken — a row
		// missing its `Default` presents as a row whose `In a workspace` cell
		// is empty, and the operator would be sent to fill in a cell that is
		// missing rather than blank.
		if len(cells) != want {
			p.violation(blkNo[i], fmt.Sprintf("a %s row with %d cell(s) where its header has %d (expected %d) — the row does not line up with its header, so it is dropped rather than read against the wrong columns", kind, len(cells), want, want))
			continue
		}
		if kind == "resource" {
			p.nres++
			p.resourceRow(blkNo[i], cells)
		} else {
			p.ncmd++
			p.commandRow(blkNo[i], cells)
		}
	}
}

// resolveRefs resolves every `<value:...>` reference once the whole table has
// been read. Resolving as each row was read would make a reference legal or
// illegal according to the order the author happened to write the rows in,
// and one level of reference resolves in a single pass precisely so there is
// no resolution order to declare rows in. These findings are therefore
// reported AFTER the row findings rather than in line order; each line names
// its own file and line number.
func (p *IsolationParse) resolveRefs() {
	for _, r := range p.refs {
		kind, ok := p.varKind[r.name]
		switch {
		case !ok:
			p.violation(r.line, "row `"+r.row+"`: "+r.tok+" names no row in this table — a reference names the row whose Variable column holds that name, so the row is dropped")
		case kind == "url":
			p.violation(r.line, "row `"+r.row+"`: "+r.tok+" names the `url` row at line "+strconv.Itoa(p.varLine[r.name])+", and a reference may name a `database`, `bucket` or `port` row and never another `url` row — the row is dropped")
		case kind == "cache index":
			p.violation(r.line, "row `"+r.row+"`: "+r.tok+" names the `cache index` row at line "+strconv.Itoa(p.varLine[r.name])+", whose value is claimed at run time rather than derived from the id and so cannot be referenced — the row is dropped")
		}
	}
}

// spacedTokens reports a near miss of a token. A TOKEN WITH A SPACE IN IT IS
// INVISIBLE TO ccUnknownToken, AND THAT IS THE LIKELIEST TYPO AT THIS
// KEYBOARD: `<value: API_PORT>` matches the token shape nowhere, so every rule
// keyed on tokens passes and the cell is read as literal text — a row reported
// valid whose value would reach a run with the brackets still in it.
//
// THE SHAPE CANNOT SIMPLY BE WIDENED TO ADMIT WHITESPACE: `cmd < in.txt >
// out.txt` is an ordinary redirection whose bracketed run holds only token
// characters and a space, and a guard that cried wolf on real commands would
// be worked around rather than fixed. SO THE TEST IS "IS THIS A NEAR MISS OF
// A TOKEN THIS CONTRACT DEFINES": the vocabulary is closed and tiny, so a
// bracketed run whose whitespace-squeezed content IS one of those names was
// meant to be that token. `< in.txt >` squeezes to `in.txt` and is left
// alone. WHAT IT DELIBERATELY DOES NOT CATCH is a bracketed run that is
// neither — `<my thing>` is read as literal text.
func (p *IsolationParse) spacedTokens(line int, who, cell, ctx string) {
	for _, run := range wiBracket.FindAllString(cell, -1) {
		body := run[1 : len(run)-1]
		if !strings.ContainsFunc(body, p.space) {
			continue
		}
		body = strings.Map(func(r rune) rune {
			if p.space(r) {
				return -1
			}
			return r
		}, body)
		if body == "id" || body == "id_underscored" || body == "offset" || wiValueRef.MatchString(body) {
			p.violation(line, ctx+" `"+who+"`: `"+run+"` carries whitespace inside its brackets, so it is not the token `<"+body+">` and nothing substitutes it — a bracketed run with a space in it is read as literal text, and the row is dropped")
		}
	}
}

// resourceRow checks one row of the resource table.
func (p *IsolationParse) resourceRow(line int, cells []string) {
	// Emitted BEFORE any of the checks below run, and for every row already
	// known to line up with the resource header. A row this function goes on
	// to reject is still recorded: prepare-workspace never reads it, because a
	// rejected row means this guard exits non-zero and prepare-workspace exits
	// on that before it looks at the rows.
	if p.printRows {
		p.Rows = append(p.Rows, pwRow{Res: p.trim(cells[0]), Variable: p.trim(cells[1]), Def: p.trim(cells[2]), cell: p.trim(cells[3])})
	}
	// The row named the way the operator has to find it: by the variable it
	// carries, as the contract asks.
	who := p.trim(cells[1])
	if who == "" {
		who = "(no Variable cell)"
	}

	// The `Resource` word, folded for case and internal whitespace and for
	// nothing else: `cache index` is two words whose space is part of the
	// word, so a fold that REMOVED whitespace would accept `cacheindex`.
	res := p.fold(cells[0])
	if res != "database" && res != "bucket" && res != "cache index" && res != "port" && res != "url" {
		p.violation(line, "row `"+who+"`: Resource `"+p.trim(cells[0])+"` is not one of `database`, `bucket`, `cache index`, `port` or `url` — the vocabulary is closed, so the row is dropped and nothing removes it")
		return
	}

	// The `Variable`, which a run EXPORTS. The ranges are written out
	// because a character class is exactly the construct that starts meaning
	// something else in another locale.
	v := p.trim(cells[1])
	if v == "" {
		p.violation(line, "resource row: the Variable cell is empty — a row with no variable carries nothing, so the row is dropped")
		return
	}
	if !IsolationVariable.MatchString(v) {
		p.violation(line, "row `"+who+"`: Variable `"+v+"` is not a legal environment-variable name (`[A-Za-z_][A-Za-z0-9_]*`) — a run exports these, so the row is dropped")
		return
	}

	// `port` and `url` repeat by design; the other three name one thing
	// each, and a second `database` row is two databases one workspace id
	// cannot name.
	if res == "database" || res == "bucket" || res == "cache index" {
		if first, ok := p.resSeen[res]; ok {
			p.violation(line, "row `"+who+"`: a second `"+res+"` row, the first being at line "+strconv.Itoa(first)+" — `database`, `bucket` and `cache index` each appear at most once, so the row is dropped")
		} else {
			p.resSeen[res] = line
		}
	}

	// The variable index a `<value:...>` reference resolves against. A
	// reference names THE row whose Variable column holds that name —
	// singular — so two rows holding one name resolve to no single row.
	if first, ok := p.varLine[v]; ok {
		p.violation(line, "row `"+who+"`: a second resource row holds the Variable `"+v+"`, the first being at line "+strconv.Itoa(first)+" — a `<value:"+v+">` reference names one row and cannot name two, and a run would export one value over the other")
	} else {
		p.varKind[v], p.varLine[v] = res, line
	}

	// The bare-integer `Default` binds `port` and `cache index` and no other
	// resource: a `database` default is a connection string and a `url`
	// default is a URL. A signed default is not a port number.
	if def := p.trim(cells[2]); (res == "port" || res == "cache index") && !wiInteger.MatchString(def) {
		p.violation(line, "row `"+who+"`: Default `"+def+"` is not a bare integer, which a `"+res+"` row requires — the workspace value is arithmetic on this number, so the row is dropped")
		return
	}

	// The `In a workspace` cell, whose form the ROW Resource selects. The
	// check is on the FORM and not only on the tokens, which is what catches
	// the cell that carries none: a `port` row whose cell reads `9090` names
	// no token at all.
	ws := p.trim(cells[3])
	switch res {
	case "port":
		if ws != "+<offset>" {
			p.violation(line, "row `"+who+"`: the In a workspace cell is `"+ws+"`, and a `port` row writes the literal `+<offset>` with nothing before or after it — the row is dropped")
		}
		return
	case "cache index":
		if ws != "probed" {
			p.violation(line, "row `"+who+"`: the In a workspace cell is `"+ws+"`, and a `cache index` row writes the literal `probed` alone, because the index is claimed at run time rather than derived — the row is dropped")
		}
		return
	}

	// `database`, `bucket` and `url` all write the value out in full, so
	// what separates them is which tokens they may carry: `<value:...>` is
	// legal in a `url` cell and nowhere else, because a `database` or
	// `bucket` cell is what the removal commands target.
	if ws == "" {
		p.violation(line, "row `"+who+"`: the In a workspace cell is empty, and a `"+res+"` row writes its value out in full — the row is dropped")
		return
	}
	p.spacedTokens(line, who, cells[3], "row")
	for _, tok := range ccUnknownToken.FindAllString(cells[3], -1) {
		if tok == "<id>" || tok == "<id_underscored>" {
			continue
		}
		if strings.HasPrefix(tok, "<value:") {
			if res != "url" {
				p.violation(line, "row `"+who+"`: the In a workspace cell names "+tok+", and `<value:...>` is legal in a `url` cell and nowhere else — the row is dropped")
				continue
			}
			p.refs = append(p.refs, wiRef{name: tok[len("<value:") : len(tok)-1], row: who, tok: tok, line: line})
			continue
		}
		urlToken := ""
		if res == "url" {
			urlToken = ", `<value:VARIABLE>`"
		}
		p.violation(line, "row `"+who+"`: the In a workspace cell names "+tok+", which is not a token this contract substitutes (`<id>`, `<id_underscored>`"+urlToken+") — the row is dropped")
	}
}

// commandRow checks one row of the command table. A command row is
// EXECUTED, at the same trust level as the `## run`, `## test` and `## lint`
// commands, which carry no containment rule either — so the one thing
// checked in its text is its tokens. No path is isolated inside a command
// and none is looked for: a parser that is wrong about one shell command
// reports the wrong thing about all of them.
func (p *IsolationParse) commandRow(line int, cells []string) {
	verb := p.fold(cells[0])
	if verb != "create" && verb != "remove" && verb != "orphans" {
		p.violation(line, "command row `"+p.trim(cells[0])+"`: the command table has three verbs — `create`, `remove` and `orphans` — and nothing calls anything else, so the row is dropped and never runs")
		return
	}
	if first, ok := p.cmdSeen[verb]; ok {
		p.violation(line, "command row `"+verb+"`: a second `"+verb+"` row, the first being at line "+strconv.Itoa(first)+" — two commands under one verb resolve to whichever is read first, so the row is dropped")
		return
	}
	p.cmdSeen[verb] = line
	if p.trim(cells[1]) == "" {
		p.violation(line, "command row `"+verb+"`: the Runs cell is empty — a verb declared with no command is a step that would run as the empty string, so the row is dropped")
		return
	}
	// `<id>` and `<id_underscored>` are substituted and nothing else is.
	// `<value:...>` is deliberately among the things that are not: a command
	// needing a derived value reads the exported variable.
	p.spacedTokens(line, verb, cells[1], "command row")
	for _, tok := range ccUnknownToken.FindAllString(cells[1], -1) {
		if tok != "<id>" && tok != "<id_underscored>" {
			p.violation(line, "command row `"+verb+"`: the command names "+tok+", and only `<id>` and `<id_underscored>` are substituted in a command — the pipeline would hand the shell a literal nobody intended, so the row is dropped")
		}
	}
	if verb == "create" {
		p.Rows = append(p.Rows, pwRow{Res: verb, cell: p.trim(cells[1])})
	}
}

// IsolationSpace is awk's and sed's [[:space:]]: the ASCII whitespace but newline,
// plus U+00A0 under a UTF-8 locale (measured on macOS; U+0085, U+2000–U+200A
// and U+3000 are not matched).
func IsolationSpace(utf8 bool) func(rune) bool {
	return func(r rune) bool { return strings.ContainsRune(core.Space, r) || (utf8 && r == ' ') }
}
