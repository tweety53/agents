package main

// `flow setup <harness> [project-dir] [--register-hooks]` — the installer behind setup.sh, which
// only builds this binary from its own checkout and execs it (FLOW_SETUP_REPO_ROOT names that
// checkout, FLOW_SETUP_ARGV0 the path setup.sh was invoked as). Harnesses: global | claude-code | antigravity.
//
//	./setup.sh global                         # user-level install for every harness (~/.claude + ~/.gemini/config)
//	./setup.sh global --register-hooks        # …and merge Claude Code hook registrations into settings.json
//	./setup.sh claude-code                    # Claude Code user-level install only (~/.claude)
//	./setup.sh claude-code /path/to/project   # Claude Code per-project install (<project>/.claude)
//	./setup.sh antigravity                    # Antigravity user-level install only (~/.gemini/config)
//
// Exit 0 is a complete install; 1 is a refusal (an "ERROR:" line) or a run that SKIPPED an item.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/tweety53/agents/stats/internal/fallback"
)

const (
	claudeMDBegin = "<!-- flow:begin -->"
	claudeMDEnd   = "<!-- flow:end -->"

	// lintCommandsPlaceholder is what an opt-in rule carries where the project's declared lint
	// commands must appear. installProjectStandards resolves it from the project's own
	// .flow/project.md ## lint section before rendering; renderManagedBlock substitutes every
	// occurrence and refuses a placeholder it cannot resolve, so a managed block can never name
	// a command the project does not declare.
	lintCommandsPlaceholder = "{{lint-commands}}"

	// shimMarker is the second line of every exec shim an install writes into ~/.local/bin; only a
	// file carrying it there is ever removed or rewritten.
	shimMarker = "# flow script shim — written by setup.sh global; do not edit"
)

// setupDie is a refusal: runSetup prints it as an ERROR line and exits 1, as setup.sh's die did.
type setupDie string

type installer struct {
	repo           string
	stdout, stderr io.Writer
	tty            bool   // true when stdout is an interactive terminal (enables color + Braille spinner)
	skipped        int    // items that could not be linked; a skip is never a complete install
	lintCommands   string // the project's ## lint commands while its standards render
	fullRulesDir   string // display path for `Full rule:` pointers in the managed block (default ~/.claude/rules)
}

func (s *installer) die(format string, a ...any) { panic(setupDie(fmt.Sprintf(format, a...))) }
func (s *installer) info(format string, a ...any) {
	msg := fmt.Sprintf(format, a...)
	if s.tty {
		fmt.Fprintf(s.stdout, "%s→%s %s%s%s\n", ansiCyan, ansiReset, ansiBold, msg, ansiReset)
		return
	}
	fmt.Fprintf(s.stdout, "→ %s\n", msg)
}
func (s *installer) warn(format string, a ...any) {
	msg := fmt.Sprintf(format, a...)
	if s.tty {
		fmt.Fprintf(s.stderr, "  %s⚠ %s%s\n", ansiYellow, msg, ansiReset)
		return
	}
	fmt.Fprintf(s.stderr, "  ⚠ %s\n", msg)
}
func (s *installer) say(lines ...string) {
	for _, l := range lines {
		fmt.Fprintln(s.stdout, l)
	}
}

func runSetup(args []string, getenv func(string) string, stdout, stderr io.Writer) (code int) {
	s := &installer{
		repo:   getenv("FLOW_SETUP_REPO_ROOT"),
		stdout: stdout,
		stderr: stderr,
		tty:    isTTYWriter(stdout, getenv),
	}
	defer func() {
		if r := recover(); r != nil {
			msg, ok := r.(setupDie)
			if !ok {
				panic(r)
			}
			fmt.Fprintf(stderr, "ERROR: %s\n", msg)
			code = 1
		}
	}()
	removeBootstrapBuild(getenv)
	if s.repo == "" {
		s.die("flow setup runs through <agents repo>/setup.sh, which names the checkout to install from")
	}
	register := false
	var pos []string
	for _, a := range args {
		if a == "--register-hooks" {
			register = true
		} else {
			pos = append(pos, a)
		}
	}
	harness, projectArg := "", ""
	if len(pos) > 0 {
		harness = pos[0]
	}
	hasProject := len(pos) > 1
	var project string
	if hasProject {
		projectArg = pos[1]
		var err error
		project, err = filepath.Abs(projectArg)
		if fi, serr := os.Stat(project); err != nil || serr != nil || !fi.IsDir() {
			// bash's own `cd` failure in the old installer, word for word
			fmt.Fprintf(stderr, "%s: line 23: cd: %s: No such file or directory\n", getenv("FLOW_SETUP_ARGV0"), projectArg)
			return 1
		}
	}
	if harness == "" {
		s.die("Usage: %s <global|claude-code|antigravity> [project-dir]", getenv("FLOW_SETUP_ARGV0"))
	}
	if !isDir(filepath.Join(s.repo, "skills")) {
		s.die("skills/ directory not found at %s", filepath.Join(s.repo, "skills"))
	}
	switch harness {
	case "global":
		s.refuseLinkedWorktreeIntoRealHome(getenv, "global")
		s.installGlobal(getenv("HOME"), register)
		warnLegacyJournals(fallback.StateRoot(getenv), stderr)
	case "antigravity":
		if register {
			s.die("--register-hooks applies to global only: antigravity writes hooks.json directly")
		}
		s.refuseLinkedWorktreeIntoRealHome(getenv, "antigravity")
		s.installAntigravity(getenv("HOME"))
	case "claude-code":
		if !hasProject {
			s.refuseLinkedWorktreeIntoRealHome(getenv, "claude-code")
			s.installClaudeCodeGlobal(getenv("HOME"), register)
		} else {
			if register {
				s.die("--register-hooks applies to user-level installs only: the hooks are installed into ~/.claude by ./setup.sh claude-code or ./setup.sh global")
			}
			s.installClaudeCode(project)
			// Opt-in standards are rendered after the mode, so that the CLAUDE.md a first-time
			// `claude-code` install copies in is the file the block lands in. User-level installs
			// write no project files at all.
			s.installProjectStandards(project)
		}
	default:
		s.die("Unknown harness '%s'. Choose: claude-code | global | antigravity", harness)
	}
	// A run that could not link something is not a successful install, and a caller (CI, a
	// Makefile, a human reading $?) must be able to tell without parsing the output.
	if s.skipped > 0 {
		return 1
	}
	return 0
}

// warnLegacyJournals names every non-empty journal a CLI predating the
// loud-failure change left under root: nothing replays them any more, so
// their writes are lost unless the operator reads and re-records them.
func warnLegacyJournals(root string, stderr io.Writer) {
	var found []string
	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.Contains(d.Name(), ".journal") ||
			strings.HasSuffix(d.Name(), ".setaside") || strings.HasSuffix(d.Name(), ".lock") {
			return nil
		}
		if fi, ierr := d.Info(); ierr == nil && fi.Size() > 0 {
			found = append(found, path)
		}
		return nil
	})
	if len(found) > 0 {
		fmt.Fprintf(stderr, "WARNING: %d legacy flow journal(s) hold writes nothing replays any more -- read each, re-record what it holds, then delete it:\n%s\n", len(found), strings.Join(found, "\n"))
	}
}

// removeBootstrapBuild deletes the temporary directory setup.sh built this binary into — first
// thing, so a refusal leaves nothing behind either; a running binary may be unlinked. Only a
// directory named flow-setup.* holding this very executable is ever removed.
func removeBootstrapBuild(getenv func(string) string) {
	if getenv("FLOW_SETUP_REPO_ROOT") == "" {
		return
	}
	exe, err := os.Executable()
	if err != nil || filepath.Base(exe) != "flow" || !strings.HasPrefix(filepath.Base(filepath.Dir(exe)), "flow-setup.") {
		return
	}
	_ = os.RemoveAll(filepath.Dir(exe))
}

// refuseLinkedWorktreeIntoRealHome: a global install into the operator's own home links it into
// this checkout, so from a linked worktree every session's rules break the moment cleanup removes
// it. A sandboxed $HOME — every test and sandbox-diff run — is not the operator's and installs as
// before. The home is the password database's, SETUP_REAL_HOME standing in for it in a test.
func (s *installer) refuseLinkedWorktreeIntoRealHome(getenv func(string) string, mode string) {
	realHome := getenv("SETUP_REAL_HOME")
	if realHome == "" {
		if u, err := user.Current(); err == nil {
			realHome = u.HomeDir
		}
	}
	if getenv("HOME") != realHome {
		return
	}
	common, err := exec.Command("git", "-C", s.repo, "rev-parse", "--path-format=absolute", "--git-common-dir").Output()
	if err != nil {
		return
	}
	gitDir, _ := exec.Command("git", "-C", s.repo, "rev-parse", "--absolute-git-dir").Output()
	c := strings.TrimSpace(string(common))
	if strings.TrimSpace(string(gitDir)) != c {
		s.die("%s is a linked worktree — a global install from it breaks when it is removed. Run from the main checkout: %s/setup.sh %s", s.repo, filepath.Dir(c), mode)
	}
}

// --- filesystem predicates, each the bash test it replaces ---

