package main

// `flow setup <global|antigravity> [--register-hooks]` — the installer behind setup.sh, which only
// builds this binary from its own checkout and execs it (FLOW_SETUP_REPO_ROOT names that checkout,
// FLOW_SETUP_ARGV0 the path setup.sh was invoked as).
//
//	./setup.sh global                         # user-level install (~/.claude + ~/.gemini/config)
//	./setup.sh global --register-hooks        # …and merge Claude Code hook registrations into settings.json
//	./setup.sh antigravity                    # Antigravity CLI user-level install only (~/.gemini/config)
//
// Exit 0 is a complete install; 1 is a refusal (an "ERROR:" line) or a run that SKIPPED an item.

import (
	"bytes"
	"debug/buildinfo"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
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
	"github.com/tweety53/agents/stats/internal/guard/core"
)

const (
	claudeMDBegin = "<!-- flow:begin -->"
	claudeMDEnd   = "<!-- flow:end -->"

	// shimMarker is the second line of every exec shim an earlier install wrote into ~/.local/bin;
	// only a file carrying it there is ever removed.
	shimMarker = "# flow script shim — written by setup.sh global; do not edit"
)

// setupDie is a refusal: runSetup prints it as an ERROR line and exits 1, as setup.sh's die did.
type setupDie string

type installer struct {
	repo            string
	exec            func(core.Call) core.Result // the git and go builds it runs
	isGuardBuild    func(path string) bool      // path is a flow-guard build; nil reads its buildinfo
	stdout, stderr  io.Writer
	skipped         int    // items that could not be linked; a skip is never a complete install
	rulesDisplayDir string // display path for rules pointers in the managed block (default ~/.claude/rules)
}

func (s *installer) die(format string, a ...any) { panic(setupDie(fmt.Sprintf(format, a...))) }
func (s *installer) info(format string, a ...any) {
	fmt.Fprintf(s.stdout, "→ %s\n", fmt.Sprintf(format, a...))
}
func (s *installer) warn(format string, a ...any) {
	fmt.Fprintf(s.stderr, "  ⚠ %s\n", fmt.Sprintf(format, a...))
}
func (s *installer) say(lines ...string) {
	for _, l := range lines {
		fmt.Fprintln(s.stdout, l)
	}
}

func runSetup(deps cmdDeps, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	s := &installer{
		repo:   getenv("FLOW_SETUP_REPO_ROOT"),
		exec:   deps.exec(),
		stdout: stdout,
		stderr: stderr,
	}
	return s.run(args, getenv)
}

