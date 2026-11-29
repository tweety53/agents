package caller

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// The record the block-unsafe-commands hook keeps, and the lookup a process makes in it.
//
// The harness names the agent only in a hook payload, and a hook that rewrites the command
// (`updatedInput`) voids the auto-mode check the harness already ran on it, refusing the call. So
// the hook changes nothing: it writes `<agent>\n<command>` to Dir/<session>/<sha256 of command>
// for every Bash call naming `flow`, the main thread as "". The harness runs a call as a shell
// whose command line carries the command (`eval '<command>'`), so a process finds its agent by
// walking up its own ancestors (`ps`) and taking, from the first one that carries any, the longest
// recorded command that ancestor's command line contains — the newest of equal ones. `ps` shows a
// newline, a tab or a non-ASCII byte as an octal escape (macOS) or `?` (procps), so both sides are
// compared with every such byte and escape read as `?` (canon).
//
// ponytail: two agents sending byte-identical command text at the same moment share whichever
// record is newer; a hook or harness that reshapes the command line falls back to the main
// thread's token. Records older than a day are pruned on each write.

var plainWord = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// Dir is the record directory under home, "" when home is.
func Dir(home string) string {
	if home == "" {
		return ""
	}
	return filepath.Join(home, ".cache", "flow", "caller-agent")
}

// Record notes that agent ("" for the main thread) sent command in session. An agent id that is
// not a plain word is recorded as the main thread's; a session that is not one is not recorded.
func Record(dir, session, agent, command string) error {
	if dir == "" || !plainWord.MatchString(session) {
		return nil
	}
	if !plainWord.MatchString(agent) {
		agent = ""
	}
	sdir := filepath.Join(dir, session)
	if err := os.MkdirAll(sdir, 0o700); err != nil {
		return err
	}
	sum := sha256.Sum256([]byte(command))
	tmp, err := os.CreateTemp(sdir, ".tmp-*")
	if err != nil {
		return err
	}
	_, werr := tmp.WriteString(agent + "\n" + command)
	if cerr := tmp.Close(); werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Rename(tmp.Name(), filepath.Join(sdir, hex.EncodeToString(sum[:16])))
	}
	if werr != nil {
		_ = os.Remove(tmp.Name())
		return werr
	}
	if entries, err := os.ReadDir(sdir); err == nil {
		for _, e := range entries {
			if info, err := e.Info(); err == nil && time.Since(info.ModTime()) > 24*time.Hour {
				_ = os.Remove(filepath.Join(sdir, e.Name()))
			}
		}
	}
	return nil
}

// Recorded is the agent of the longest command recorded in session that args, a shell's command
// line, contains raw or single-quoted, the newest of equal ones; ok is false when none is.
func Recorded(dir, session, args string) (agent string, ok bool) {
	if dir == "" || !plainWord.MatchString(session) {
		return "", false
	}
	sdir := filepath.Join(dir, session)
	entries, err := os.ReadDir(sdir)
	if err != nil {
		return "", false
	}
	args = canon(args)
	best, bestAt := -1, time.Time{}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(sdir, e.Name()))
		info, ierr := e.Info()
		if err != nil || ierr != nil {
			continue
		}
		a, command, found := strings.Cut(string(data), "\n")
		if !found || command == "" || len(command) < best {
			continue
		}
		if !strings.Contains(args, canon(command)) && !strings.Contains(args, canon(strings.ReplaceAll(command, "'", `'"'"'`))) {
			continue
		}
		if len(command) > best || info.ModTime().After(bestAt) {
			agent, ok, best, bestAt = a, true, len(command), info.ModTime()
		}
	}
	return agent, ok
}

// canon is s with every `\ooo` octal escape and every byte outside printable ASCII read as `?`.
func canon(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c == '\\' && i+3 < len(s) && isOctal(s[i+1]) && isOctal(s[i+2]) && isOctal(s[i+3]):
			b.WriteByte('?')
			i += 3
		case c < 0x20 || c > 0x7e:
			b.WriteByte('?')
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

func isOctal(c byte) bool { return c >= '0' && c <= '7' }

// lookup is the agent the hook recorded for the shell this process runs under, "" when none is.
func lookup(getenv func(string) string) string {
	dir, session := Dir(getenv("HOME")), getenv(SessionEnv)
	if dir == "" || session == "" {
		return ""
	}
	if _, err := os.Stat(filepath.Join(dir, session)); err != nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	pid := os.Getppid()
	for range 16 {
		if pid <= 1 {
			break
		}
		out, err := exec.CommandContext(ctx, "ps", "-ww", "-o", "ppid=,args=", "-p", strconv.Itoa(pid)).Output()
		if err != nil {
			break
		}
		ppid, args, _ := strings.Cut(strings.TrimSpace(string(out)), " ")
		if agent, ok := Recorded(dir, session, args); ok {
			return agent
		}
		if pid, err = strconv.Atoi(ppid); err != nil {
			break
		}
	}
	return ""
}
