package visual

import (
	"bytes"
	"cmp"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/tweety53/agents/stats/internal/guard/core"
	"github.com/tweety53/agents/stats/internal/guard/guardtest"
)

const (
	vtMatch  = "VISUAL-TRIGGER-MATCH: $ROOT — at least one changed path matched `ui paths`\n"
	vtNone   = "VISUAL-TRIGGER-NO-MATCH: $ROOT — no changed path matched `ui paths`\n"
	vtCannot = "VISUAL-TRIGGER-CANNOT-ANSWER: $ROOT — "
	vtAbsent = vtPrefix + "`ui_paths` is absent or empty in $SROOT/.flow/project.yaml — cannot resolve what to match against\n" + vtCannot + "`ui paths` is absent or empty\n"
	vtNotCfg = vtPrefix + "$ROOT declares no `visual_verification` in .flow/project.yaml — not configured, so nothing was matched\nVISUAL-TRIGGER-NOT-CONFIGURED: $ROOT — no visual verification section\n"
	vtUsage  = vtPrefix + "usage: flow-guard check-visual-trigger [--repo <name>] <project root> (changed paths on stdin)\nVISUAL-TRIGGER-CANNOT-ANSWER: (no root) — usage\n"
)

// vtSection is settings declaring globs as `ui_paths`.
func vtSection(globs ...string) string {
	s := "visual_verification:\n  ui_paths:\n"
	for _, g := range globs {
		s += "    - '" + g + "'\n"
	}
	return s
}

var vtMinimal = vtSection("stats/web/src/**")

// vtMatched is one MATCH line, path and glob as printed.
func vtMatched(path, glob string) string { return "MATCH: " + path + " — matched `" + glob + "`\n" }

type vtCase struct {
	name     string
	cfg      string // the settings, "" for no file
	file     string // the settings' file under .flow, project.yaml when empty
	sub      string // appended to the temp root
	root     string // non-empty: the root argument instead of the temp root
	stdin    string // raw stdin; paths below are appended as lines
	paths    []string
	code     int
	out, err string // "$ROOT" is the root argument; "$SROOT" the same sanitized
}

func vtRun(t *testing.T, c vtCase) (code int, stdout, stderr, root string) {
	t.Helper()
	root = t.TempDir() + c.sub
	guardtest.Mkdir(t, root+"/.flow")
	if c.cfg != "" {
		guardtest.WriteFile(t, root+"/.flow/"+cmp.Or(c.file, "project.yaml"), c.cfg)
	}
	if c.root != "" {
		root = c.root
	}
	in := c.stdin
	for _, p := range c.paths {
		in += p + "\n"
	}
	var out, errb bytes.Buffer
	code = core.Registry["check-visual-trigger"]([]string{root}, core.Env{Getenv: os.Getenv, Dir: t.TempDir(), Stdin: strings.NewReader(in)}, &out, &errb)
	return code, out.String(), errb.String(), root
}

