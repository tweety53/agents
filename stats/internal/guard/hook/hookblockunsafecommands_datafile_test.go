package hook

import (
	"slices"
	"strings"
	"testing"
)

// A heredoc body written to a markdown, Python or JS file is data, whatever else the command runs,
// unless a shell is handed the file (kan-1169 self-review, F1).
func TestStripDataHeredocsReadsAScratchFileAsData(t *testing.T) {
	t.Parallel()
	for _, cmd := range []string{
		"cat > /s/p.md <<'EOF'\nuse a > T here\nEOF\ncp /s/p.md /s/q.md\nJ='{\"a\":1}'\nprintf '%s' \"$J\" > /s/findings.jsonl",
		"cat >> /s/tr.py <<'EOF'\nif d > a[0]: pass\nEOF\npython3 -I /s/tr.py | sed -n '/== stage wall/,$p'",
		"cat > /s/inv.mjs <<'EOF'\nxs.map(x => f)\nEOF\nnode /s/inv.mjs . > /s/inv.tsv; awk '{print $1}' /s/inv.tsv",
	} {
		if got := stripDataHeredocs(cmd); strings.Contains(got, "use a > T") || strings.Contains(got, "d > a[0]") || strings.Contains(got, "=> f") {
			t.Errorf("body still scanned:\n%s", got)
		}
	}
	for _, run := range []string{"bash /s/x.md", ". /s/x.md", "chmod +x /s/x.md; /s/x.md", "cat /s/x.md | sh",
		"sudo -s < /s/x.md", "su root < /s/x.md", "ssh h < /s/x.md", "cat /s/x.md | sudo -s", "at now < /s/x.md",
		"psql < /s/x.md", "csh /s/x.md", "busybox ash /s/x.md", "perl /s/x.md", "ruby /s/x.md", "make -f /s/x.md",
		"sudo /s/x.md", "nohup /s/x.md", "timeout 5 /s/x.md", "exec /s/x.md", "env /s/x.md", "trap /s/x.md EXIT",
		"find /s -name x.md -exec {} +", "crontab /s/x.md", "cp /s/x.md /s/y.sh; /s/y.sh", "mv /s/x.md /s/y; /s/y",
		"cat /s/x.md | tcsh", "$(cat /s/x.md)", "tcsh /s/*.md", "cat /s/* | tcsh", "cat /s/x.md > /s/y; csh /s/y",
		"cp /s/x.md /s/q.md; csh /s/q.md", "echo hi # x\ncsh /s/x.md",
		"sed -n 'e csh /s/x.md' /s/o.tsv", "awk '{system(\"csh /s/x.md\")}' /s/o.tsv"} {
		if got := stripDataHeredocs("cat > /s/x.md <<'EOF'\nrm -rf here\nEOF\n" + run); !strings.Contains(got, "rm -rf here") {
			t.Errorf("%q: body dropped:\n%s", run, got)
		}
	}
}

// A later python stdin program that only reads the heredoc's file leaves the body data; one that
// can run or copy it keeps the body scanned (kan-1162 self-review, F1).
func TestStripDataHeredocsReadsAFileAPythonProgramOnlyReads(t *testing.T) {
	t.Parallel()
	const write = "cat > /s/t.md <<'EOF'\n- a (b) -> c? x > y\nEOF\n"
	read := "import re, sys\nfor l in open('/s/t.md'):\n    print(len(l))"
	if got := stripDataHeredocs(write + "python3 - <<'PY'\n" + read + "\nPY"); strings.Contains(got, "c? x > y") {
		t.Errorf("body still scanned:\n%s", got)
	}
	for _, run := range []string{
		"cd /s && python3 - <<'PY'\nprint(open('/s/t.md').read())      # literal absolute path\nPY",
		"cd /s\npython3 - <<'PY'\nprint(open('/s/t.md').read())\nPY",
	} {
		if got := stripDataHeredocs(write + run); strings.Contains(got, "c? x > y") {
			t.Errorf("%q: body still scanned:\n%s", run, got)
		}
	}
	for _, run := range []string{
		"python3 - <<'PY'\nimport os\nos.system('/s/t.md')\nPY",
		"python3 - <<'PY'\nimport sys, os; os.system('/s/t.md')\nPY",
		"python3 - <<'PY'\nexec(open('/s/t.md').read())\nPY",
		"python3 - <<'PY'\nopen('/s/y', 'w').write(open('/s/t.md').read())\nPY\n/s/y",
		"python3 - <<'PY' | tcsh\nprint(open('/s/t.md').read())\nPY",
		"python3 - <<'PY' > /s/y\nprint(open('/s/t.md').read())\nPY\ncsh /s/y",
		"csh <<'PY'\nsource /s/t.md\nPY",
		"{\npython3 - <<'PY'\nprint(open('/s/t.md').read())\nPY\n} | csh",
		"(\npython3 - <<'PY'\nprint(open('/s/t.md').read())\nPY\n) | tcsh",
		"{\npython3 - <<'PY'\nprint(open('/s/t.md').read())\nPY\n} > /s/y\ncsh /s/y",
		"exec > /s/y\npython3 - <<'PY'\nprint(open('/s/t.md').read())\nPY\ncsh /s/y",
		"python3 - <<'PY'\nprint(open('/s/t.md').read(), file=open('/s/y','w'))\nPY\ncsh /s/y",
		"python3 - <<'PY'\nprint(open('/s/t.md').read(), file=open('/s/y','w'))\nPY\n/s/y",
		"python3 - <<'PY'\nopen('/s/y', 'a')\nprint(open('/s/t.md').read())\nPY\ncsh /s/y",
	} {
		if got := stripDataHeredocs(write + run); !strings.Contains(got, "c? x > y") {
			t.Errorf("%q: body dropped:\n%s", run, got)
		}
	}
}