func isDir(p string) bool     { fi, err := os.Stat(p); return err == nil && fi.IsDir() }            // [[ -d ]]
func isRegular(p string) bool { fi, err := os.Stat(p); return err == nil && fi.Mode().IsRegular() } // [[ -f ]]
func exists(p string) bool    { _, err := os.Stat(p); return err == nil }                           // [[ -e ]]
func isLink(p string) bool {
	fi, err := os.Lstat(p)
	return err == nil && fi.Mode()&os.ModeSymlink != 0
}
func nonEmpty(p string) bool { fi, err := os.Stat(p); return err == nil && fi.Size() > 0 } // [[ -s ]]
func readable(p string) bool { return syscall.Access(p, 0x4) == nil }

// glob lists dir's non-hidden entries in name order, as the shell's `dir/*` does.
func glob(dir string) []string {
	ents, _ := os.ReadDir(dir)
	var out []string
	for _, e := range ents {
		if !strings.HasPrefix(e.Name(), ".") {
			out = append(out, filepath.Join(dir, e.Name()))
		}
	}
	return out
}

// lines splits text into awk/grep records: a final newline ends the last record, never opens one.
func lines(text string) []string {
	if text == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(text, "\n"), "\n")
}

// --- links ---

// linkInto symlinks src at dest. An existing symlink is replaced. Anything else already at dest — a
// real file or a stale copied directory — is moved aside with a warning first: a link over a
// directory would nest inside it and leave the stale copy shadowing the install, and over a file it
// would destroy hand-written content. Success is only ever reported for a link actually created.
//
// Where "aside" is depends on what is being displaced:
//
//   - A FILE goes to `<dest>.bak`, safe because the harness globs `commands/*.md` and
//     `rules/*.mdc`, and `.bak` falls outside both globs.
//   - A DIRECTORY goes to a sibling `<parent>-backup/<name>-<timestamp>/`, OUTSIDE the scanned
//     tree: a skills directory is discovered by walking the tree for SKILL.md, so a
//     `flow-start.bak/` would stay live alongside the symlink — two loadable skills declaring the
//     same name.
func (s *installer) linkInto(src, dest, label string) {
	if isLink(dest) {
		if err := os.Remove(dest); err != nil {
			s.die("rm: %s: %v", dest, err)
		}
	} else if _, err := os.Lstat(dest); err == nil {
		var backup string
		if isDir(dest) {
			backup = filepath.Join(filepath.Dir(dest)+"-backup", filepath.Base(dest)+"-"+time.Now().Format("20060102-150405"))
			if err := os.MkdirAll(filepath.Dir(backup), 0o777); err != nil {
				s.die("mkdir: %s: %v", filepath.Dir(backup), err)
			}
		} else {
			backup = dest + ".bak"
		}
		if exists(backup) {
			s.warn("%s already exists and %s is taken — SKIPPED, nothing linked; move one aside and re-run", dest, backup)
			s.skipped++
			return
		}
		if err := os.Rename(dest, backup); err != nil {
			s.die("mv: %s: %v", dest, err)
		}
		s.warn("%s already existed — moved to %s before symlinking", dest, backup)
	}
	if err := os.Symlink(src, dest); err != nil {
		s.die("ln: %s: %v", dest, err)
	}
	if s.tty {
		fmt.Fprintf(s.stdout, "  %s✓%s %ssymlinked%s %s\n", ansiGreen, ansiReset, ansiDim, ansiReset, label)
	} else {
		fmt.Fprintf(s.stdout, "  ✓ symlinked %s\n", label)
	}
}

// finishBanner closes an install mode. A run that skipped an item is not a complete install and
// must not look like one; the count is taken since the baseline so each mode reports its own skips.
func (s *installer) finishBanner(label string, before int) {
	if n := s.skipped - before; n > 0 {
		if s.tty {
			fmt.Fprintf(s.stdout, "%s⚠ %s setup completed with %d skipped%s — see the warnings above. Those items are NOT installed.\n", ansiYellow+ansiBold, label, n, ansiReset)
		} else {
			fmt.Fprintf(s.stdout, "⚠ %s setup completed with %d skipped — see the warnings above. Those items are NOT installed.\n", label, n)
		}
	} else if s.tty {
		fmt.Fprintf(s.stdout, "%s✅ %s setup complete.%s\n", ansiGreen+ansiBold, label, ansiReset)
	} else {
		fmt.Fprintf(s.stdout, "✅ %s setup complete.\n", label)
	}
}

var alwaysApplyTrue = regexp.MustCompile(`^alwaysApply:[ \t\n\v\f\r]*true[ \t\n\v\f\r]*$`)

// alwaysOnRules names the rules that apply to every project: those whose leading frontmatter
// declares `alwaysApply: true`. Every other rule is opt-in: never installed as a file by any path,
// and reaching a project only when its own .flow/project.md names it (installProjectStandards).
//
// A trailing \r is dropped first (a CRLF checkout would otherwise drop every always-on rule); the
// value is anchored at the tail, so `alwaysApply: true_for_kotlin_only` is not `true`; and the
// frontmatter must CLOSE, within 20 lines, for the declaration to count — an unclosed `---` is not
// frontmatter, and a prose line documenting `alwaysApply: true` must not install a rule globally.
func (s *installer) alwaysOnRules() []string {
	var out []string
	for _, f := range glob(filepath.Join(s.repo, "rules")) {
		if !strings.HasSuffix(f, ".mdc") || !isRegular(f) {
			continue
		}
		b, _ := os.ReadFile(f)
		always, closed := false, false
		for i, l := range lines(string(b)) {
			l = strings.TrimSuffix(l, "\r")
			nr := i + 1
			if nr == 1 && l != "---" {
				break
			}
			if nr > 1 && l == "---" {
				closed = true
				break
			}
			if nr > 20 {
				break
			}
			if nr > 1 && alwaysApplyTrue.MatchString(l) {
				always = true
			}
		}
		if always && closed {
			out = append(out, filepath.Base(f))
		}
	}
	return out
}

// pruneStaleLinks removes symlinks in dir whose target no longer exists and whose stored target
// lies inside this repo. Installs are additive, so an entry deleted from this repo would otherwise
// leave its link behind — still matched by the harness's globs, offered and invoked. A link the
// user made to anywhere else is left alone however broken it looks: broken "at this moment" may be
// a volume that is not mounted. readlink, not realpath: the target does not exist to resolve.
func (s *installer) pruneStaleLinks(dir string) {
	if !isDir(dir) {
		return
	}
	if !readable(dir) {
		s.warn("cannot read %s — skipping the stale-link prune (fix its permissions and re-run)", dir)
		return
	}
	// `dir/*` then `dir/.[!.]*`: the visible entries first, then the hidden ones.
	ents, _ := os.ReadDir(dir)
	var visible, hidden []string
	for _, e := range ents {
		switch n := e.Name(); {
		case !strings.HasPrefix(n, "."):
			visible = append(visible, n)
		case !strings.HasPrefix(n, ".."):
			hidden = append(hidden, n)
		}
	}
	removed := 0
	for _, name := range append(visible, hidden...) {
		p := filepath.Join(dir, name)
		if !isLink(p) || exists(p) {
			continue
		}
		target, _ := os.Readlink(p)
		if !strings.HasPrefix(target, s.repo+"/") {
			continue
		}
		_ = os.Remove(p)
		removed++
		s.info("Pruned stale link %s (its source in this repo no longer exists)", name)
	}
	if removed > 0 {
		s.info("Pruned %d stale link(s) from %s", removed, dir)
	}
}

func (s *installer) mkdirAll(dir string) {
	if err := os.MkdirAll(dir, 0o777); err != nil {
		s.die("mkdir: %s: %v", dir, err)
	}
}

// linkEntries links every entry of srcDir accepted by keep into dest, the shell glob's order;
// a directory's link target carries the glob's trailing slash, as `dir/*/` yields it.
func (s *installer) linkEntries(srcDir, dest string, keep func(string) bool, dirs bool) {
	paths := glob(srcDir)
	if dirs { // `dir/*/` sorts its matches with the slash: "flow-x/" before "flow/"
		sort.Slice(paths, func(i, j int) bool { return paths[i]+"/" < paths[j]+"/" })
	}
	for _, p := range paths {
		if dirs {
			if !isDir(p) {
				continue
			}
			s.linkInto(p+"/", filepath.Join(dest, filepath.Base(p)), filepath.Base(p))
		} else if keep(p) && isRegular(p) {
			s.linkInto(p, filepath.Join(dest, filepath.Base(p)), filepath.Base(p))
		}
	}
}

func isMD(p string) bool { return strings.HasSuffix(p, ".md") }

func (s *installer) installSkills(dest string) {
	s.info("Installing project skills into %s", dest)
	s.mkdirAll(dest)
	s.pruneStaleLinks(dest)
	s.linkEntries(filepath.Join(s.repo, "skills"), dest, nil, true)
}

// installMods links each mods/<name>/ — a Claude Code plugin of function hooks — into the skills
// folder, from which Claude Code auto-loads a plugin folder; it runs after installSkills on the
// same folder, whose prune already dropped links to deleted mods.
func (s *installer) installMods(dest string) {
	if !isDir(filepath.Join(s.repo, "mods")) {
		return
	}
	s.info("Installing mods into %s", dest)
	s.mkdirAll(dest)
	s.linkEntries(filepath.Join(s.repo, "mods"), dest, nil, true)
}

