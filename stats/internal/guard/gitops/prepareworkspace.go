package gitops

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/tweety53/agents/stats/internal/guard/core"
)

// The contract below moved here from the header of the deleted
// scripts/prepare-workspace.sh shim (KAN-1058).
//
// flow-guard prepare-workspace — validate a worktree's `## workspace isolation`
// declaration and export the workspace variables it derives.
//
// Usage: flow-guard prepare-workspace <worktree>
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
// branch: every apply worktree is created on `spectre/<name>`, per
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
// and the registry in skills/flow-contracts/artifacts-registry.md names `/flow`,
// by probing, as what claims it "when it exports the workspace's variables".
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
// `flow/<name>` (or legacy `spectre/<name>`), or a parallel executor's `<name>-r<n>` or a /flow task worktree's `<name>-t<id>` whole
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
	// worktree is created on `spectre/<name>` per skills/flow/implement.md, a
	// parallel executor's on `<name>-r<n>` and a task worktree's on `<name>-t<id>`, its name whole. The id is derived from the change name
	// and nothing else, per **The workspace id**
	// (skills/flow-contracts/workspace.md).
	branch, _ := Exec(env.Dir, nil, io.Discard, "-C", worktree, "symbolic-ref", "--quiet", "--short", "HEAD")
	branch = strings.TrimRight(branch, "\n")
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
			fmt.Fprintf(stderr, "prepare-workspace: `%s` (cache index) is claimed by probing the project's own cache, not derived from the workspace id — per the registry in skills/flow-contracts/artifacts-registry.md, `/flow` claims it, by probing, when it exports the workspace's variables. This script does not carry a client for the project's cache, so this row is reported rather than exported; claim it against the real service before anything reads `%s`.\n", r.Variable, r.Variable)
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
		cmd := exec.Command("bash", "-c", expanded)
		cmd.Dir = abs
		cmd.Env = append(core.ChildEnv(env), exported...)
		cmd.Stdout = stderr
		cmd.Stderr = stderr
		if err := cmd.Run(); err != nil {
			fmt.Fprintf(stderr, "prepare-workspace: create command failed (%s): %v\n", expanded, err)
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