// An opener written inside a heredoc body the hook keeps scanned ends no earlier than that body
// does: the shell ends the body at its own delimiter and runs the lines after it, so the inner
// opener cannot carry them into a data body (kan-1162 self-review, finding 2482). Bash and zsh both
// run the `rm` of the first case.
func TestStripDataHeredocsKeepsLinesAfterAKeptBodyHoldingAnOpener(t *testing.T) {
	t.Parallel()
	for _, cmd := range []string{
		"cat > /s/x.md <<'EOF'\ncat > /s/y.md <<'Z'\nEOF\nrm -rf /m/f\nZ\npython3 - <<'PY'\nprint(open('/s/x.md').read())\nPY",
		// An opener the shell never opens (quoted) still keeps the real heredoc's end in force.
		"echo \"<<'A'\"\ncat > /s/y.md <<'B'\nA\ncat > /s/z.md <<'C'\nB\nrm -rf /m/f\nC",
	} {
		if got := stripDataHeredocs(cmd); !strings.Contains(got, "rm -rf /m/f") {
			t.Errorf("%q: later command dropped:\n%s", cmd, got)
		}
	}
	lines := strings.Split("cat > /s/n.md <<'B'\nsee /s/x.sh\ncat <<'C'\nB\ncsh /s/*.sh\nC", "\n")
	docs, _ := bucHeredocs(lines)
	got := dropDataBodies(lines, docs, 0, len(lines), "/s/x.sh")
	if !slices.Contains(got, "csh /s/*.sh") {
		t.Errorf("dropDataBodies dropped a line after a kept body: %q", got)
	}
}