func (s *installer) installCommands(dest string) {
	src := filepath.Join(s.repo, "commands-claude")
	if !isDir(src) {
		return
	}
	s.info("Installing slash commands into %s", dest)
	s.mkdirAll(dest)
	s.pruneStaleLinks(dest)
	s.linkEntries(src, dest, isMD, false)
}

func (s *installer) installAgents(dest string) {
	src := filepath.Join(s.repo, "agents")
	if !isDir(src) {
		return
	}
	s.info("Installing agent definitions into %s", dest)
	s.mkdirAll(dest)
	s.pruneStaleLinks(dest)
	s.linkEntries(src, dest, isMD, false)
}

// installRulesClaude links the FULL text of every always-on rule as <dest>/<name>.md — the path
// each core excerpt's `Full rule:` pointer in the managed block names — plus agent-baseline.md, the
// one file a dispatched agent is told to read. Links, never copies: the core and the full text are
// one file. The `.mdc` source is linked under a `.md` name, which Claude Code associates.
func (s *installer) installRulesClaude(dest string) {
	rules := filepath.Join(s.repo, "rules")
	if !isDir(rules) {
		return
	}
	s.info("Installing full rule texts into %s", dest)
	s.mkdirAll(dest)
	s.pruneStaleLinks(dest)
	for _, name := range s.alwaysOnRules() {
		md := strings.TrimSuffix(name, ".mdc") + ".md"
		s.linkInto(filepath.Join(rules, name), filepath.Join(dest, md), md)
	}
	baseline := filepath.Join(rules, "agent-baseline.md")
	if isRegular(baseline) {
		s.linkInto(baseline, filepath.Join(dest, "agent-baseline.md"), "agent-baseline.md")
	} else {
		s.warn("%s is missing — subagent dispatches point at a file that does not exist", baseline)
		s.skipped++
	}
}

func (s *installer) installClaudeCode(project string) {
	before := s.skipped
	s.info("Setting up for Claude Code in %s", project)
	s.installSkills(filepath.Join(project, ".claude/skills"))
	s.installCommands(filepath.Join(project, ".claude/commands"))
	s.installAgents(filepath.Join(project, ".claude/agents"))
	if !isRegular(filepath.Join(project, "CLAUDE.md")) {
		s.copyFile(filepath.Join(s.repo, "templates/CLAUDE.md"), filepath.Join(project, "CLAUDE.md"), false)
		s.info("Copied templates/CLAUDE.md to project root")
	} else {
		s.info("CLAUDE.md already exists — skipping copy (diff manually if needed)")
	}
	s.say("")
	s.finishBanner("Claude Code", before)
	s.say("   Skills → .claude/skills/  Commands → .claude/commands/  Agents → .claude/agents/",
		"   Next: in a Claude Code session, run /plugin install prime-radiant-inc/superpowers")
}

// copyFile is `cp` (a new file takes the source's mode under the umask) or, with preserve,
// `cp -p` (mode and modification time kept exactly).
func (s *installer) copyFile(src, dst string, preserve bool) {
	b, err := os.ReadFile(src)
	if err != nil {
		s.die("cp: %s: %v", src, err)
	}
	fi, _ := os.Stat(src)
	f, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, fi.Mode().Perm())
	if err == nil {
		_, err = f.Write(b)
		if cerr := f.Close(); err == nil {
			err = cerr
		}
	}
	if err == nil && preserve {
		if err = os.Chmod(dst, fi.Mode().Perm()); err == nil {
			err = os.Chtimes(dst, time.Now(), fi.ModTime())
		}
	}
	if err != nil {
		s.die("cp: %s: %v", dst, err)
	}
}

// --- the managed block ---

// stripFrontmatter drops a leading `---` … `---` block and every line's trailing \r, and drops
// trailing newlines as a shell command substitution does.
func stripFrontmatter(text string) string {
	var out []string
	fm := false
	for i, l := range lines(text) {
		l = strings.TrimSuffix(l, "\r")
		if i == 0 && l == "---" {
			fm = true
			continue
		}
		if fm && l == "---" {
			fm = false
			continue
		}
		if !fm {
			out = append(out, l)
		}
	}
	return strings.TrimRight(strings.Join(out, "\n"), "\n")
}

func hasLine(body, line string) bool {
	for _, l := range strings.Split(body, "\n") {
		if l == line {
			return true
		}
	}
	return false
}

// renderManagedBlock renders rule bodies as the managed block's content. With no rules the set is
// the always-on rules — the global layer, the only one that renders a rule's core excerpt plus a
// `Full rule:` pointer; with rules it is exactly those, each body whole, which is how a project's
// opted-in standards render into its own CLAUDE.md (a pointer there would name a path no install
// creates for an opt-in rule). One renderer for both, so the delimiter guard, the frontmatter
// stripping and the `<!-- rule: … -->` labels cannot drift apart.
//
// It refuses a rule body carrying a delimiter on a line of its own: inlined, it would make the next
// run count two begins and die on a file the installer itself corrupted. It refuses an unbalanced
// core marker, which would render the wrong amount of text into every block, and a
// {{lint-commands}} it has no project's commands for.
func (s *installer) renderManagedBlock(rules ...string) string {
	global := len(rules) == 0
	if global {
		rules = s.alwaysOnRules()
	}
	var b strings.Builder
	b.WriteString(claudeMDBegin + "\n")
	// The provenance line names the command that reproduces THIS block.
	if global {
		b.WriteString("<!-- Generated by agents/setup.sh global. Do not edit inside this block: it is\n" +
			"     rewritten on every install. Put your own notes outside the delimiters. -->\n")
	} else {
		b.WriteString("<!-- Generated by agents/setup.sh from this project's .flow/project.md\n" +
			"     ## standards section. Do not edit inside this block: it is rewritten on\n" +
			"     every install. Put your own notes outside the delimiters. -->\n")
	}
	for _, name := range rules {
		file := filepath.Join(s.repo, "rules", name)
		if !isRegular(file) {
			continue
		}
		raw, _ := os.ReadFile(file)
		body := stripFrontmatter(string(raw))
		if strings.Contains(body, lintCommandsPlaceholder) {
			if s.lintCommands == "" {
				s.die("rule %s carries %s but is being rendered without a\n"+
					"  project's ## lint commands. The placeholder resolves only for a project's opted-in\n"+
					"  standards; an always-on rule must not carry it. Fix the rule, then re-run.", name, lintCommandsPlaceholder)
			}
			body = strings.ReplaceAll(body, lintCommandsPlaceholder, s.lintCommands)
		}
		if hasLine(body, claudeMDBegin) || hasLine(body, claudeMDEnd) {
			s.die("rule %s contains a flow block delimiter on a line of its own.\n"+
				"  Inlining it would put a second delimiter inside the managed block and make every\n"+
				"  later run die on a file this installer wrote. Indent or fence that line in\n"+
				"  %s so it is no longer a bare delimiter, then re-run.", name, file)
		}
		open, close := hasLine(body, "<!-- core -->"), hasLine(body, "<!-- /core -->")
		if open != close {
			s.die("rule %s has an unbalanced core marker. <!-- core --> and <!-- /core -->\n"+
				"  must both be present, each alone on its own line, or neither. One without the other\n"+
				"  silently renders the wrong amount of text into every managed block this installer writes.\n"+
				"  Fix %s, then re-run.", name, file)
		}
		fmt.Fprintf(&b, "\n<!-- rule: %s -->\n\n", name)
		for _, l := range strings.Split(body, "\n") {
			l = strings.TrimSuffix(l, "\r")
			if global && open && l == "<!-- /core -->" {
				break
			}
			if l == "<!-- core -->" || l == "<!-- /core -->" {
				continue
			}
			b.WriteString(l + "\n")
		}
		if global && open {
			rulesDir := s.fullRulesDir
			if rulesDir == "" {
				rulesDir = "~/.claude/rules"
			}
			fmt.Fprintf(&b, "Full rule: `%s/%s.md`.\n", rulesDir, strings.TrimSuffix(name, ".mdc"))
		}
	}
	b.WriteString("\n" + claudeMDEnd + "\n")
	return b.String()
}

// backupOnce keeps a copy of file as it was before flow first modified it, written once and never
// again: re-copying would replace the user's own pre-install file with the previous generated
// state. Mode and time are kept, so a 600 file of personal instructions never gains a wider copy.
func (s *installer) backupOnce(file string) {
	if exists(file + ".flow.bak") {
		s.info("Keeping the existing pre-install copy at %s.flow.bak", file)
	} else {
		s.copyFile(file, file+".flow.bak", true)
	}
}

// preflightManagedBlock refuses, with context, a parent that is not a directory and a target that
// is a directory, before any step of the run writes.
func (s *installer) preflightManagedBlock(target string) {
	dir := filepath.Dir(target)
	if exists(dir) && !isDir(dir) {
		s.die("%s exists but is not a directory, so the managed\n"+
			"  flow block for %s cannot be written. That path must be the harness's\n"+
			"  configuration directory. Move or remove the file at %s, then re-run.", dir, target, dir)
	}
	if isDir(target) {
		s.die("%s is a directory, but it must be the harness's\n"+
			"  agent instruction FILE — that is where the managed flow block goes. Move the directory\n"+
			"  aside, then re-run.", target)
	}
}

