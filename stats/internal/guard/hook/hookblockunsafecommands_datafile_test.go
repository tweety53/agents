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
	got := dropDataBodies(strings.Split("cat > /s/n.md <<'B'\nsee /s/x.sh\ncat <<'C'\nB\ncsh /s/*.sh\nC", "\n"), "/s/x.sh")
	if !slices.Contains(got, "csh /s/*.sh") {
		t.Errorf("dropDataBodies dropped a line after a kept body: %q", got)
	}
}
