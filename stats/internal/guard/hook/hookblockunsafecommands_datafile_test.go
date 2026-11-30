package hook

import (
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
