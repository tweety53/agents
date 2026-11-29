package caller

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

// One agent's calls share a token, two agents of one session get two, and
// no harness session leaves the token to the caller.
func TestToken(t *testing.T) {
	main := Token(env(map[string]string{SessionEnv: "s1"}))
	sub := Token(env(map[string]string{SessionEnv: "s1", AgentEnv: "a9"}))
	if main != "cc-s1-main" || sub != "cc-s1-a9" {
		t.Errorf("tokens = %q, %q; want cc-s1-main, cc-s1-a9", main, sub)
	}
	if got := Token(env(map[string]string{AgentEnv: "a9"})); got != "" {
		t.Errorf("no session: token %q, want empty", got)
	}
	if got := For("s1", ""); got != main {
		t.Errorf("For(s1, \"\") = %q, want %q", got, main)
	}
}

func TestStrip(t *testing.T) {
	for _, c := range []struct {
		in, out []string
		agent   string
	}{
		{[]string{Flag, "a9", "stage", "begin"}, []string{"stage", "begin"}, "a9"},
		{[]string{"stage", "begin"}, []string{"stage", "begin"}, ""},
		{[]string{Flag}, []string{Flag}, ""},
		// Two pairs: both go, the first id wins.
		{[]string{Flag, "hook", Flag, "own", "run-verify-list", "wt", "lint"}, []string{"run-verify-list", "wt", "lint"}, "hook"},
	} {
		out, agent := Strip(c.in)
		if !slices.Equal(out, c.out) || agent != c.agent {
			t.Errorf("Strip(%q) = %q, %q; want %q, %q", c.in, out, agent, c.out, c.agent)
		}
	}
}

// The hook records each flow command with the agent that sent it; a process finds its own by the
// command line of the shell the harness ran: the longest recorded command that shell's eval quotes,
// the newest of equal ones, the main thread's record ("") as much as a subagent's.
func TestRecordedFindsTheCallingShellsCommand(t *testing.T) {
	dir := t.TempDir()
	for _, r := range [][2]string{
		{"a7", "flow stage end x"},
		{"", "cd /w && flow stage end x"},
		{"b2", "flow record summary -file - <<'EOF'\nit's done\nEOF"},
	} {
		if err := Record(dir, "s1", r[0], r[1]); err != nil {
			t.Fatal(err)
		}
	}
	wrap := func(cmd string) string {
		return "/bin/zsh -c source snap.sh && eval '" + strings.ReplaceAll(cmd, "'", `'"'"'`) + "' < /dev/null && pwd -P >| /tmp/cwd"
	}
	for _, c := range []struct {
		args, agent string
		ok          bool
	}{
		{wrap("flow stage end x"), "a7", true},
		{wrap("cd /w && flow stage end x"), "", true},
		{wrap("flow record summary -file - <<'EOF'\nit's done\nEOF"), "b2", true},
		{wrap("flow state list"), "", false},
	} {
		if agent, ok := Recorded(dir, "s1", c.args); agent != c.agent || ok != c.ok {
			t.Errorf("Recorded(%q) = %q, %v; want %q, %v", c.args, agent, ok, c.agent, c.ok)
		}
	}
	if _, ok := Recorded(dir, "s2", wrap("flow stage end x")); ok {
		t.Error("another session's record matched")
	}
	if err := Record(dir, "s1", "c3", "flow stage end x"); err != nil {
		t.Fatal(err)
	}
	if agent, _ := Recorded(dir, "s1", wrap("flow stage end x")); agent != "c3" {
		t.Errorf("re-recorded command: agent %q, want c3", agent)
	}
}

// Token finds the agent through the real process tree: a process whose shell ran a recorded
// command carries that command's agent, with no flag and no environment naming it.
func TestTokenReadsTheCallingShell(t *testing.T) {
	if os.Getenv("CALLER_HELPER") == "1" {
		fmt.Println(Token(os.Getenv))
		return
	}
	home := t.TempDir()
	// A newline and a non-ASCII byte, which ps shows escaped, as a heredoc or a dash in a command does.
	cmd := "CALLER_HELPER=1 " + os.Args[0] + " -test.run='^TestTokenReadsTheCallingShell$' # it's — run\n:"
	if err := Record(filepath.Join(home, ".cache", "flow", "caller-agent"), "s9", "a7", cmd); err != nil {
		t.Fatal(err)
	}
	sh := exec.Command("/bin/sh", "-c", "eval '"+strings.ReplaceAll(cmd, "'", `'"'"'`)+"' < /dev/null")
	sh.Env = append(os.Environ(), "HOME="+home, SessionEnv+"=s9", AgentEnv+"=")
	out, err := sh.Output()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if got := strings.SplitN(string(out), "\n", 2)[0]; got != "cc-s9-a7" {
		t.Errorf("token %q, want cc-s9-a7", got)
	}
}