// installManagedBlock rewrites ONLY the delimited block of an agent instruction file. Exactly three
// outcomes: no delimiters → append a fresh block (after a .flow.bak copy); one begin before one end →
// rewrite that span; anything else → die. Appending in the third case could never converge (1/0
// becomes 2/1 becomes 3/2), and the stray delimiter may sit in content the user wants to keep.
func (s *installer) installManagedBlock(target string, rules ...string) {
	s.preflightManagedBlock(target)
	s.mkdirAll(filepath.Dir(target))
	block := s.renderManagedBlock(rules...)
	if !nonEmpty(target) {
		if err := os.WriteFile(target, []byte(block), 0o666); err != nil {
			s.die("cannot write %s: %v", target, err)
		}
		s.info("Wrote managed flow block to %s", target)
		return
	}
	raw, err := os.ReadFile(target)
	if err != nil {
		s.die("cannot read %s (%v).\n"+
			"  Its content decides whether a managed flow block already exists, and guessing\n"+
			"  'no block' here would append a second one that no later run could reconcile.", target, err)
	}
	ls := lines(string(raw))
	// Every count below matches a marker as a whole LF-terminated line, so a CRLF file would count
	// 0 and 0 and take the append branch, orphaning its block: stop instead.
	var begins, ends []string
	crlf := 0
	for i, l := range ls {
		switch l {
		case claudeMDBegin + "\r", claudeMDEnd + "\r":
			crlf++
		case claudeMDBegin:
			begins = append(begins, strconv.Itoa(i+1))
		case claudeMDEnd:
			ends = append(ends, strconv.Itoa(i+1))
		}
	}
	if crlf > 0 {
		s.die("%s has CRLF line endings on its flow delimiters (%d marker line(s)).\n"+
			"  This installer matches the markers as LF-terminated lines, so it would not find the\n"+
			"  existing block and would append a second one. Convert the file to LF endings\n"+
			"  (e.g. `perl -pi -e 's/\\r\\n/\\n/' \"%s\"`) and re-run.", target, crlf, target)
	}
	if len(begins) == 0 && len(ends) == 0 {
		// The append is the first modification of a file this installer did not create, so the
		// backup belongs here too.
		s.backupOnce(target)
		f, err := os.OpenFile(target, os.O_WRONLY|os.O_APPEND, 0)
		if err == nil {
			_, err = f.WriteString("\n" + block)
			if cerr := f.Close(); err == nil {
				err = cerr
			}
		}
		if err != nil {
			s.die("cannot append to %s: %v", target, err)
		}
		s.info("Appended managed flow block to %s (pre-install copy: %s.flow.bak)", target, target)
		return
	}
	// A single pair only counts if the begin precedes the end: reversed delimiters also count 1
	// and 1, and rewriting them deletes everything after the begin marker.
	if len(begins) == 1 && len(ends) == 1 {
		b, _ := strconv.Atoi(begins[0])
		e, _ := strconv.Atoi(ends[0])
		if b < e {
			var provenance string
			// Wholly generated (the block is the file, as wc -l counts it): nothing to back up.
			if b == 1 && e == bytes.Count(raw, []byte("\n")) {
				provenance = "no pre-install copy: this installer created the file"
			} else {
				s.backupOnce(target)
				provenance = "pre-install copy: " + target + ".flow.bak"
			}
			var out strings.Builder
			in := false
			for _, l := range ls {
				switch {
				case l == claudeMDBegin:
					in = true
					out.WriteString(block)
				case l == claudeMDEnd:
					in = false
				case !in:
					out.WriteString(l + "\n")
				}
			}
			s.swapInto(target, out.String())
			s.info("Refreshed managed flow block in %s (%s)", target, provenance)
			return
		}
	}
	none := func(v []string) string {
		if len(v) == 0 {
			return "none"
		}
		return strings.Join(v, ",")
	}
	s.die("flow delimiters in %s are not one begin followed by one end\n"+
		"  %s at line(s): %s\n"+
		"  %s at line(s): %s\n"+
		"  Rewriting could delete content between them and appending would never converge.\n"+
		"  Reconcile the file by hand — leave exactly one begin above exactly one end, or\n"+
		"  remove both markers — then re-run this installer.", target, claudeMDBegin, none(begins), claudeMDEnd, none(ends))
}

// swapInto replaces target by a same-directory rename, never an in-place truncate a concurrent
// reader could see torn. The swap file takes the target's mode, so the rename changes only the
// content; a failure before the rename leaves the target untouched.
func (s *installer) swapInto(target, content string) {
	fi, err := os.Stat(target)
	if err != nil {
		s.die("cannot stat %s: %v", target, err)
	}
	swap := filepath.Join(filepath.Dir(target), fmt.Sprintf(".%s.swap.%d", filepath.Base(target), os.Getpid()))
	defer os.Remove(swap)
	f, err := os.OpenFile(swap, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, fi.Mode().Perm())
	if err == nil {
		_, err = f.WriteString(content)
		if cerr := f.Close(); err == nil {
			err = cerr
		}
	}
	if err == nil {
		err = os.Rename(swap, target)
	}
	if err != nil {
		s.die("cannot rewrite %s: %v", target, err)
	}
}

// --- project standards ---

