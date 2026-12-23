package guard

import (
	"path/filepath"
	"reflect"
	"testing"

	"github.com/tweety53/agents/stats/internal/guard/core"
	"github.com/tweety53/agents/stats/internal/guard/guardtest"
	"github.com/tweety53/agents/stats/internal/guard/plans"
)

// The rows below pin the helpers' own outputs: sha256.go (known SHA-256
// vectors), specroot.go (the retired scripts/lib/spec-root.sh's documented
// branches), changeplan.go and the `## visual verification` section reader.

func TestSHA256Hex(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ in, want string }{
		{"", "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"},
		{"abc", "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"},
	} {
		if got := core.Sha256Hex(tc.in); got != tc.want {
			t.Errorf("sha256Hex(%q) = %s, want %s", tc.in, got, tc.want)
		}
	}

	dir := t.TempDir()
	empty := filepath.Join(dir, "empty")
	nul := filepath.Join(dir, "nul")
	guardtest.WriteFile(t, empty, "")
	guardtest.WriteFile(t, nul, "a\x00b")
	for _, tc := range []struct{ path, want string }{
		{empty, "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"},
		// A NUL byte survives: the file's bytes are hashed, never a string copy.
		{nul, "59b271ae1bbcb1d31d41929817f4b16fb439eb4f31520b5ad1d5ce98920a7138"},
	} {
		got, err := core.Sha256HexFile(tc.path)
		if err != nil {
			t.Fatalf("sha256HexFile(%s): %v", tc.path, err)
		}
		if got != tc.want {
			t.Errorf("sha256HexFile(%s) = %s, want %s", tc.path, got, tc.want)
		}
	}
	if _, err := core.Sha256HexFile(filepath.Join(dir, "absent")); err == nil {
		t.Error("sha256HexFile on an absent file: want an error")
	}
}

// TestChangePlan: a change's plan is the worktree's own, else the canonical
// worktree's, and a name outside the allowlist never leaves the worktree.
func TestChangePlan(t *testing.T) {
	t.Parallel()
	work := t.TempDir()
	plan := func(tree, id string) string {
		d := work + "/" + tree + "/.flow/changes/" + id
		guardtest.WriteFile(t, d+"/tasks.md", "- [ ] 1. do a thing\n")
		return d
	}
	own := plan("own", "demo")
	canonical := plan("canonical", "demo")
	plan("archived", "archive/demo")
	guardtest.WriteFile(t, work+"/own/secret/tasks.md", "# secret\n")
	guardtest.Mkdir(t, work+"/second/.flow/changes/demo")
	for _, r := range []struct{ name, worktree, change, canonical, want string }{
		{"the worktree's own plan wins", "own", "demo", "canonical", own},
		{"a second repo's worktree falls back to the canonical one", "second", "demo", "canonical", canonical},
		{"no canonical worktree given", "second", "demo", "", ""},
		{"an archived plan is not read", "second", "demo", "archived", ""},
		{"a name outside the allowlist", "own", "../../secret", "", ""},
	} {
		t.Run(r.name, func(t *testing.T) {
			canon := r.canonical
			if canon != "" {
				canon = work + "/" + canon
			}
			got, ok := plans.PlanDir(work+"/"+r.worktree, r.change, canon)
			if got != r.want || ok != (r.want != "") {
				t.Errorf("PlanDir = (%q, %v), want %q", got, ok, r.want)
			}
		})
	}
}

// PlainChangeName refuses the empty name rather than indexing it.
func TestPlainNameRefusesEmpty(t *testing.T) {
	t.Parallel()
	if core.PlainChangeName("") {
		t.Fatal(`plainChangeName("") = true, want false`)
	}
}

// ChangeDir never resolves into changes/archive/: integrate drops the
// change directory instead of moving it.
func TestChangeDirIsLiveOnly(t *testing.T) {
	t.Parallel()
	changes := filepath.Join(t.TempDir(), "changes")
	guardtest.WriteFile(t, filepath.Join(changes, "archive", "kan-1", "tasks.md"), "- [ ] 1. One\n")
	if got, want := plans.ChangeDir(changes, "kan-1"), changes+"/kan-1"; got != want {
		t.Fatalf("ChangeDir = %s; want %s", got, want)
	}
}

// TestVisualSection pins HeadingCount, SectionLines and TrimGlobElement:
// the `## visual verification` heading count, the section's line set under
// the visual scripts' shared awk rule, and a glob element's edge trim.
func TestVisualSection(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		text  string
		count int
		lines []core.Line
	}{
		{"section at file end", "# P\n\n## visual verification\n| a | b |\nlast", 1,
			[]core.Line{{No: 4, Text: "| a | b |"}, {No: 5, Text: "last"}}},
		{"closed by ## next", "## visual verification\nin\n## next\nout\n", 1,
			[]core.Line{{No: 2, Text: "in"}}},
		{"### sub stays inside", "## visual verification\na\n### sub\nb\n## next\nc\n", 1,
			[]core.Line{{No: 2, Text: "a"}, {No: 4, Text: "b"}}},
		{"# top closes it", "## visual verification\na\n# top\nb\n", 1,
			[]core.Line{{No: 2, Text: "a"}}},
		{"heading case and trailing spaces", "##   Visual VERIFICATION \t\nx\n", 1,
			[]core.Line{{No: 2, Text: "x"}}},
		{"CRLF", "## visual verification\r\n| a | b |\r\n## next\r\nz\r\n", 1,
			[]core.Line{{No: 2, Text: "| a | b |\r"}}},
		{"BOM", "\xef\xbb\xbf## visual verification\nx\n", 1,
			[]core.Line{{No: 2, Text: "x"}}},
		{"two sections", "## visual verification\na\n## other\nb\n## Visual Verification\nc\n", 2,
			[]core.Line{{No: 2, Text: "a"}, {No: 6, Text: "c"}}},
		{"no section", "# P\n## lint\nx\n", 0, nil},
		{"deeper own heading is not the section", "### visual verification\nx\n", 0, nil},
		{"no space after ## is not a heading match", "##visual verification\nx\n", 0, nil},
		{"#-line without a space is a section line", "## visual verification\n#tag\n", 1,
			[]core.Line{{No: 2, Text: "#tag"}}},
		{"NUL ends the heading line", "## visual verification\x00x\n| a | b |\n", 1,
			[]core.Line{{No: 2, Text: "| a | b |"}}},
		{"NUL ends a section line", "## visual verification\n| ui paths | `a/**`\x00 |\n", 1,
			[]core.Line{{No: 2, Text: "| ui paths | `a/**`"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := core.HeadingCount(tc.text); got != tc.count {
				t.Errorf("vvHeadingCount = %d, want %d", got, tc.count)
			}
			if got := core.SectionLines(tc.text); !reflect.DeepEqual(got, tc.lines) {
				t.Errorf("SectionLines = %#v, want %#v", got, tc.lines)
			}
		})
	}
	for in, want := range map[string]string{
		" `a/**` ":        "a/**",
		"\t` my dir/*`\t": "my dir/*",
		"```":             "",
		"a`b":             "a`b",
		"\r`x`":           "\r`x",
	} {
		if got := core.TrimGlobElement(in); got != want {
			t.Errorf("trimGlobElement(%q) = %q, want %q", in, got, want)
		}
	}
}