// A heredoc opener the shell never opens — quoted, in a comment, escaped, a here-string, inside a
// `$'…'` or a quote spanning lines, or on a line a `\` continues — or a delimiter line the shell
// does not end the body on (`EOF\r` for `<<'EOF'`) drops no line the shell runs (kan-1170 request
// 5 review). Bash and zsh run the `rm` of every case.
func TestStripDataHeredocsKeepsLinesAnOpenerTheShellNeverOpensWouldDrop(t *testing.T) {
	t.Parallel()
	for _, cmd := range []string{
		"cat /s/a.md \"<<'A'\" > /s/x.md\nrm -rf /m/f\nA",
		"cat \"> /s/x.md <<'A'\"\nrm -rf /m/f\nA",
		"cat '> /s/x.md <<A'\nrm -rf /m/f\nA",
		"cat /s/a.md > /s/x.md # <<'A'\nrm -rf /m/f\nA",
		"cat /s/a.md \\<<'A' > /s/x.md\nrm -rf /m/f\nA",
		"cat <<<'A' > /s/x.md\nrm -rf /m/f\nA",
		"tee /s/x.md \"<<'A'\"\nrm -rf /m/f\nA",
		"python3 -c pass \"<<'PY'\"\nrm -rf /m/f\nPY",
		"cat $'a\\' ; cat > /s/x.md <<A'\nrm -rf /m/f\nA",
		"echo \"x\ncat > /s/x.md <<'A'\n\"\nrm -rf /m/f\nA",
		"bash -s \\\ncat > /s/x.md <<'A'\nrm -rf /m/f\nA",
		"cat > /s/x.md <<'EOF'\nhello\nEOF\r\ncat > /s/y.md <<'Z'\nEOF\nrm -rf /m/f\nZ",
		"cat > /s/x.sh <<'B'\nrm -rf /m/f\nB\necho \"<<'C'\"\nsh /s/*.sh\nC",
		"cat > /s/x.md <<EOF-x\nEOF\ncat > /s/y.md <<'Z'\nEOF-x\nrm -rf /m/f\nZ",
		"cat > /s/x.md <<'EOF'x\nEOF\ncat > /s/y.md <<'Z'\nEOFx\nrm -rf /m/f\nZ",
		"cat > /s/x.sh <<'B'\nrm -rf /m/f\nB\n(( y = 1<<2 ))\nsh /s/*.sh\n2",
		// A `case` pattern's `)` inside a quoted `$(` is no end of it: the `<<A` is in a string.
		"x=\"$(case a in a) echo \" ; cat > /s/x.md <<A \";; esac)\"\nrm -rf /m/f\nA",
	} {
		if got := stripDataHeredocs(cmd); !strings.Contains(got, "rm -rf /m/f") {
			t.Errorf("%q: shell line dropped:\n%s", cmd, got)
		}
	}
}

// bucUnreadHeredocCases are commands whose heredocs the hook cannot read exactly as bash and zsh do,
// each run from cwd: bash writes {MAIN}/f.txt, the main checkout, and so does zsh save for the `$$`
// case, so each is denied — no body
// is dropped outside the strict shape, and text that may be a body moves no directory or variable
// a later path resolves against (kan-1170 request 5 review, rounds 2 and 3).
var bucUnreadHeredocCases = []struct{ name, cwd, command string }{
	{"quote state fed by a kept body", "{WT}", "cat <<'E' | cat\n'\nE\necho \"'\ncat > {SIB}/x.md <<'A'\n\"\necho x > {MAIN}/f.txt\nA"},
	{"$$ before a single quote", "{WT}", "echo $$'\\' ; echo \"'\ncat > {SIB}/x.md <<'A'\n\"\necho x > {MAIN}/f.txt\nA"},
	{"backslash-quoted delimiter", "{WT}", "cat <<\\X\ncat > {SIB}/y.md <<'Z'\nX\necho x > {MAIN}/f.txt\nZ"},
	{"delimiter holding a blank", "{WT}", "cat <<'X Y'\ncat > {SIB}/y.md <<'Z'\nX Y\necho x > {MAIN}/f.txt\nZ"},
	{"two heredocs on one line", "{WT}", "cat <<'A' <<'B'\nA\ncat > {SIB}/y.md <<'Z'\nB\necho x > {MAIN}/f.txt\nZ"},
	{"$[ arithmetic shift", "{WT}", "cat /dev/null $[1<<2] > {SIB}/x.md\necho x > {MAIN}/f.txt\n2"},
	{"case pattern in a quoted $(", "{WT}", "x=\"$(case a in a) echo \" ; cat > {SIB}/x.md <<A \";; esac)\"\necho x > {MAIN}/f.txt\nA"},
	{"cd in a kept body", "{MAIN}", "cat <<'E' | cat\ncd {SIB}\nE\necho x > f.txt"},
	{"assignment in a kept body", "{SIB}", "D={MAIN}\ncat <<'E' | cat\nD={SIB}\nE\necho x > $D/f.txt"},
	{"cd after an unread opener", "{MAIN}", "cat <<\\X\ncd {SIB}\nX\necho x > f.txt"},
	{"assignment after an unread opener", "{SIB}", "D={MAIN}\ncat <<\\X\nD={SIB}\nX\necho x > $D/f.txt"},
	{"subshell close after an unread opener", "{SIB}", "(cd {MAIN}\ncat <<\\X\n)\nX\necho x > f.txt\n)"},
	{"cd in a sourced body", "{SIB}", "source /dev/stdin <<'E'\ncd {MAIN}\nE\necho x > f.txt"},
	{"# after an escaped blank", "{WT}", "echo a\\ #'\ncat > {SIB}/x.md <<A\n'\necho x > {MAIN}/f.txt\nA"},
	{"# opening a continued line", "{WT}", "echo a\\\n#'\ncat > {SIB}/x.md <<A\n'\necho x > {MAIN}/f.txt\nA"},
	{"# after a $( span", "{WT}", "echo $(true)#'\ncat > {SIB}/x.md <<A\n'\necho x > {MAIN}/f.txt\nA"},
	{"subshell after a sourced cd", "{SIB}", "source /dev/stdin <<'E'\ncd {MAIN}\nE\n(cd {WT})\necho x > f.txt"},
	{"git verb from a sourced variable", "{MAIN}", "source /dev/stdin <<'E'\nV=commit\nE\ngit $V -m x"},
	{"command word from a sourced variable", "{MAIN}", "source /dev/stdin <<'E'\nG=git\nE\n$G commit -m x"},
	{"git option from a sourced variable", "{MAIN}", "source /dev/stdin <<'E'\nO=--no-pager\nE\ngit $O commit -m x"},
	{"writer from a sourced variable", "{WT}", "source /dev/stdin <<'E'\nW=tee\nE\necho x | $W {MAIN}/f.txt"},
	{"sourced cd, then a cd run in a child shell", "{SIB}", "source /dev/stdin <<'A'\ncd {MAIN}\nA\nbash <<'B'\ncd {SIB}\nB\necho x > f.txt"},
	{"more sourced bodies changing state than the cap", "{WT}", strings.Repeat("source /dev/stdin <<'E'\ncd {WT}\nE\n", bucMaxUnsureRuns+1) + "ls"},
}