var (
	standardsHeading = regexp.MustCompile(`^##[ \t\n\v\f\r]+standards[ \t\n\v\f\r]*$`)
	listItem         = regexp.MustCompile(`^[ \t\n\v\f\r]*[-*][ \t\n\v\f\r]+`)
	backtickSpan     = regexp.MustCompile("^`[^`]+`")
	plainRuleName    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*\.mdc$`)
)

// projectStandardsEntries lists `## standards` entries in file order: a top-level list item's first
// backticked span, or its first word when it has none. Only a `## ` heading ends the section, and a
// fenced block is illustration, never an entry.
func projectStandardsEntries(text string) []string {
	var out []string
	fence, in := false, false
	for _, l := range lines(text) {
		l = strings.TrimSuffix(l, "\r")
		switch {
		case strings.HasPrefix(l, "```"):
			fence = !fence
			continue
		case fence:
			continue
		case len(l) > 2 && strings.HasPrefix(l, "##") && l[2] != '#':
			in = standardsHeading.MatchString(l)
			continue
		case !in:
			continue
		}
		loc := listItem.FindStringIndex(l)
		if loc == nil {
			continue
		}
		item := l[loc[1]:]
		var entry string
		if m := backtickSpan.FindString(item); m != "" {
			entry = m[1 : len(m)-1]
		} else if i := strings.IndexAny(item, " \t\n\v\f\r"); i >= 0 {
			entry = item[:i]
		} else {
			entry = item
		}
		if entry != "" {
			out = append(out, entry)
		}
	}
	return out
}

// projectLintCommands is the project's declared lint commands, read from `.flow/project.md`'s ## lint
// through `scripts/flow-guard project-get` — the reader every /flow phase uses, so the rendered block
// and the commands the pipeline runs cannot drift. Dies when the section is absent (exit 1),
// unreadable (any other exit), or carries no command line inside a fence.
func (s *installer) projectLintCommands(project, rule string) string {
	cmd := exec.Command(filepath.Join(s.repo, "scripts/flow-guard"), "project-get", project, "lint")
	cmd.Stderr = s.stderr
	out, err := cmd.Output()
	rc := 0
	if err != nil {
		rc = 127
		if ee, ok := err.(*exec.ExitError); ok {
			rc = ee.ExitCode()
		}
	}
	if rc == 1 {
		s.die("the project's resolved .flow/project.md carries no ## lint section for the placeholder\n"+
			"  in %s to render from. flow-guard project-get resolves HEAD's copy when the project\n"+
			"  sits in a git work tree, so a section that exists only uncommitted does not count:\n"+
			"  commit the ## lint section, or drop the rule from ## standards, then re-run.", rule)
	}
	if rc != 0 {
		s.die("cannot read the project's ## lint section (flow-guard project-get exit %d): the placeholder\n"+
			"  in %s has nothing safe to render from.", rc, rule)
	}
	var fenced []string
	fence := false
	for _, l := range lines(strings.TrimRight(string(out), "\n")) {
		if strings.HasPrefix(l, "```") {
			if fence {
				break
			}
			fence = true
			continue
		}
		if fence {
			fenced = append(fenced, l)
		}
	}
	blank := func(l string) bool { return strings.TrimLeft(l, " \t\n\v\f\r") == "" }
	for len(fenced) > 0 && blank(fenced[0]) {
		fenced = fenced[1:]
	}
	for len(fenced) > 0 && blank(fenced[len(fenced)-1]) {
		fenced = fenced[:len(fenced)-1]
	}
	commands := strings.TrimRight(strings.Join(fenced, "\n"), "\n")
	if commands == "" {
		s.die("the project's ## lint section carries no command lines inside a\n"+
			"  fenced block, so %s in %s has nothing to render.", lintCommandsPlaceholder, rule)
	}
	return commands
}

// installProjectStandards renders the shared rules this project opted into — its .flow/project.md
// `## standards` entries — into a managed block in <project>/CLAUDE.md. Opt-in rules are installed
// nowhere by path (the Kotlin standard's globs would match every Kotlin repo on the machine), so this
// generated block is how a project loads one. Only a bare `.mdc` filename of the shared library is
// rendered (skills/flow-contracts/project-configuration-standards.md); an always-on rule is listed and
// dropped, since it already reaches every session through the global block.
func (s *installer) installProjectStandards(project string) {
	projectMD := filepath.Join(project, ".flow/project.md")
	if !isRegular(projectMD) {
		return
	}
	before := s.skipped
	always := map[string]bool{}
	for _, r := range s.alwaysOnRules() {
		always[r] = true
	}
	raw, _ := os.ReadFile(projectMD)
	var selected, alreadyGlobal []string
	seen := map[string]bool{}
	for _, entry := range projectStandardsEntries(string(raw)) {
		if !strings.HasSuffix(entry, ".mdc") || strings.Contains(entry, "/") {
			continue
		}
		if !plainRuleName.MatchString(entry) {
			s.warn("%s names '%s' under ## standards, which is not a plain rule filename — SKIPPED", projectMD, entry)
			s.skipped++
			continue
		}
		if always[entry] {
			alreadyGlobal = append(alreadyGlobal, entry)
			continue
		}
		rules := filepath.Join(s.repo, "rules")
		if !isRegular(filepath.Join(rules, entry)) {
			s.warn("%s names '%s' under ## standards, but %s/%s does not exist — SKIPPED, not rendered", projectMD, entry, rules, entry)
			s.skipped++
			continue
		}
		if !seen[entry] {
			seen[entry] = true
			selected = append(selected, entry)
		}
	}
	if len(selected) == 0 {
		// Writing an empty block would create a CLAUDE.md in a project that never asked for one.
		if s.skipped != before {
			s.finishBanner("Project standards", before)
		}
		return
	}
	s.say("")
	s.info("Rendering opt-in standards into %s/CLAUDE.md (from .flow/project.md)", project)
	for _, r := range selected {
		fmt.Fprintf(s.stdout, "  ✓ %s\n", r)
	}
	for _, r := range alreadyGlobal {
		fmt.Fprintf(s.stdout, "  – %s is always-on — it already reaches every session through the global block\n", r)
	}
	// All-or-nothing: the lint payload, every rule body and the target are checked before the
	// first write.
	s.lintCommands = ""
	for _, r := range selected {
		if b, _ := os.ReadFile(filepath.Join(s.repo, "rules", r)); bytes.Contains(b, []byte(lintCommandsPlaceholder)) {
			s.lintCommands = s.projectLintCommands(project, r)
			break
		}
	}
	s.renderManagedBlock(selected...)
	s.preflightManagedBlock(filepath.Join(project, "CLAUDE.md"))
	s.installManagedBlock(filepath.Join(project, "CLAUDE.md"), selected...)
	s.finishBanner("Project standards", before)
}

// --- global ---

// installScriptShims writes the one exec shim, flow-guard, into bin (~/.local/bin, already on PATH),
// so the `flow-guard <name>` the skills cite resolves onto scripts/flow-guard, the bootstrap every
// guard runs through. A shim, not a symlink: exec keeps the bootstrap's own path, which it derives
// its checkout from. Every marked shim is removed first (so a per-name .sh shim an earlier install
// wrote goes), and a user's own file in the shim's place is SKIPPED, never touched.
func (s *installer) installScriptShims(bin string) {
	// ponytail: the exec target is single-quoted, so a checkout path holding ' is refused rather
	// than escaped; escape it if such a checkout ever matters.
	if strings.Contains(s.repo, "'") {
		s.die("SCRIPT_DIR contains a single quote (%s) — cannot write script shims", s.repo)
	}
	s.mkdirAll(bin)
	for _, f := range glob(bin) {
		if fi, err := os.Lstat(f); err != nil || !fi.Mode().IsRegular() {
			continue
		}
		if b, err := os.ReadFile(f); err == nil && bytes.HasPrefix(b, []byte("#!/bin/sh\n"+shimMarker+"\n")) {
			_ = os.Remove(f)
		}
	}
	shim := filepath.Join(bin, "flow-guard")
	if _, err := os.Lstat(shim); err == nil {
		s.warn("%s already exists and is not a flow shim — SKIPPED, no shim written", shim)
		s.skipped++
		return
	}
	content := fmt.Sprintf("#!/bin/sh\n%s\nexec '%s' \"$@\"\n", shimMarker, filepath.Join(s.repo, "scripts/flow-guard"))
	if err := os.WriteFile(shim, []byte(content), 0o666); err != nil {
		s.die("cannot write %s: %v", shim, err)
	}
	if err := os.Chmod(shim, 0o755); err != nil {
		s.die("chmod: %s: %v", shim, err)
	}
}

func (s *installer) installAntigravity(home string) {
	if home == "" {
		s.die("HOME must be set")
	}
	before := s.skipped
	agDir := filepath.Join(home, ".gemini/config")
	managed := filepath.Join(agDir, "AGENTS.md")
	hooksJSON := filepath.Join(agDir, "hooks.json")
	s.info("Setting up flow for Antigravity under %s", agDir)

	prevRulesDir := s.fullRulesDir
	s.fullRulesDir = "~/.gemini/config/rules-full"
	defer func() { s.fullRulesDir = prevRulesDir }()

	// PREFLIGHT — refuse before writing the first symlink.
	s.renderManagedBlock()
	s.preflightManagedBlock(managed)
	if err := checkAntigravityHooksJSON(hooksJSON); err != nil {
		s.die("%v", err)
	}

	s.installSkills(filepath.Join(agDir, "skills"))
	s.installRulesClaude(filepath.Join(agDir, "rules-full"))
	s.installAntigravityHooks(agDir)
	s.installManagedBlock(managed)
	s.say("")
	s.finishBanner("Antigravity", before)
	s.say(
		"   Skills → "+agDir+"/skills/",
		"   Rules  → the managed block in "+managed,
		"            Full texts → "+agDir+"/rules-full/",
		"   Hooks  → "+agDir+"/hooks/ + "+hooksJSON,
		"",
		"   Source → "+s.repo,
	)
}

func (s *installer) installClaudeCodeGlobal(home string, register bool) {
	if home == "" {
		s.die("HOME must be set")
	}
	before := s.skipped
	managed := filepath.Join(home, ".claude/CLAUDE.md")
	settings := filepath.Join(home, ".claude/settings.json")
	s.info("Setting up flow for Claude Code under %s", home)

	s.renderManagedBlock()
	s.preflightManagedBlock(managed)
	if register {
		if err := checkSettings(settings); err != nil {
			s.die("%v", err)
		}
	}

	s.installClaudeCodeGlobalFiles(home, register)
	s.say("")
	s.finishBanner("Claude Code", before)
	s.claudeCodeGlobalSummary(home)
}

func (s *installer) installClaudeCodeGlobalFiles(home string, register bool) {
	managed := filepath.Join(home, ".claude/CLAUDE.md")
	s.installSkills(filepath.Join(home, ".claude/skills"))
	s.installMods(filepath.Join(home, ".claude/skills"))
	s.installCommands(filepath.Join(home, ".claude/commands"))
	s.installAgents(filepath.Join(home, ".claude/agents"))
	// The links go in BEFORE the block, so a `Full rule:` pointer is never written to a path that
	// does not exist yet.
	s.installRulesClaude(filepath.Join(home, ".claude/rules"))
	s.installHooks(filepath.Join(home, ".claude"), register)
	s.installScriptShims(filepath.Join(home, ".local/bin"))
	s.installManagedBlock(managed)
}

func (s *installer) claudeCodeGlobalSummary(home string) {
	s.say(
		"   Skills   → "+home+"/.claude/skills/",
		"   Mods     → "+home+"/.claude/skills/ (Claude Code function-hooks plugins)",
		"   Commands → "+home+"/.claude/commands/",
		"   Agents   → "+home+"/.claude/agents/",
		"   Scripts  → "+home+"/.local/bin/",
		"   Rules    → the managed block in "+home+"/.claude/CLAUDE.md",
		"              Full texts → "+home+"/.claude/rules/ (global.md, agent-baseline.md).",
		"              Same source, one link each, no copies.",
		"   Hooks    → "+home+"/.claude/hooks/ — installed, but registered only if",
		"              settings.json already names them (see any warning above).",
		"   Subagents inherit NO rules. Every dispatch must carry the two-sentence pointer to",
		"   "+home+"/.claude/rules/agent-baseline.md — that file is the whole rule set for a",
		"   dispatched agent, and it propagates itself to any depth.",
		"   Opt-in rules (e.g. kotlin-backend-development-standard) are NOT installed globally.",
		"   A project adopts one by naming it under ## standards in its own .flow/project.md;",
		"   run './setup.sh <harness> /path/to/that/project' to render it into that project's",
		"   own CLAUDE.md. This mode never writes project files.",
		"",
		"   Source   → "+s.repo,
		"   Every link above points back into that directory, so global agent behavior",
		"   follows whatever is checked out there. Install from a stable main checkout —",
		"   from a git worktree or feature branch the links break when it is removed.",
	)
}

func (s *installer) installGlobal(home string, register bool) {
	if home == "" {
		s.die("HOME must be set")
	}
	before := s.skipped
	managed := filepath.Join(home, ".claude/CLAUDE.md")
	settings := filepath.Join(home, ".claude/settings.json")
	agDir := filepath.Join(home, ".gemini/config")
	agManaged := filepath.Join(agDir, "AGENTS.md")
	agHooksJSON := filepath.Join(agDir, "hooks.json")
	s.info("Setting up flow globally under %s", home)

	// PREFLIGHT — everything that can refuse this run refuses BEFORE the first symlink, so no
	// harness ever picks up a rule whose managed block or hooks config was refused.
	s.renderManagedBlock()
	s.preflightManagedBlock(managed)
	if register {
		if err := checkSettings(settings); err != nil {
			s.die("%v", err)
		}
	}
	s.preflightManagedBlock(agManaged)
	if err := checkAntigravityHooksJSON(agHooksJSON); err != nil {
		s.die("%v", err)
	}

	s.installClaudeCodeGlobalFiles(home, register)
	s.say("")
	s.installAntigravity(home)
	s.say("")
	s.finishBanner("Global", before)
	s.claudeCodeGlobalSummary(home)
}

// brailleFrames is the 8-dot Braille spinner (matches Antigravity's loader).
var brailleFrames = []string{"⣾", "⣽", "⣻", "⢿", "⡿", "⣟", "⣯", "⣷"}

const (
	ansiReset  = "\033[0m"
	ansiBold   = "\033[1m"
	ansiDim    = "\033[2m"
	ansiGreen  = "\033[32m"
	ansiYellow = "\033[33m"
	ansiCyan   = "\033[36m"
	ansiClear  = "\r\033[K"
)

func isTTYWriter(w io.Writer, getenv func(string) string) bool {
	if getenv("NO_COLOR") != "" || getenv("TERM") == "dumb" {
		return false
	}
	f, ok := w.(*os.File)
	if !ok {
		return false
	}
	fi, err := f.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}

// spin runs fn while animating the Braille loader on s.stdout when attached to a TTY.
// When not a TTY, fn runs directly with no escape sequences emitted.
func (s *installer) spin(label string, fn func()) {
	if !s.tty {
		fn()
		return
	}
	stop := make(chan struct{})
	done := make(chan struct{})
	go runSpinner(s.stdout, label, 80*time.Millisecond, stop, done)
	defer func() {
		close(stop)
		<-done
	}()
	fn()
}

func runSpinner(w io.Writer, label string, interval time.Duration, stop <-chan struct{}, done chan<- struct{}) {
	defer close(done)
	tick := time.NewTicker(interval)
	defer tick.Stop()
	i := 0
	render := func() {
		fmt.Fprintf(w, "%s%s%s%s %s", ansiClear, ansiCyan, brailleFrames[i%len(brailleFrames)], ansiReset, label)
		i++
	}
	render()
	for {
		select {
		case <-stop:
			fmt.Fprint(w, ansiClear)
			return
		case <-tick.C:
			render()
		}
	}
}

// hookReg is one registration a check's snippet describes: a command entry under event, in a
// group carrying matcher ("" for none), with timeout (0 for none).
type hookReg struct {
	event, matcher string
	timeout        int
}

// hookCheck is one registration check: identifier is what a registered entry's command (or, for
// the permission, the allow list) contains; warning lines name the settings file as {settings}.
type hookCheck struct {
	identifier, label string
	warning           []string
	snippet           string
	permission        string    // a permissions.allow entry, for the one check that is not a hook
	regs              []hookReg // the hook entries the snippet registers
}

func hookCommand(name string) string {
	return `"$HOME/.claude/hooks/flow-guard-hook" hook ` + name + " || true"
}

// removedHooks are hook names flow-guard-hook no longer has: --register-hooks removes their
// registrations, and flow-guard-hook lets any event through that still names one.
var removedHooks = []string{"enforce-agent-baseline", "enforce-loop-dispatch", "flow-active-change",
	"flow-session-activity", "flow-skill-load", "await-own-agents"}

var hookChecks = func() []hookCheck {
	return []hookCheck{
		{identifier: "flow-guard sync-base-behind", label: "sync-base-behind-permission",
			warning: []string{
				"  ⚠ The base-sync permission is not allowed, so the auto-mode classifier can stall /flow at",
				"    implementation start. Add this to \"permissions.allow\" in {settings}:"},
			snippet: `
    "Bash(flow-guard sync-base-behind *)"`,
			permission: "Bash(flow-guard sync-base-behind *)"},
		{identifier: "dispatch-tracker", label: "dispatch-tracker",
			warning: []string{
				"  ⚠ The dispatch-tracker hook is installed but NOT registered, so nothing yet enforces",
				"    that subagent dispatches carry the rules, nor records their rows. Add this to \"hooks\" in {settings}:"},
			snippet: `
    "PreToolUse": [
      {
        "matcher": "Agent|Task",
        "hooks": [
          { "type": "command", "command": "\"$HOME/.claude/hooks/flow-guard-hook\" hook dispatch-tracker || true", "timeout": 300 }
        ]
      }
    ],
    "SubagentStop": [
      {
        "hooks": [
          { "type": "command", "command": "\"$HOME/.claude/hooks/flow-guard-hook\" hook dispatch-tracker || true", "timeout": 300 }
        ]
      }
    ]`,
			regs: []hookReg{{event: "PreToolUse", matcher: "Agent|Task", timeout: 300}, {event: "SubagentStop", timeout: 300}}},
		{identifier: "block-unsafe-commands", label: "block-unsafe-commands",
			warning: []string{
				"  ⚠ The block-unsafe-commands hook is installed but NOT registered, so nothing yet stops",
				"    an agent editing, staging or committing in a main checkout on its default branch.",
				"    Add this entry to \"PreToolUse\" in {settings}:"},
			snippet: `
      {
        "matcher": "Edit|Write|MultiEdit|NotebookEdit|Bash",
        "hooks": [
          { "type": "command", "command": "\"$HOME/.claude/hooks/flow-guard-hook\" hook block-unsafe-commands || true", "timeout": 300 }
        ]
      }`,
			regs: []hookReg{{event: "PreToolUse", matcher: "Edit|Write|MultiEdit|NotebookEdit|Bash", timeout: 300}}},
	}
}()

// installHooks builds the hook binary into <claudeDir>/hooks and checks each registration in
// settings.json, printing the snippet for any it lacks. settings.json is the user's own file, so it
// is edited only on --register-hooks, which merges the registrations in first (and the checks then
// print nothing).
func (s *installer) installHooks(claudeDir string, register bool) {
	s.info("Installing hooks into %s/hooks", claudeDir)
	s.mkdirAll(filepath.Join(claudeDir, "hooks"))
	s.pruneStaleLinks(filepath.Join(claudeDir, "hooks"))
	s.installHookBinary(filepath.Join(claudeDir, "hooks/flow-guard-hook"))
	settings := filepath.Join(claudeDir, "settings.json")
	if register {
		if err := registerHooks(settings, s.stdout); err != nil {
			s.die("%v", err)
		}
	}
	for _, c := range hookChecks {
		s.warnUnregisteredHook(settings, c)
	}
}

// installHookBinary builds cmd/flow-guard-hook from this checkout to dest, the binary every
// registration runs directly as `"<dest>" hook <name> || true` — one Go start per tool call, where
// scripts/flow-guard would add the bash bootstrap and its source hashing. It is built only from the
// main checkout this installer runs in, and every landing there is followed by this reinstall, so it
// needs no staleness check. The checkout is baked in with -ldflags -X (builtRepoRoot,
// stats/cmd/flow-guard-hook/main.go), standing in for the bootstrap's FLOW_GUARD_REPO_ROOT. The build
// goes to a pid-named file renamed into place, so a hook never execs a half-written binary; GOOS,
// GOARCH and GOFLAGS are removed, as the bootstrap removes them. `|| true` keeps a registration
// fail-open when dest is missing or dies; a failed build warns and leaves any earlier binary.
func (s *installer) installHookBinary(dest string) {
	if _, err := exec.LookPath("go"); err != nil {
		s.warn("no go on PATH — %s not built, so every hook registered on it lets its event through", dest)
		s.skipped++
		return
	}
	tmp := fmt.Sprintf("%s.%d", dest, os.Getpid())
	var buildErr error
	var buildOut bytes.Buffer
	s.spin("Building "+filepath.Base(dest)+"...", func() {
		cmd := exec.Command("go", "build", "-ldflags", "-X 'main.builtRepoRoot="+s.repo+"'", "-o", tmp, "./cmd/flow-guard-hook")
		cmd.Dir = filepath.Join(s.repo, "stats")
		cmd.Env = withoutEnv(os.Environ(), "GOOS", "GOARCH", "GOFLAGS")
		if s.tty {
			cmd.Stdout, cmd.Stderr = &buildOut, &buildOut
		} else {
			cmd.Stdout, cmd.Stderr = s.stdout, s.stderr
		}
		buildErr = cmd.Run()
	})
	if buildErr == nil {
		if err := os.Rename(tmp, dest); err == nil {
			s.info("Built %s", dest)
			return
		}
	}
	if s.tty && buildOut.Len() > 0 {
		_, _ = s.stderr.Write(buildOut.Bytes())
	}
	_ = os.Remove(tmp)
	s.warn("could not build %s from %s/stats — every hook registered on it lets its event through", dest, s.repo)
	s.skipped++
}

func withoutEnv(env []string, names ...string) []string {
	var out []string
next:
	for _, kv := range env {
		for _, n := range names {
			if strings.HasPrefix(kv, n+"=") {
				continue next
			}
		}
		out = append(out, kv)
	}
	return out
}

var snippetTimeout = regexp.MustCompile(`"timeout": *([0-9]+)`)

// warnUnregisteredHook prints a blank line, the check's warning lines, its snippet and a blank line
// when config does not name its identifier (a missing config included). A snippet pinning
// `"timeout": N` also pins the registered entry's timeout: when no command entry naming the
// identifier carries exactly N, the timeout warning and the snippet are printed instead, since a
// harness default below the hook's own budget kills it mid-check. A registered hook prints nothing,
// and "unregistered" never fails the install: the printed snippet is the user's whole remedy.
func (s *installer) warnUnregisteredHook(config string, c hookCheck) {
	warning := c.warning
	if isRegular(config) {
		b, err := os.ReadFile(config)
		if err != nil {
			s.die("cannot read %s while checking it for the %s hook (%v).\n"+
				"  Its answer decides whether the hook is registered, and guessing 'no' or 'yes'\n"+
				"  would print the wrong remedy.", config, c.label, err)
		}
		if bytes.Contains(b, []byte(c.identifier)) {
			m := snippetTimeout.FindStringSubmatch(c.snippet)
			if m == nil {
				return
			}
			want, _ := strconv.ParseFloat(m[1], 64)
			if v, err := decodeJSON(b); err == nil && hasTimeout(v, c.identifier, want) {
				return
			}
			warning = []string{
				fmt.Sprintf("  ⚠ The %s hook is registered in %s without \"timeout\": %s,", c.label, config, m[1]),
				"    so the harness may kill it mid-check. Register it as:"}
		}
	}
	fmt.Fprintln(s.stdout)
	for _, l := range warning {
		fmt.Fprintln(s.stdout, strings.ReplaceAll(l, "{settings}", config))
	}
	fmt.Fprintf(s.stdout, "%s\n\n", c.snippet)
}

// hasTimeout reports whether any object anywhere in v whose "command" names identifier carries
// "timeout" equal to want.
func hasTimeout(v any, identifier string, want float64) bool {
	switch v := v.(type) {
	case *jsonObject:
		if cmd, ok := v.vals["command"]; ok && strings.Contains(fmt.Sprint(cmd), identifier) {
			if n, ok := v.vals["timeout"].(json.Number); ok {
				if f, err := n.Float64(); err == nil && f == want {
					return true
				}
			}
		}
		for _, k := range v.keys {
			if hasTimeout(v.vals[k], identifier, want) {
				return true
			}
		}
	case []any:
		for _, e := range v {
			if hasTimeout(e, identifier, want) {
				return true
			}
		}
	}
	return false
}

// --- --register-hooks ---

// checkSettings refuses a settings.json registerHooks could not merge into — before any install
// step runs, so a refusal leaves the whole home untouched. A missing file is fine.
func checkSettings(path string) error {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("cannot read %s: %v — --register-hooks refuses to merge into it", path, err)
	}
	if _, err := settingsRoot(b); err != nil {
		return fmt.Errorf("%s %v — --register-hooks refuses to rewrite it. Fix the file and re-run; it was not modified", path, err)
	}
	return nil
}