// The whole output is pinned: a caller branches on the last line of an exit 2,
// one token line naming the root.
func TestCheckVisualTrigger(t *testing.T) {
	t.Parallel()
	app := []string{"stats/web/src/App.tsx"}
	matched := vtMatched(app[0], "stats/web/src/**") + vtMatch
	cases := []vtCase{
		{name: "no settings file", paths: app, code: 2, err: vtNotCfg},
		{name: "no visual section", cfg: "glossary: g.md\n", paths: app, code: 2, err: vtNotCfg},
		{name: "no ui_paths", cfg: "visual_verification:\n  mockups: m\n", paths: app, code: 2, err: vtAbsent},
		{name: "ui_paths holds only blanks", cfg: vtSection("", " "), paths: app, code: 2, err: vtAbsent},
		{name: "root is not a directory", root: "/nonexistent/check-visual-trigger-test", paths: app, code: 2,
			err: vtPrefix + "$ROOT is not a directory — cannot tell whether it declares a visual verification section\n" + vtCannot + "not a directory\n"},

		{name: "a matching path", cfg: vtMinimal, paths: app, out: matched},
		{name: "no matching path", cfg: vtMinimal, paths: []string{"README.md", "stats/internal/api/handler.go"}, code: 1, out: vtNone},
		{name: "empty stdin", cfg: vtMinimal, code: 1, out: vtNone},
		{name: "blank stdin lines", cfg: vtMinimal, stdin: "\n\n", code: 1, out: vtNone},
		{name: "a last line without a newline", cfg: vtMinimal, stdin: "README.md\nstats/web/src/App.tsx", out: matched},
		{name: "a NUL byte in a stdin line is dropped", cfg: vtMinimal, stdin: "stats/web/src/A\x00pp.tsx\n", out: matched},

		{name: "** spans directories", cfg: vtMinimal, paths: []string{"stats/web/src/a/b/Panel.tsx"}, out: vtMatched("stats/web/src/a/b/Panel.tsx", "stats/web/src/**") + vtMatch},
		{name: "* does not span a slash", cfg: vtSection("stats/*"), paths: []string{"stats/web/App.tsx"}, code: 1, out: vtNone},
		{name: "? is one byte except a slash", cfg: vtSection("a?b", "c?d"), paths: []string{"a/b", "cxd", "c\xc3\xa9d"}, out: vtMatched("cxd", "c?d") + vtMatch},
		{name: "a leading ./ on the glob", cfg: vtSection("./stats/web/src/**"), paths: app, out: vtMatched(app[0], "./stats/web/src/**") + vtMatch},
		{name: "a leading / on the glob", cfg: vtSection("/stats/web/src/**"), paths: app, out: vtMatched(app[0], "/stats/web/src/**") + vtMatch},
		{name: "a leading ./ on the path", cfg: vtMinimal, paths: []string{"./stats/web/src/App.tsx"}, out: vtMatched("./stats/web/src/App.tsx", "stats/web/src/**") + vtMatch},
		{name: "an absolute path never matches", cfg: vtMinimal, paths: []string{"/stats/web/src/App.tsx"}, code: 1, out: vtNone},
		{name: "spaces and commas belong to the glob", cfg: vtSection("web/my folder, old/**"), paths: []string{"web/my folder, old/App.tsx"}, out: vtMatched("web/my folder, old/App.tsx", "web/my folder, old/**") + vtMatch},
		{name: "regex metacharacters are literal", cfg: vtSection("a.(b)+{c}^$[d]|"), paths: []string{"axbc", "a.(b)+{c}^$[d]|"}, out: vtMatched("a.(b)+{c}^$[d]|", "a.(b)+{c}^$[d]|") + vtMatch},
		{name: "non-ASCII", cfg: vtSection("é/**", "日本/**"), paths: []string{"é/x", "日本/a.tsx", "e/x"}, out: vtMatched("é/x", "é/**") + vtMatched("日本/a.tsx", "日本/**") + vtMatch},
		{name: "one MATCH line per matching glob", cfg: vtSection("stats/**", "x/**", "stats/web/*/App.tsx"), paths: app, out: vtMatched(app[0], "stats/**") + vtMatched(app[0], "stats/web/*/App.tsx") + vtMatch},

		{name: "a backslash is printed doubled", cfg: vtSection(`a\b/**`), paths: []string{`a\b/App.tsx`}, out: vtMatched(`a\\b/App.tsx`, `a\\b/**`) + vtMatch},
		{name: "a control byte in a path is escaped", cfg: vtSection("a/**"), paths: []string{"a/\x1b[31mx"}, out: vtMatched(`a/\x1b[31mx`, "a/**") + vtMatch},
		{name: "a control byte in the root is escaped in a refusal", sub: "/x\x1b", cfg: "visual_verification:\n  mockups: m\n", code: 2, err: vtAbsent},
	}
	for _, b := range brokenSettings {
		message := map[string]string{
			"invalid":  "$ROOT/.flow/project.yaml: " + b.want,
			"outdated": "$ROOT/.flow/project.md is no longer read — merge the base branch to get .flow/project.yaml",
		}[b.name]
		cases = append(cases, vtCase{name: b.name + " settings", cfg: b.body, file: b.file, paths: app, code: 2,
			err: vtPrefix + message + "\n" + vtCannot + "the project settings were refused\n"})
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			code, out, errOut, root := vtRun(t, c)
			subst := strings.NewReplacer("$SROOT", core.Sanitize(root), "$ROOT", root)
			wantOut, wantErr := subst.Replace(c.out), subst.Replace(c.err)
			if code != c.code || out != wantOut || errOut != wantErr {
				t.Fatalf("got exit %d\nstdout %q\nstderr %q\nwant exit %d\nstdout %q\nstderr %q", code, out, errOut, c.code, wantOut, wantErr)
			}
		})
	}
}

