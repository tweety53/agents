package visual

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/tweety53/agents/stats/internal/guard/core"
)

// flow-guard run-visual — run the `visual_verification.verify` command (the
// `verify` row) of a change's canonical worktree and print its `## Report` lines.
//
// Usage: flow-guard run-visual [-full] -change <name> -base <branch> <canonical-worktree> [<worktree>...]
//
// <worktree> is each other worktree of the change. Only the ones passed are
// looked at. The workspace refusal is run-verify-list's, for
// <canonical-worktree>.
//
// THE TRIGGER. The row runs when it is declared, `<canonical-worktree>/.flow/
// changes/<name>/decision.json` does not record `visual.verify` `skipped`, and the diff of
// one of the worktrees from its merge base with `origin/<branch>` touches a
// canonical `ui_paths` glob, the paths of a worktree other than the canonical
// one taken as `<its repository name>/<path>`. A worktree whose diff cannot be
// answered (no merge base, git failing) runs the row as well. A row that does
// not run prints `- visual verify — not run: …`.
//
// THE SELECTION. The `specs` row runs first, its stdout filling the `verify`
// row's `<specs>`. The first other worktree that touches `ui_paths`, else the
// canonical one, and its merge base fill the `specs` row's `<frontend-root>`
// and `<merge-base>`. A `specs` row that maps no spec runs no `verify` row. A
// `verify` row with no `<specs>`, a `specs` row with no merge base, or a
// failing `specs` row fails the run: the whole suite runs only under -full,
// which runs the `verify` row whenever it is declared, `<specs>` emptied and no
// `specs` row, with FLOW_VERIFY_FULL=1 in its environment. With no `specs` row
// no `verify` row runs.
//
// THE DIRECTORY. Both rows run from the canonical worktree, or with a
// `regression_checkout` from that checkout's worktree on the canonical
// worktree's branch, PWD its path; a checkout holding none, or whose worktrees
// cannot be listed, runs no row and fails the run.
//
// THE GREEN STAMP. A row that exits 0 on mapped specs writes git file
// `flow-visual-green` of the canonical worktree: a hash of the row as it ran
// and the HEAD of every worktree passed and of the row directory, each tree
// clean, read before the row and unmoved after it. A later run whose row and
// HEADs hash the same prints `- visual verify — skipped, green for this change
// at these HEADs` and runs no row; a dirty tree, an unreadable HEAD or any
// moved HEAD runs it. -full always runs it.
//
// OUTPUT is run-verify-list's block per command, the kept logs
// `visual-<row>.log`. A failing run ends with `VERDICT: FAIL` and one
// `  failing: `<command>` — visual` line.
//
// Exit codes:
//
//	0  the row passed, or did not have to run
//	1  a row exited non-zero or could not run
//	2  usage, the project settings refused, or the workspace not loaded
func init() { core.Registry["run-visual"] = reported("run-visual", runVisual) }

// visualRun is one run-visual: worktrees holds the canonical one first, bases
// each one's merge base, "" when there is none.
type visualRun struct {
	env       core.Env
	full      bool
	change    string
	worktrees []string
	bases     map[string]string
	settings  core.VisualVerification
	listRun
}