// settingsRoot decodes settings.json, requiring an object whose "hooks" (an object of arrays) and
// "permissions.allow" (an array) have the shapes a merge appends to.
func settingsRoot(b []byte) (*jsonObject, error) {
	v, err := decodeJSON(b)
	if err != nil {
		return nil, fmt.Errorf("is not valid JSON (%v)", err)
	}
	root, ok := v.(*jsonObject)
	if !ok {
		return nil, errors.New("is not a JSON object")
	}
	if h, ok := root.vals["hooks"]; ok {
		hooks, ok := h.(*jsonObject)
		if !ok {
			return nil, errors.New(`has a "hooks" that is not an object`)
		}
		for _, k := range hooks.keys {
			if _, ok := hooks.vals[k].([]any); !ok {
				return nil, fmt.Errorf(`has a "hooks.%s" that is not an array`, k)
			}
		}
	}
	if p, ok := root.vals["permissions"]; ok {
		perms, ok := p.(*jsonObject)
		if !ok {
			return nil, errors.New(`has a "permissions" that is not an object`)
		}
		if a, ok := perms.vals["allow"]; ok {
			if _, ok := a.([]any); !ok {
				return nil, errors.New(`has a "permissions.allow" that is not an array`)
			}
		}
	}
	return root, nil
}