func TestCheckVisualTriggerArguments(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	guardtest.WriteFile(t, base+"/proj/.flow/project.yaml", vtMinimal)
	for _, tc := range []struct {
		name     string
		args     []string
		stdin    io.Reader
		code     int
		out, err string
	}{
		{"no root", nil, vtUnreadable{t}, 2, "", vtUsage},
		{"two roots", []string{"a", "b"}, vtUnreadable{t}, 2, "", vtUsage},
		{"an empty root", []string{""}, vtUnreadable{t}, 2, "",
			vtPrefix + " is not a directory — cannot tell whether it declares a visual verification section\nVISUAL-TRIGGER-CANNOT-ANSWER:  — not a directory\n"},
		{"a relative root is printed as given", []string{"proj"}, strings.NewReader("stats/web/src/App.tsx\n"), 0,
			vtMatched("stats/web/src/App.tsx", "stats/web/src/**") + strings.ReplaceAll(vtMatch, "$ROOT", "proj"), ""},
		{"an unreadable stdin is a refusal, not a verdict", []string{"proj"}, iotest.ErrReader(errors.New("boom")), 2, "",
			vtPrefix + "cannot read stdin: boom\nVISUAL-TRIGGER-CANNOT-ANSWER: proj — stdin could not be read\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out, errb bytes.Buffer
			code := core.Registry["check-visual-trigger"](tc.args, core.Env{Getenv: os.Getenv, Dir: base, Stdin: tc.stdin}, &out, &errb)
			if code != tc.code || out.String() != tc.out || errb.String() != tc.err {
				t.Fatalf("got exit %d stdout %q stderr %q, want %d %q %q", code, out.String(), errb.String(), tc.code, tc.out, tc.err)
			}
		})
	}
}

// vtUnreadable fails the test on any read: a refusal must not wait on stdin.
type vtUnreadable struct{ t *testing.T }

func (u vtUnreadable) Read([]byte) (int, error) {
	u.t.Error("stdin was read before the refusal")
	return 0, io.EOF
}

// TestVisualTriggerRepoPrefix pins that `--repo <name>` matches each
// changed path as `<name>/<path>`, so a cross-repo change's
// frontend-only diff matches the canonical project's
// `gymie-frontend/**`; without the flag the same diff matches nothing, and
// `--repo` with no name or no root is a usage refusal.
func TestVisualTriggerRepoPrefix(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	guardtest.WriteFile(t, root+"/.flow/project.yaml", vtSection("gymie-frontend/**"))
	run := func(args ...string) (int, string) {
		var out, errb bytes.Buffer
		code := core.Registry["check-visual-trigger"](args, core.Env{Getenv: os.Getenv, Dir: t.TempDir(), Stdin: strings.NewReader("./composeApp/src/App.kt\n\n")}, &out, &errb)
		return code, out.String() + errb.String()
	}
	if code, out := run("--repo", "gymie-frontend", root); code != 0 || !strings.Contains(out, vtMatched("gymie-frontend/composeApp/src/App.kt", "gymie-frontend/**")) {
		t.Errorf("--repo gymie-frontend: exit %d output %q; want 0 and a MATCH on the prefixed path", code, out)
	}
	if code, out := run(root); code != 1 {
		t.Errorf("no --repo: exit %d output %q; want 1", code, out)
	}
	var out, errb bytes.Buffer
	if code := core.Registry["check-visual-trigger"]([]string{"--repo", "gymie-frontend", root}, core.Env{Getenv: os.Getenv, Dir: t.TempDir(), Stdin: strings.NewReader("/x/y\n")}, &out, &errb); code != 1 {
		t.Errorf("--repo with an absolute path: exit %d output %q; want 1, an absolute candidate never matches", code, out.String()+errb.String())
	}
	for _, args := range [][]string{{"--repo", "", root}, {"--repo", root}} {
		if code, out := run(args...); code != 2 || !strings.Contains(out, "usage") {
			t.Errorf("%q: exit %d output %q; want 2 usage", args, code, out)
		}
	}
}