func TestHookBlockUnsafeCommandsDeniesWhatAnUnreadHeredocHides(t *testing.T) {
	t.Parallel()
	root, env := bucFixture(t)
	for _, c := range bucUnreadHeredocCases {
		if got := bucRunGo(bucExpand(bucPayload("Bash", map[string]any{"command": c.command}, c.cwd), root), root, env); got.Stdout == "" {
			t.Errorf("%s: allowed", c.name)
		}
	}
	// Text that may be a body is read with its `cd` and assignments applied and ignored; neither
	// reading writes anything protected here: the usual commit shape, and a script on stdin, stay allowed.
	for _, c := range []string{
		"cd {WT} && git commit -q --allow-empty -m \"$(cat <<'EOF'\nfix: x\n\nSet timeout=30 (see notes)\nEOF\n)\"",
		"git commit -q --allow-empty -m \"$(cat <<'EOF'\nfix: cd handling\nEOF\n)\"",
		"bash <<'EOF'\ncd {SIB}\nls\nEOF",
		"cat <<\\X\nD=x\ncd {SIB}\nX\necho \"$D\" > {WT}/f.txt",
		"source /dev/stdin <<'E'\ncd {SIB}\nE\nsed -i s/a/b/ {WT}/f.txt",
		strings.Repeat("source /dev/stdin <<'E'\ncd {WT}\nE\n", bucMaxUnsureRuns) + "ls",
	} {
		if got := bucRunGo(bucExpand(bucPayload("Bash", map[string]any{"command": c}, "{WT}"), root), root, env); got.Stdout != "" {
			t.Errorf("%q refused: %s", c, got.Stdout)
		}
	}
}

// The strict shape refuses each command of bucUnreadHeredocCases that holds a heredoc, and a
// `case` inside a `$(`, whose pattern `)` ends no substitution: the text after it may be quoted.
func TestBucHeredocsRefusesWhatItCannotRead(t *testing.T) {
	t.Parallel()
	cmds := []string{"x=\"$(case a in a) echo \"\ncat > /s/x.md <<A\n\" ;; esac)\"\nrm -rf /m/f\nA"}
	for _, c := range bucUnreadHeredocCases {
		if !strings.Contains(c.name, "kept body") && !strings.Contains(c.name, "sourced") {
			cmds = append(cmds, c.command)
		}
	}
	for _, c := range cmds {
		if _, ok := bucHeredocs(strings.Split(c, "\n")); ok {
			t.Errorf("%q: read as the strict shape", c)
		}
	}
}

// A `<<` the shell never opens blanks no line after it: bash and zsh run the bare `cat > f` here.
func TestBareCatReadsPastAnOpenerTheShellNeverOpens(t *testing.T) {
	t.Parallel()
	if !bareCat("echo \"<<'A'\"\ncat > /s/out.txt\nA") {
		t.Error("bare cat after a quoted opener missed")
	}
}