// registerHooks merges every registration of hookChecks into the settings file at path, printing
// one line per registration. A hook entry counts as present when an object under its event names
// the hook in its "command" (its timeout is set when the registration pins one it lacks); the
// permission when permissions.allow holds it. Everything else in the file — every foreign key and
// hook, and their order — is kept. Nothing changed: nothing written. A change: a timestamped copy
// of the file first, then a temp file in the same directory, re-read and checked, renamed into
// place. A symlinked settings.json is written through to its target.
func registerHooks(path string, out io.Writer) error {
	if real, err := filepath.EvalSymlinks(path); err == nil {
		path = real
	}
	b, err := os.ReadFile(path)
	existed := err == nil
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("cannot read %s: %v — --register-hooks refuses to merge into it", path, err)
	}
	root := &jsonObject{vals: map[string]any{}}
	if existed {
		if root, err = settingsRoot(b); err != nil {
			return fmt.Errorf("%s %v — --register-hooks refuses to rewrite it. Fix the file and re-run; it was not modified", path, err)
		}
	}
	fmt.Fprintf(out, "→ Registering hooks in %s\n", path)
	changed := mergeRegistrations(root, out)
	if !changed {
		return nil
	}
	mode := os.FileMode(0o644)
	if existed {
		fi, err := os.Stat(path)
		if err != nil {
			return err
		}
		mode = fi.Mode().Perm()
		backup := path + "." + time.Now().Format("20060102-150405") + ".bak"
		if err := os.WriteFile(backup, b, mode); err != nil {
			return fmt.Errorf("cannot back %s up to %s: %v — not modified", path, backup, err)
		}
		fmt.Fprintf(out, "  ✓ previous copy kept at %s\n", backup)
	}
	var enc bytes.Buffer
	encodeJSON(&enc, root, "")
	enc.WriteString("\n")
	check, err := settingsRoot(enc.Bytes())
	if err != nil || mergeRegistrations(check, io.Discard) {
		return fmt.Errorf("the merged %s did not read back as written (%v) — not modified", path, err)
	}
	tmp := filepath.Join(filepath.Dir(path), fmt.Sprintf(".%s.tmp.%d", filepath.Base(path), os.Getpid()))
	defer os.Remove(tmp)
	if err := os.WriteFile(tmp, enc.Bytes(), mode); err != nil {
		return fmt.Errorf("cannot write %s: %v — %s not modified", tmp, err, path)
	}
	if err := os.Chmod(tmp, mode); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return fmt.Errorf("cannot rename %s onto %s: %v — not modified", tmp, path, err)
	}
	return nil
}

// mergeRegistrations applies every registration to root, reporting each, and says whether any
// changed it.
func mergeRegistrations(root *jsonObject, out io.Writer) bool {
	changed := removeDeletedHooks(root, out)
	for _, c := range hookChecks {
		if c.permission != "" {
			perms := root.object("permissions")
			allow, _ := perms.vals["allow"].([]any)
			present := false
			for _, a := range allow {
				if a == c.permission {
					present = true
				}
			}
			if present {
				fmt.Fprintf(out, "  – permissions.allow %s already present\n", c.permission)
				continue
			}
			perms.set("allow", append(allow, c.permission))
			fmt.Fprintf(out, "  ✓ added permissions.allow %s\n", c.permission)
			changed = true
			continue
		}
		for _, r := range c.regs {
			hooks := root.object("hooks")
			groups, _ := hooks.vals[r.event].([]any)
			found := commandObjects(groups, c.identifier)
			switch {
			case len(found) == 0:
				entry := &jsonObject{}
				entry.set("type", "command")
				entry.set("command", hookCommand(c.identifier))
				if r.timeout > 0 {
					entry.set("timeout", json.Number(strconv.Itoa(r.timeout)))
				}
				group := &jsonObject{}
				if r.matcher != "" {
					group.set("matcher", r.matcher)
				}
				group.set("hooks", []any{entry})
				hooks.set(r.event, append(groups, group))
				fmt.Fprintf(out, "  ✓ added %s hook %s\n", r.event, c.identifier)
				changed = true
			case r.timeout > 0 && !hasTimeout(groups, c.identifier, float64(r.timeout)):
				for _, o := range found {
					o.set("timeout", json.Number(strconv.Itoa(r.timeout)))
				}
				fmt.Fprintf(out, "  ✓ set \"timeout\": %d on %s hook %s\n", r.timeout, r.event, c.identifier)
				changed = true
			default:
				fmt.Fprintf(out, "  – %s hook %s already present\n", r.event, c.identifier)
			}
		}
	}
	return changed
}