// run is `flow setup args...` with s's repo, streams and seams.
func (s *installer) run(args []string, getenv func(string) string) (code int) {
	stdout, stderr := s.stdout, s.stderr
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
	// start-daemon is `make restart`'s start step (setup_daemon.go); it installs nothing, so it
	// needs no checkout.
	if len(args) > 0 && args[0] == "start-daemon" {
		return runStartDaemon(args[1:], getenv, stdout, stderr)
	}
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
	if len(pos) == 0 {
		s.die("Usage: %s global [--register-hooks] | antigravity | guard-binary", getenv("FLOW_SETUP_ARGV0"))
	}
	// guard-binary rebuilds ~/.local/bin/flow-guard alone: `make restart` runs it after every
	// landing, so the guard on PATH never lags the main checkout.
	if len(pos) == 1 && pos[0] == "guard-binary" {
		if getenv("HOME") == "" {
			s.die("HOME must be set")
		}
		// A binary baked from a linked worktree reads its skills from a deleted directory once
		// cleanup removes it; only the main checkout's restart installs one.
		if s.linkedWorktreeCommonDir() != "" {
			s.say(fmt.Sprintf("→ flow-guard not rebuilt: %s is a linked worktree; the main checkout's make restart installs it", s.repo))
			return 0
		}
		s.installGuardBinary(filepath.Join(getenv("HOME"), ".local/bin"))
		if s.skipped > 0 {
			return 1
		}
		return 0
	}
	if len(pos) > 1 {
		s.die("Unknown harness '%s'. Choose: global | antigravity (no project directory)", strings.Join(pos, " "))
	}
	if !isDir(filepath.Join(s.repo, "skills")) {
		s.die("skills/ directory not found at %s", filepath.Join(s.repo, "skills"))
	}
	switch pos[0] {
	case "global":
		s.refuseLinkedWorktreeIntoRealHome(getenv, "global")
		s.installGlobal(getenv("HOME"), register)
	case "antigravity":
		if register {
			s.die("--register-hooks applies to global only: antigravity writes hooks.json directly")
		}
		s.refuseLinkedWorktreeIntoRealHome(getenv, "antigravity")
		s.installAntigravity(getenv("HOME"), true)
	default:
		s.die("Unknown harness '%s'. Choose: global | antigravity (no project directory)", pos[0])
	}
	warnLegacyJournals(fallback.StateRoot(getenv), stderr)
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

// linkedWorktreeCommonDir is the main checkout's git common dir when s.repo is a linked worktree,
// "" for a main checkout or a directory git cannot read.
func (s *installer) linkedWorktreeCommonDir() string {
	common := s.exec(core.Call{Name: "git", Args: []string{"-C", s.repo, "rev-parse", "--path-format=absolute", "--git-common-dir"}})
	if common.Err != nil || common.Code != 0 {
		return ""
	}
	gitDir := s.exec(core.Call{Name: "git", Args: []string{"-C", s.repo, "rev-parse", "--absolute-git-dir"}})
	c := strings.TrimSpace(string(common.Stdout))
	if strings.TrimSpace(string(gitDir.Stdout)) == c {
		return ""
	}
	return c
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
	if c := s.linkedWorktreeCommonDir(); c != "" {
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
	fmt.Fprintf(s.stdout, "  ✓ symlinked %s\n", label)
}

// finishBanner closes an install mode. A run that skipped an item is not a complete install and
// must not look like one; the count is taken since the baseline so each mode reports its own skips.
func (s *installer) finishBanner(label string, before int) {
	if n := s.skipped - before; n > 0 {
		fmt.Fprintf(s.stdout, "⚠ %s setup completed with %d skipped — see the warnings above. Those items are NOT installed.\n", label, n)
	} else {
		fmt.Fprintf(s.stdout, "✅ %s setup complete.\n", label)
	}
}

var alwaysApplyTrue = regexp.MustCompile(`^alwaysApply:[ \t\n\v\f\r]*true[ \t\n\v\f\r]*$`)

// alwaysOnRules names the rules that apply to every project: those whose leading frontmatter
// declares `alwaysApply: true`. Every other rule is installed nowhere.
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

// renderManagedBlock renders the always-on rules as the managed block's content: each rule's core
// excerpt plus a `Full rule:` pointer.
//
// It refuses a rule body carrying a delimiter on a line of its own: inlined, it would make the next
// run count two begins and die on a file the installer itself corrupted. It refuses an unbalanced
// core marker, which would render the wrong amount of text into every block.
func (s *installer) renderManagedBlock() string {
	var b strings.Builder
	b.WriteString(claudeMDBegin + "\n")
	b.WriteString("<!-- Generated by agents/setup.sh global. Do not edit inside this block: it is\n" +
		"     rewritten on every install. Put your own notes outside the delimiters. -->\n")
	for _, name := range s.alwaysOnRules() {
		file := filepath.Join(s.repo, "rules", name)
		if !isRegular(file) {
			continue
		}
		raw, _ := os.ReadFile(file)
		body := stripFrontmatter(string(raw))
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
		rulesDir := s.rulesDisplayDir
		if rulesDir == "" {
			rulesDir = "~/.claude/rules"
		}
		for _, l := range strings.Split(body, "\n") {
			l = strings.TrimSuffix(l, "\r")
			if open && l == "<!-- /core -->" {
				break
			}
			if l == "<!-- core -->" || l == "<!-- /core -->" {
				continue
			}
			if l == "<!-- include: agent-baseline.md -->" {
				if base, err := os.ReadFile(filepath.Join(s.repo, "rules", "agent-baseline.md")); err == nil {
					inRules := false
					for _, bl := range strings.Split(string(base), "\n") {
						bl = strings.TrimSuffix(bl, "\r")
						if bl == "## Rules" {
							inRules = true
							continue
						}
						if inRules && strings.HasPrefix(bl, "## ") {
							break
						}
						if inRules && strings.TrimSpace(bl) != "" {
							b.WriteString(bl + "\n")
						}
					}
				}
				continue
			}
			if rulesDir != "~/.claude/rules" {
				l = strings.ReplaceAll(l, "~/.claude/rules/", rulesDir+"/")
			}
			b.WriteString(l + "\n")
		}
		if open {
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
func (s *installer) installManagedBlock(target string) {
	s.preflightManagedBlock(target)
	s.mkdirAll(filepath.Dir(target))
	block := s.renderManagedBlock()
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

// --- global ---

// guardPkg is the package the `flow-guard` on PATH is built from; an install overwrites a
// ~/.local/bin/flow-guard only when its build info names it.
const guardPkg = "github.com/tweety53/agents/stats/cmd/flow-guard"

// installGuardBinary builds cmd/flow-guard into bin (~/.local/bin, already on PATH), so the
// `flow-guard <name>` the skills cite resolves onto the binary built from this checkout, refreshed
// by every reinstall. Every exec shim an earlier install wrote (shimMarker) is removed first, and a
// file in the binary's place that is not a flow-guard build is SKIPPED, never touched.
func (s *installer) installGuardBinary(bin string) {
	s.mkdirAll(bin)
	for _, f := range glob(bin) {
		if fi, err := os.Lstat(f); err != nil || !fi.Mode().IsRegular() {
			continue
		}
		if b, err := os.ReadFile(f); err == nil && bytes.HasPrefix(b, []byte("#!/bin/sh\n"+shimMarker+"\n")) {
			_ = os.Remove(f)
		}
	}
	dest := filepath.Join(bin, "flow-guard")
	if _, err := os.Lstat(dest); err == nil {
		if !s.guardBuild(dest) {
			s.warn("%s already exists and is not a flow-guard build — SKIPPED, not rebuilt", dest)
			s.skipped++
			return
		}
	}
	s.goBuild(dest, "./cmd/flow-guard", "no `flow-guard <name>` the skills cite runs")
}

// guardBuild reports whether path is a flow-guard build, through s.isGuardBuild when set.
func (s *installer) guardBuild(path string) bool {
	if s.isGuardBuild != nil {
		return s.isGuardBuild(path)
	}
	info, err := buildinfo.ReadFile(path)
	return err == nil && info.Path == guardPkg
}

func (s *installer) installGlobal(home string, register bool) {
	if home == "" {
		s.die("HOME must be set")
	}
	before := s.skipped
	managed := filepath.Join(home, ".claude/CLAUDE.md")
	settings := filepath.Join(home, ".claude/settings.json")
	s.info("Setting up flow for Claude Code under %s", home)

	// PREFLIGHT — everything that can refuse this run refuses BEFORE the first symlink.
	s.renderManagedBlock()
	s.preflightManagedBlock(managed)
	agDir := filepath.Join(home, ".gemini/config")
	s.preflightManagedBlock(filepath.Join(agDir, "AGENTS.md"))
	if err := checkAntigravityHooksJSON(filepath.Join(agDir, "hooks.json")); err != nil {
		s.die("%v", err)
	}
	if register {
		if err := checkSettings(settings); err != nil {
			s.die("%v", err)
		}
	}

	s.installSkills(filepath.Join(home, ".claude/skills"))
	s.installMods(filepath.Join(home, ".claude/skills"))
	s.installCommands(filepath.Join(home, ".claude/commands"))
	s.installAgents(filepath.Join(home, ".claude/agents"))
	// The links go in BEFORE the block, so a `Full rule:` pointer is never written to a path that
	// does not exist yet.
	s.installRulesClaude(filepath.Join(home, ".claude/rules"))
	s.installHooks(filepath.Join(home, ".claude"), register)
	s.installGuardBinary(filepath.Join(home, ".local/bin"))
	s.installManagedBlock(managed)
	s.installAntigravity(home, false)
	s.say("")
	s.finishBanner("Global", before)
	s.say(
		"   Claude Code:",
		"     Skills   → "+home+"/.claude/skills/",
		"     Mods     → "+home+"/.claude/skills/ (Claude Code function-hooks plugins)",
		"     Commands → "+home+"/.claude/commands/",
		"     Agents   → "+home+"/.claude/agents/",
		"     Rules    → the managed block in "+managed,
		"                Full texts → "+home+"/.claude/rules/ (global.md, agent-baseline.md).",
		"     Hooks    → "+home+"/.claude/hooks/ — registered only if settings.json names them.",
		"   Antigravity CLI:",
		"     Skills   → "+agDir+"/skills/ (also registers /flow and /flow-interactive slash commands)",
		"     Rules    → the managed block in "+filepath.Join(agDir, "AGENTS.md"),
		"                Full texts → "+agDir+"/rules/ (global.md, agent-baseline.md).",
		"     Hooks    → "+agDir+"/hooks/flow-guard-hook + "+filepath.Join(agDir, "hooks.json"),
		"   Scripts  → "+home+"/.local/bin/flow-guard",
		"   Source   → "+s.repo,
		"   Every link above points back into that directory, so global agent behavior",
		"   follows whatever is checked out there. Install from a stable main checkout —",
		"   from a git worktree or feature branch the links break when it is removed.",
	)
}

// installAntigravity installs skills (which Antigravity CLI also exposes as slash commands),
// rules (AGENTS.md + rules/), and hooks (hooks/flow-guard-hook + hooks.json) under ~/.gemini/config.
// When standalone is true (`./setup.sh antigravity`), it also installs ~/.local/bin/flow-guard and
// prints its own completion banner.
func (s *installer) installAntigravity(home string, standalone bool) {
	if home == "" {
		s.die("HOME must be set")
	}
	before := s.skipped
	agDir := filepath.Join(home, ".gemini/config")
	managed := filepath.Join(agDir, "AGENTS.md")
	hooksJSON := filepath.Join(agDir, "hooks.json")
	s.info("Setting up flow for Antigravity CLI under %s", agDir)

	prevRulesDir := s.rulesDisplayDir
	s.rulesDisplayDir = "~/.gemini/config/rules"
	defer func() { s.rulesDisplayDir = prevRulesDir }()

	if standalone {
		s.renderManagedBlock()
		s.preflightManagedBlock(managed)
		if err := checkAntigravityHooksJSON(hooksJSON); err != nil {
			s.die("%v", err)
		}
	}

	s.installSkills(filepath.Join(agDir, "skills"))
	s.installRulesClaude(filepath.Join(agDir, "rules"))
	s.installAntigravityHooks(agDir)
	if standalone {
		s.installGuardBinary(filepath.Join(home, ".local/bin"))
	}
	s.installManagedBlock(managed)

	if standalone {
		s.say("")
		s.finishBanner("Antigravity CLI", before)
		s.say(
			"   Skills   → "+agDir+"/skills/ (also registers /flow and /flow-interactive slash commands)",
			"   Rules    → the managed block in "+managed,
			"              Full texts → "+agDir+"/rules/ (global.md, agent-baseline.md).",
			"   Hooks    → "+agDir+"/hooks/flow-guard-hook + "+hooksJSON,
			"   Scripts  → "+home+"/.local/bin/flow-guard",
			"   Source   → "+s.repo,
		)
	}
}

func antigravityHookCommand(name string) string {
	return `"$HOME/.gemini/config/hooks/flow-guard-hook" hook ` + name + " || true"
}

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

func (s *installer) installAntigravityHooks(agDir string) {
	hooksDir := filepath.Join(agDir, "hooks")
	s.info("Installing Antigravity CLI hooks into %s", hooksDir)
	s.mkdirAll(hooksDir)
	s.pruneStaleLinks(hooksDir)
	s.goBuild(filepath.Join(hooksDir, "flow-guard-hook"), "./cmd/flow-guard-hook", "every hook registered on it lets its event through")
	hooksJSON := filepath.Join(agDir, "hooks.json")
	if err := mergeAntigravityHooksJSON(hooksJSON); err != nil {
		s.die("%v", err)
	}
	s.info("Updated Antigravity CLI hook registrations in %s", hooksJSON)
}

func antigravityFlowHooks() map[string]any {
	grouped := func(matcher, name string) []any {
		return []any{map[string]any{
			"matcher": matcher,
			"hooks": []any{map[string]any{
				"type":    "command",
				"command": antigravityHookCommand(name),
				"timeout": 300,
			}},
		}}
	}
	return map[string]any{
		"flow-dispatch-tracker": map[string]any{
			"PreToolUse": grouped("invoke_subagent", "dispatch-tracker"),
		},
		"flow-block-unsafe-commands": map[string]any{
			"PreToolUse": grouped("edit_file|write_file|run_command", "block-unsafe-commands"),
		},
	}
}

func mergeAntigravityHooksJSON(path string) error {
	root := map[string]any{}
	if b, err := os.ReadFile(path); err == nil && len(bytes.TrimSpace(b)) > 0 {
		if err := json.Unmarshal(b, &root); err != nil || root == nil {
			return fmt.Errorf("%s is not a valid JSON object — fix it by hand and re-run", path)
		}
	} else if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("cannot read %s: %v", path, err)
	}
	for _, old := range removedHooks {
		delete(root, old)
		delete(root, "flow-"+old)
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
        "matcher": "*",
        "hooks": [
          { "type": "command", "command": "\"$HOME/.claude/hooks/flow-guard-hook\" hook block-unsafe-commands || true", "timeout": 300 }
        ]
      }`,
			regs: []hookReg{{event: "PreToolUse", matcher: "*", timeout: 300}}},
		{identifier: "steps-sync", label: "steps-sync",
			warning: []string{
				"  ⚠ The steps-sync hook is installed but NOT registered, so flow step updates",
				"    will not be surfaced automatically after flow CLI calls.",
				"    Add this entry to \"PostToolUse\" in {settings}:"},
			snippet: `
      {
        "matcher": "Bash",
        "hooks": [
          { "type": "command", "command": "\"$HOME/.claude/hooks/flow-guard-hook\" hook steps-sync || true", "timeout": 30 }
        ]
      }`,
			regs: []hookReg{{event: "PostToolUse", matcher: "Bash", timeout: 30}}},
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
	s.goBuild(filepath.Join(claudeDir, "hooks/flow-guard-hook"), "./cmd/flow-guard-hook", "every hook registered on it lets its event through")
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

// goBuild builds pkg from this checkout's stats/ to dest — cmd/flow-guard-hook, the binary every
// registration runs directly as `"<dest>" hook <name> || true`, and cmd/flow-guard, the
// `flow-guard` on PATH. Each is built only from the main checkout this installer runs in, and every
// landing there is followed by this reinstall, so it needs no staleness check. The checkout is baked
// in with -ldflags -X (builtRepoRoot), exported by the binary as FLOW_GUARD_REPO_ROOT. The build goes
// to a pid-named file renamed into place, so nothing execs a half-written binary; GOOS, GOARCH and
// GOFLAGS are removed, so a cross-compiling shell never installs a foreign binary. A failed build
// warns with lost, what its absence costs, and leaves any earlier binary.
func (s *installer) goBuild(dest, pkg, lost string) {
	if _, err := exec.LookPath("go"); err != nil {
		s.warn("no go on PATH — %s not built, so %s", dest, lost)
		s.skipped++
		return
	}
	tmp := fmt.Sprintf("%s.%d", dest, os.Getpid())
	r := s.exec(core.Call{
		Name: "go",
		Args: []string{"build", "-ldflags", "-X 'main.builtRepoRoot=" + s.repo + "'", "-o", tmp, pkg},
		Dir:  filepath.Join(s.repo, "stats"),
		Env:  withoutEnv(os.Environ(), "GOOS", "GOARCH", "GOFLAGS"),
	})
	_, _ = s.stdout.Write(r.Stdout)
	_, _ = s.stderr.Write(r.Stderr)
	if r.Err == nil && r.Code == 0 {
		if err := os.Rename(tmp, dest); err == nil {
			s.info("Built %s", dest)
			return
		}
	}
	_ = os.Remove(tmp)
	s.warn("could not build %s from %s/stats — %s", dest, s.repo, lost)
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
			v, _ := decodeJSON(b)
			root, _ := v.(map[string]any)
			hooks, _ := root["hooks"].(map[string]any)
			stale := false
			for _, r := range c.regs {
				if len(staleMatcherGroups(hooks[r.event], c.identifier, r.matcher)) > 0 {
					warning = []string{
						fmt.Sprintf("  ⚠ The %s hook is registered in %s without \"matcher\": %q,", c.label, config, r.matcher),
						"    so it misses calls it checks. Register it as:"}
					stale = true
					break
				}
			}
			if !stale {
				m := snippetTimeout.FindStringSubmatch(c.snippet)
				if m == nil {
					return
				}
				want, _ := strconv.ParseFloat(m[1], 64)
				if hasTimeout(v, c.identifier, want) {
					return
				}
				warning = []string{
					fmt.Sprintf("  ⚠ The %s hook is registered in %s without \"timeout\": %s,", c.label, config, m[1]),
					"    so the harness may kill it mid-check. Register it as:"}
			}
		}
	}
	fmt.Fprintln(s.stdout)
	for _, l := range warning {
		fmt.Fprintln(s.stdout, strings.ReplaceAll(l, "{settings}", config))
	}
	fmt.Fprintf(s.stdout, "%s\n\n", c.snippet)
}

// staleMatcherGroups is every group of groups (an event's hook list) holding an entry whose command
// names identifier and whose "matcher" is not want; none when want is "".
func staleMatcherGroups(groups any, identifier, want string) []map[string]any {
	list, _ := groups.([]any)
	var out []map[string]any
	for _, g := range list {
		m, _ := g.(map[string]any)
		if want != "" && m != nil && m["matcher"] != want && len(commandObjects(m, identifier)) > 0 {
			out = append(out, m)
		}
	}
	return out
}

// splitForeign leaves group (one of an event's hook groups) without its entries naming identifier
// and returns them when a hook not run by flow-guard-hook shares the group, so a matcher fix never
// widens the user's own hook; nil, group untouched, when every entry is flow's.
func splitForeign(group map[string]any, identifier string) []any {
	list, _ := group["hooks"].([]any)
	var mine, rest []any
	foreign := false
	for _, e := range list {
		m, _ := e.(map[string]any)
		cmd, _ := m["command"].(string)
		switch {
		case strings.Contains(cmd, identifier):
			mine = append(mine, e)
		case !strings.Contains(cmd, "flow-guard-hook"):
			foreign = true
			rest = append(rest, e)
		default:
			rest = append(rest, e)
		}
	}
	if !foreign {
		return nil
	}
	group["hooks"] = rest
	return mine
}

// hasTimeout reports whether any object anywhere in v whose "command" names identifier carries
// "timeout" equal to want.
func hasTimeout(v any, identifier string, want float64) bool {
	for _, o := range commandObjects(v, identifier) {
		if n, ok := o["timeout"].(json.Number); ok {
			if f, err := n.Float64(); err == nil && f == want {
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
func settingsRoot(b []byte) (map[string]any, error) {
	v, err := decodeJSON(b)
	if err != nil {
		return nil, fmt.Errorf("is not valid JSON (%v)", err)
	}
	root, ok := v.(map[string]any)
	if !ok {
		return nil, errors.New("is not a JSON object")
	}
	if h, ok := root["hooks"]; ok {
		hooks, ok := h.(map[string]any)
		if !ok {
			return nil, errors.New(`has a "hooks" that is not an object`)
		}
		for k, groups := range hooks {
			if _, ok := groups.([]any); !ok {
				return nil, fmt.Errorf(`has a "hooks.%s" that is not an array`, k)
			}
		}
	}
	if p, ok := root["permissions"]; ok {
		perms, ok := p.(map[string]any)
		if !ok {
			return nil, errors.New(`has a "permissions" that is not an object`)
		}
		if a, ok := perms["allow"]; ok {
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
// permission when permissions.allow holds it. Everything else in the file — every foreign key,
// hook and matcher, every array in its order, every number as written — is kept; object keys are
// written sorted. Nothing changed: nothing written. A change: a timestamped copy of the file first,
// then a temp file in the same directory, re-read and checked, renamed into place. A symlinked
// settings.json is written through to its target.
func registerHooks(path string, out io.Writer) error {
	if real, err := filepath.EvalSymlinks(path); err == nil {
		path = real
	}
	b, err := os.ReadFile(path)
	existed := err == nil
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("cannot read %s: %v — --register-hooks refuses to merge into it", path, err)
	}
	root := map[string]any{}
	if existed {
		if root, err = settingsRoot(b); err != nil {
			return fmt.Errorf("%s %v — --register-hooks refuses to rewrite it. Fix the file and re-run; it was not modified", path, err)
		}
	}
	fmt.Fprintf(out, "→ Registering hooks in %s\n", path)
	if !mergeRegistrations(root, out) {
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
	enc, err := encodeJSON(root)
	if err != nil {
		return fmt.Errorf("encode %s: %v — not modified", path, err)
	}
	check, err := settingsRoot(enc)
	if err != nil || mergeRegistrations(check, io.Discard) {
		return fmt.Errorf("the merged %s did not read back as written (%v) — not modified", path, err)
	}
	return writeAtomic(path, enc, mode)
}

// writeAtomic writes b to a temp file beside path and renames it into place, so a reader never
// sees a half-written file.
func writeAtomic(path string, b []byte, mode os.FileMode) error {
	tmp := filepath.Join(filepath.Dir(path), fmt.Sprintf(".%s.tmp.%d", filepath.Base(path), os.Getpid()))
	defer os.Remove(tmp)
	if err := os.WriteFile(tmp, b, mode); err != nil {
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
func mergeRegistrations(root map[string]any, out io.Writer) bool {
	changed := removeDeletedHooks(root, out)
	for _, c := range hookChecks {
		if c.permission != "" {
			perms := object(root, "permissions")
			allow, _ := perms["allow"].([]any)
			if slices.Contains(allow, any(c.permission)) {
				fmt.Fprintf(out, "  – permissions.allow %s already present\n", c.permission)
				continue
			}
			perms["allow"] = append(allow, c.permission)
			fmt.Fprintf(out, "  ✓ added permissions.allow %s\n", c.permission)
			changed = true
			continue
		}
		for _, r := range c.regs {
			hooks := object(root, "hooks")
			groups, _ := hooks[r.event].([]any)
			found := commandObjects(groups, c.identifier)
			stale := staleMatcherGroups(groups, c.identifier, r.matcher)
			for _, g := range stale {
				if moved := splitForeign(g, c.identifier); moved != nil {
					groups = append(groups, map[string]any{"matcher": r.matcher, "hooks": moved})
					hooks[r.event] = groups
				} else {
					g["matcher"] = r.matcher
				}
			}
			if len(stale) > 0 {
				fmt.Fprintf(out, "  ✓ set \"matcher\": %q on %s hook %s\n", r.matcher, r.event, c.identifier)
				changed = true
			}
			switch {
			case len(found) == 0:
				entry := map[string]any{"type": "command", "command": hookCommand(c.identifier)}
				if r.timeout > 0 {
					entry["timeout"] = json.Number(strconv.Itoa(r.timeout))
				}
				group := map[string]any{"hooks": []any{entry}}
				if r.matcher != "" {
					group["matcher"] = r.matcher
				}
				hooks[r.event] = append(groups, group)
				fmt.Fprintf(out, "  ✓ added %s hook %s\n", r.event, c.identifier)
				changed = true
			case r.timeout > 0 && !hasTimeout(groups, c.identifier, float64(r.timeout)):
				for _, o := range found {
					o["timeout"] = json.Number(strconv.Itoa(r.timeout))
				}
				fmt.Fprintf(out, "  ✓ set \"timeout\": %d on %s hook %s\n", r.timeout, r.event, c.identifier)
				changed = true
			case len(stale) == 0:
				fmt.Fprintf(out, "  – %s hook %s already present\n", r.event, c.identifier)
			}
		}
	}
	return changed
}

// removeDeletedHooks drops every hook entry naming a removedHooks name, then any group left with no
// entry and any event left with no group, reporting each removal in event order; it says whether
// any was made.
func removeDeletedHooks(root map[string]any, out io.Writer) bool {
	hooks, ok := root["hooks"].(map[string]any)
	if !ok {
		return false
	}
	changed := false
	for _, event := range slices.Sorted(maps.Keys(hooks)) {
		groups, isList := hooks[event].([]any)
		if !isList {
			continue
		}
		kept := []any{}
		for _, g := range groups {
			group, ok := g.(map[string]any)
			entries, isList := group["hooks"].([]any)
			if !ok || !isList {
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
				group["hooks"] = left
				kept = append(kept, group)
			}
		}
		if len(kept) == 0 && len(groups) > 0 {
			delete(hooks, event)
			continue
		}
		hooks[event] = kept
	}
	return changed
}

// deletedHookCommand is a flow-guard-hook registration's command, its hook name captured whole.
var deletedHookCommand = regexp.MustCompile(`flow-guard-hook"? hook ([a-z0-9-]+)(?:[\s"';|&]|$)`)

// deletedHookName is the removedHooks name entry's command runs, "" for any other entry.
func deletedHookName(entry any) string {
	o, _ := entry.(map[string]any)
	cmd, _ := o["command"].(string)
	if m := deletedHookCommand.FindStringSubmatch(cmd); m != nil && slices.Contains(removedHooks, m[1]) {
		return m[1]
	}
	return ""
}

// commandObjects lists every object under v whose "command" names identifier.
func commandObjects(v any, identifier string) []map[string]any {
	var out []map[string]any
	switch v := v.(type) {
	case map[string]any:
		if cmd, ok := v["command"].(string); ok && strings.Contains(cmd, identifier) {
			out = append(out, v)
		}
		for _, e := range v {
			out = append(out, commandObjects(e, identifier)...)
		}
	case []any:
		for _, e := range v {
			out = append(out, commandObjects(e, identifier)...)
		}
	}
	return out
}

// object returns the object at key k of o, adding an empty one when absent.
func object(o map[string]any, k string) map[string]any {
	if v, ok := o[k].(map[string]any); ok {
		return v
	}
	v := map[string]any{}
	o[k] = v
	return v
}

// decodeJSON decodes b keeping every number as written (json.Number), refusing trailing data.
func decodeJSON(b []byte) (any, error) {
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	var v any
	if err := d.Decode(&v); err != nil {
		return nil, err
	}
	if _, err := d.Token(); err != io.EOF {
		return nil, errors.New("trailing data after the top-level value")
	}
	return v, nil
}

// encodeJSON writes v indented by two spaces, as Claude Code writes settings.json, with no HTML
// escaping and a closing newline.
func encodeJSON(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	err := enc.Encode(v)
	return buf.Bytes(), err
}