func runVisual(args []string, env core.Env, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("run-visual", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	full, change, base := fs.Bool("full", false, ""), fs.String("change", "", ""), fs.String("base", "", "")
	usage := func(why string) int {
		fmt.Fprintf(stderr, "usage: flow-guard run-visual [-full] -change <name> -base <branch> <canonical-worktree> [<worktree>...]%s\n", why)
		core.Reason(env, "usage")
		return 2
	}
	if err := fs.Parse(args); err != nil {
		return usage(" — " + err.Error())
	}
	if !core.PlainChangeName(*change) || *base == "" || fs.NArg() == 0 {
		return usage("")
	}
	var worktrees []string
	for _, a := range fs.Args() {
		w := core.CleanAbs(env, a)
		if a == "" || !core.IsDir(w) {
			return usage(fmt.Sprintf(" — %q is no directory", a))
		}
		if !slices.Contains(worktrees, w) {
			worktrees = append(worktrees, w)
		}
	}
	core.RecordChange(env, *change)
	canon := worktrees[0]
	tmp, ok := openRun(env, "run-visual", canon, stderr)
	if !ok {
		return 2
	}
	defer os.RemoveAll(tmp)

	settings, err := visualSettings(env, canon)
	if err != nil {
		return refuseSettings(env, "run-visual", err, stderr)
	}
	v := visualRun{env: env, full: *full, change: *change, worktrees: worktrees, bases: map[string]string{},
		listRun: newListRun(env, canon, "visual", tmp, *full, stdout)}
	for _, w := range worktrees {
		mb, _ := core.GitOut(env, "-C", w, "merge-base", "HEAD", "origin/"+*base)
		v.bases[w] = strings.TrimSpace(mb)
	}
	if settings != nil {
		v.settings = *settings
	}
	if failing := v.verify(); failing != "" {
		fmt.Fprintf(stdout, "VERDICT: FAIL\n  failing: `%s` — visual\n", failing)
		return 1
	}
	return 0
}

// verify runs the rows and is the command that failed, "" when none did.
func (v visualRun) verify() (failing string) {
	notRun := func(format string, a ...any) {
		fmt.Fprintf(v.stdout, "- visual verify — not run: "+format+"\n", a...)
	}
	row, specs := strings.TrimSpace(string(v.settings.Verify)), strings.TrimSpace(string(v.settings.Specs))
	root, base, ok := v.trigger()
	if !ok {
		notRun("no `verify` row, `visual.verify` skipped, or no `ui paths` change")
		return ""
	}
	dir, refuse := rvlRowDir(v.env, v.worktrees[0], v.settings.RegressionCheckout)
	if refuse != "" {
		notRun("%s", refuse)
		return row
	}
	one := func(tag, cmd string) rgtJob { return v.run(tag, dir, []string{cmd}, 1)[0] }
	if v.full {
		cmd := strings.ReplaceAll(row, "<specs>", "")
		job := one("visual", cmd)
		v.report(cmd, job, "visual")
		if job.rc != 0 {
			return cmd
		}
		return ""
	}
	switch {
	case !strings.Contains(row, "<specs>"):
		notRun("the `verify` cell has no <specs> placeholder, so it can only run whole, and the whole suite runs only when the operator asks: %s", row)
		return row
	case specs == "":
		notRun("no `specs` row; the whole suite runs only when the operator asks")
		return ""
	case base == "":
		notRun("no merge base to scope the `specs` row to; the whole suite runs only when the operator asks")
		return row
	}
	specs = strings.NewReplacer("<frontend-root>", root, "<merge-base>", base).Replace(specs)
	job := one("specs", rvlStdoutOnly(specs, v.tmp))
	out, _ := os.ReadFile(job.out)
	if job.rc != 0 {
		if b, err := os.ReadFile(filepath.Join(v.tmp, "specs.stderr")); err == nil {
			os.WriteFile(job.out, append(out, b...), 0o644)
		}
		v.report(specs, job, "specs")
		return specs
	}
	mapped := strings.Fields(string(out))
	if len(mapped) == 0 {
		fmt.Fprintf(v.stdout, "- `%s` — exit 0, mapped no spec\n", specs)
		return ""
	}
	cmd := strings.ReplaceAll(row, "<specs>", strings.Join(mapped, " "))
	key, stamp := v.changeKey(dir, cmd), v.stamp()
	if b, err := os.ReadFile(stamp); key != "" && err == nil && strings.TrimSpace(string(b)) == key {
		fmt.Fprintln(v.stdout, "- visual verify — skipped, green for this change at these HEADs")
		return ""
	}
	job = one("visual", cmd)
	v.report(cmd, job, "visual")
	if job.rc != 0 {
		return cmd
	}
	if key != "" && stamp != "" && v.changeKey(dir, cmd) == key {
		os.WriteFile(stamp, []byte(key+"\n"), 0o666)
	}
	return ""
}

// trigger is THE TRIGGER: whether the row runs, and the worktree and merge
// base its `specs` row is scoped to.
func (v visualRun) trigger() (root, base string, ok bool) {
	canon := v.worktrees[0]
	if strings.TrimSpace(string(v.settings.Verify)) == "" {
		return "", "", false
	}
	if v.full {
		return canon, "", true
	}
	var d struct {
		Visual struct {
			Verify string `json:"verify"`
		} `json:"visual"`
	}
	if raw, err := os.ReadFile(filepath.Join(core.ChangeRoot(canon, v.change), "decision.json")); err == nil && json.Unmarshal(raw, &d) == nil && d.Visual.Verify == "skipped" {
		return "", "", false
	}
	for _, w := range v.worktrees {
		switch rvlUIDiff(v.env, canon, w, v.bases[w]) {
		case 0:
			ok = true
			if root == "" && w != canon {
				root = w
			}
		case 2: // running more is the safe side
			ok = true
		}
	}
	if root == "" {
		root = canon
	}
	return root, v.bases[root], ok
}

// rvlRowDir is the directory the `specs` and `verify` rows run from: wt, or with a
// `regression_checkout` c (absolute, or relative to wt) that checkout's
// worktree on wt's branch, since its main checkout holds a build that is not
// the change's. refuse, when set, is why that checkout cannot host the rows.
func rvlRowDir(env core.Env, wt, c string) (dir, refuse string) {
	if c == "" {
		return wt, ""
	}
	if dir = c; !filepath.IsAbs(c) {
		dir = filepath.Join(wt, c)
	}
	r := vvRun(env, core.GitCall(env, nil, "-C", dir, "worktree", "list", "--porcelain"))
	if err := core.ResultErr(r); err != nil {
		return "", fmt.Sprintf("`regression_checkout` %s: cannot list its worktrees (%v); fix it, then re-run", dir, err)
	}
	branch, _ := core.GitOut(env, "-C", wt, "branch", "--show-current")
	if w := worktreeOn(string(r.Stdout), strings.TrimSpace(branch)); branch != "" && w != "" {
		return w, ""
	}
	return "", fmt.Sprintf("`regression_checkout` %s holds no worktree on this branch; create it, and start the stack the `verify` row needs from it, then re-run", dir)
}

// changeKey hashes the visual row as it runs from dir and the HEAD of every
// worktree of the run and of dir; "" when a HEAD cannot be read or a tree is
// not clean (untracked files included).
func (v visualRun) changeKey(dir, cmd string) string {
	seen := map[string]string{}
	for _, w := range append([]string{dir}, v.worktrees...) {
		r := w
		if e, err := filepath.EvalSymlinks(w); err == nil {
			r = e
		}
		if _, ok := seen[r]; !ok {
			seen[r] = w
		}
	}
	var b strings.Builder
	b.WriteString(cmd + "\n")
	for _, r := range slices.Sorted(maps.Keys(seen)) {
		h, ok := core.GitOut(v.env, "-C", seen[r], "rev-parse", "-q", "--verify", "HEAD")
		if !ok || strings.TrimSpace(h) == "" {
			return ""
		}
		if st, ok := core.GitOut(v.env, "-C", seen[r], "status", "--porcelain", "--untracked-files=all"); !ok || st != "" {
			return ""
		}
		fmt.Fprintf(&b, "%s %s\n", r, strings.TrimSpace(h))
	}
	sum := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(sum[:])
}

// stamp is git file `flow-visual-green` of the canonical worktree; "" when git
// cannot say.
func (v visualRun) stamp() string {
	g, _ := core.GitOut(v.env, "-C", v.worktrees[0], "rev-parse", "--path-format=absolute", "--git-path", "flow-visual-green")
	return strings.TrimSpace(g)
}

// rvlStdoutOnly wraps a `specs` command so its stderr -- notes naming the
// files that select nothing -- goes to a file beside the run's output, never
// into the spec list it prints on stdout.
func rvlStdoutOnly(specs, outDir string) string {
	q := "'" + strings.ReplaceAll(filepath.Join(outDir, "specs.stderr"), "'", `'\''`) + "'"
	return "{ " + specs + "\n} 2>" + q
}

// rvlUIDiff answers whether w's diff from base touches canon's `ui_paths`:
// 0 yes, 1 no, 2 cannot answer (no base, git failed, or the trigger could
// not answer). A worktree other than canon has its paths matched as
// `<its repository name>/<path>`, its main checkout's basename.
func rvlUIDiff(env core.Env, canon, w, base string) int {
	if base == "" {
		return 2
	}
	names, ok := core.GitOut(env, "-c", "core.quotePath=false", "-C", w, "diff", "-z", "--no-renames", "--name-only", base+"..HEAD")
	if !ok {
		return 2
	}
	prefix := ""
	if w != canon {
		common, ok := core.GitOut(env, "-C", w, "rev-parse", "--path-format=absolute", "--git-common-dir")
		if !ok {
			return 2
		}
		prefix = filepath.Base(filepath.Dir(strings.TrimSpace(common))) + "/"
	}
	var paths []string
	for _, p := range strings.Split(names, "\x00") {
		if p != "" {
			paths = append(paths, prefix+p)
		}
	}
	return visualTrigger(core.QuietReasons(env), canon, func() ([]string, error) { return paths, nil }, io.Discard, io.Discard)
}