// removeDeletedHooks drops every hook entry naming a removedHooks name, then any group left with no
// entry and any event left with no group, reporting each removal; it says whether any was made.
func removeDeletedHooks(root *jsonObject, out io.Writer) bool {
	hooks, ok := root.vals["hooks"].(*jsonObject)
	if !ok {
		return false
	}
	changed := false
	for _, event := range slices.Clone(hooks.keys) {
		groups, isList := hooks.vals[event].([]any)
		if !isList {
			continue
		}
		kept := []any{}
		for _, g := range groups {
			group, ok := g.(*jsonObject)
			if !ok {
				kept = append(kept, g)
				continue
			}
			entries, isList := group.vals["hooks"].([]any)
			if !isList {
				kept = append(kept, g)
				continue
			}
			left := []any{}
			for _, e := range entries {
				if name := deletedHookName(e); name != "" {
					fmt.Fprintf(out, "  ✓ removed %s hook %s\n", event, name)
					changed = true
					continue
				}
				left = append(left, e)
			}
			if len(left) > 0 || len(entries) == 0 {
				group.set("hooks", left)
				kept = append(kept, group)
			}
		}
		if len(kept) == 0 && len(groups) > 0 {
			hooks.keys = slices.DeleteFunc(hooks.keys, func(k string) bool { return k == event })
			delete(hooks.vals, event)
			continue
		}
		hooks.vals[event] = kept
	}
	return changed
}

// deletedHookCommand is a flow-guard-hook registration's command, its hook name captured whole.
var deletedHookCommand = regexp.MustCompile(`flow-guard-hook"? hook ([a-z0-9-]+)(?:[\s"';|&]|$)`)

// deletedHookName is the removedHooks name entry's command runs, "" for any other entry.
func deletedHookName(entry any) string {
	o, ok := entry.(*jsonObject)
	if !ok {
		return ""
	}
	cmd, _ := o.vals["command"].(string)
	if m := deletedHookCommand.FindStringSubmatch(cmd); m != nil && slices.Contains(removedHooks, m[1]) {
		return m[1]
	}
	return ""
}

// commandObjects lists every object under v whose "command" names identifier.
func commandObjects(v any, identifier string) []*jsonObject {
	var out []*jsonObject
	switch v := v.(type) {
	case *jsonObject:
		if cmd, ok := v.vals["command"].(string); ok && strings.Contains(cmd, identifier) {
			out = append(out, v)
		}
		for _, k := range v.keys {
			out = append(out, commandObjects(v.vals[k], identifier)...)
		}
	case []any:
		for _, e := range v {
			out = append(out, commandObjects(e, identifier)...)
		}
	}
	return out
}

// --- order-keeping JSON: settings.json is the user's file, so a merge keeps its key order and
// writes every number exactly as it was read ---

type jsonObject struct {
	keys []string
	vals map[string]any
}

func (o *jsonObject) set(k string, v any) {
	if o.vals == nil {
		o.vals = map[string]any{}
	}
	if _, ok := o.vals[k]; !ok {
		o.keys = append(o.keys, k)
	}
	o.vals[k] = v
}

// object returns the object at key k, adding an empty one when absent.
func (o *jsonObject) object(k string) *jsonObject {
	if v, ok := o.vals[k].(*jsonObject); ok {
		return v
	}
	v := &jsonObject{vals: map[string]any{}}
	o.set(k, v)
	return v
}

func decodeJSON(b []byte) (any, error) {
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	v, err := decodeValue(d)
	if err != nil {
		return nil, err
	}
	if _, err := d.Token(); err != io.EOF {
		return nil, errors.New("trailing data after the top-level value")
	}
	return v, nil
}

func decodeValue(d *json.Decoder) (any, error) {
	t, err := d.Token()
	if err != nil {
		return nil, err
	}
	switch t {
	case json.Delim('{'):
		o := &jsonObject{vals: map[string]any{}}
		for d.More() {
			kt, err := d.Token()
			if err != nil {
				return nil, err
			}
			v, err := decodeValue(d)
			if err != nil {
				return nil, err
			}
			o.set(kt.(string), v)
		}
		_, err := d.Token()
		return o, err
	case json.Delim('['):
		a := []any{}
		for d.More() {
			v, err := decodeValue(d)
			if err != nil {
				return nil, err
			}
			a = append(a, v)
		}
		_, err := d.Token()
		return a, err
	}
	return t, nil
}

// encodeJSON writes v indented by two spaces, as Claude Code writes settings.json.
func encodeJSON(w *bytes.Buffer, v any, indent string) {
	inner := indent + "  "
	switch v := v.(type) {
	case *jsonObject:
		if len(v.keys) == 0 {
			w.WriteString("{}")
			return
		}
		w.WriteString("{\n")
		for i, k := range v.keys {
			w.WriteString(inner)
			encodeString(w, k)
			w.WriteString(": ")
			encodeJSON(w, v.vals[k], inner)
			if i < len(v.keys)-1 {
				w.WriteString(",")
			}
			w.WriteString("\n")
		}
		w.WriteString(indent + "}")
	case []any:
		if len(v) == 0 {
			w.WriteString("[]")
			return
		}
		w.WriteString("[\n")
		for i, e := range v {
			w.WriteString(inner)
			encodeJSON(w, e, inner)
			if i < len(v)-1 {
				w.WriteString(",")
			}
			w.WriteString("\n")
		}
		w.WriteString(indent + "]")
	case string:
		encodeString(w, v)
	case json.Number:
		w.WriteString(v.String())
	case bool:
		w.WriteString(strconv.FormatBool(v))
	case nil:
		w.WriteString("null")
	}
}

func encodeString(w *bytes.Buffer, s string) {
	e := json.NewEncoder(w)
	e.SetEscapeHTML(false)
	_ = e.Encode(s)
	w.Truncate(w.Len() - 1) // Encode's newline
}

// --- Antigravity hooks.json ---

func antigravityHookCommand(name string) string {
	return `"$HOME/.gemini/config/hooks/flow-guard-hook" hook ` + name + " || true"
}

// checkAntigravityHooksJSON validates an existing hooks.json before the installer writes anything.
func checkAntigravityHooksJSON(path string) error {
	if _, err := os.Lstat(path); os.IsNotExist(err) {
		return nil
	}
	if isDir(path) {
		return fmt.Errorf("%s is a directory, not a hooks.json file — move it aside and re-run", path)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("cannot read %s: %v", path, err)
	}
	if len(bytes.TrimSpace(b)) == 0 {
		return nil
	}
	var root map[string]any
	if err := json.Unmarshal(b, &root); err != nil || root == nil {
		return fmt.Errorf("%s is not a valid JSON object — fix it by hand and re-run", path)
	}
	return nil
}

// installAntigravityHooks builds flow-guard-hook into <agDir>/hooks and merges the flow-* hook
// registrations into <agDir>/hooks.json, preserving any user-defined hook keys already there.
func (s *installer) installAntigravityHooks(agDir string) {
	hooksDir := filepath.Join(agDir, "hooks")
	s.info("Installing Antigravity hooks into %s", hooksDir)
	s.mkdirAll(hooksDir)
	s.pruneStaleLinks(hooksDir)
	s.installHookBinary(filepath.Join(hooksDir, "flow-guard-hook"))
	hooksJSON := filepath.Join(agDir, "hooks.json")
	if err := mergeAntigravityHooksJSON(hooksJSON); err != nil {
		s.die("%v", err)
	}
	s.info("Updated Antigravity hook registrations in %s", hooksJSON)
}

func antigravityFlowHooks() map[string]any {
	handler := func(name string, timeout int) map[string]any {
		h := map[string]any{"type": "command", "command": antigravityHookCommand(name)}
		if timeout > 0 {
			h["timeout"] = timeout
		}
		return h
	}
	grouped := func(matcher, name string, timeout int) []any {
		return []any{map[string]any{"matcher": matcher, "hooks": []any{handler(name, timeout)}}}
	}
	return map[string]any{
		"flow-dispatch-tracker": map[string]any{
			"PreToolUse": grouped("invoke_subagent", "dispatch-tracker", 300),
		},
		"flow-block-unsafe-commands": map[string]any{
			"PreToolUse": grouped("edit_file|write_file|run_command", "block-unsafe-commands", 300),
		},
	}
}

// removedAntigravityHooks are the hooks.json keys of hooks flow-guard-hook no longer has.
var removedAntigravityHooks = []string{"flow-enforce-agent-baseline", "flow-enforce-loop-dispatch",
	"flow-active-change", "flow-session-activity", "flow-skill-load"}

func mergeAntigravityHooksJSON(path string) error {
	root := map[string]any{}
	if b, err := os.ReadFile(path); err == nil && len(bytes.TrimSpace(b)) > 0 {
		if err := json.Unmarshal(b, &root); err != nil || root == nil {
			return fmt.Errorf("%s is not a valid JSON object — fix it by hand and re-run", path)
		}
	} else if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("cannot read %s: %v", path, err)
	}
	for _, k := range removedAntigravityHooks {
		delete(root, k)
	}
	for k, v := range antigravityFlowHooks() {
		root[k] = v
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(root); err != nil {
		return fmt.Errorf("encode %s: %v", path, err)
	}
	tmp := fmt.Sprintf("%s.swap.%d", path, os.Getpid())
	defer os.Remove(tmp)
	if err := os.WriteFile(tmp, buf.Bytes(), 0o644); err != nil {
		return fmt.Errorf("write %s: %v", path, err)
	}
	if err := os.Rename(tmp, path); err != nil {
		return fmt.Errorf("rename %s: %v", path, err)
	}
	return nil
}
