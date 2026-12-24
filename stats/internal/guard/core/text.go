// text.go holds the text helpers several guards share.

package core

import (
	"fmt"
	"strings"
)

// Lines splits a file's content the way `while IFS= read -r line || [ -n
// "$line" ]` reads it: a trailing newline does not add an empty last line.
func Lines(b []byte) []string {
	if len(b) == 0 {
		return nil
	}
	return strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
}

// LocaleSort is `sort` (or `sort -u`) over lines, exec'd rather than
// reimplemented: its order is the locale's collation (en_US.UTF-8 on macOS
// does not order upper case before lower case), which no byte comparison
// reproduces, and the guard's output order is its.
func LocaleSort(env Env, lines []string, unique bool) ([]string, error) {
	if unique {
		return crSortSep(env, lines, "\n", "-u")
	}
	return crSortSep(env, lines, "\n")
}

// Sanitize renders every C0 byte but the line-ending newline, DEL and
// backslash visibly, since a control byte in quoted text can rewrite what the
// terminal shows. Escaped, not stripped, so a name stays findable; `\` is
// escaped too, keeping the encoding injective. Bytes 0x80-0xFF pass through,
// so UTF-8 names print as they are.
func Sanitize(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '\\':
			b.WriteString(`\\`)
		case c == '\n':
			b.WriteByte(c)
		case c < 0x20 || c == 0x7f:
			fmt.Fprintf(&b, `\x%02x`, c)
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

// ASCIILower is grep -i / awk tolower over an ASCII pattern: only A-Z fold.
func ASCIILower(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'A' && r <= 'Z' {
			return r + 'a' - 'A'
		}
		return r
	}, s)
}

// crSortSep is LocaleSort over lines joined and terminated by sep, sort run with
// args (`-z` for a NUL separator); the caller's collation variables are the
// only environment sort sees.
func crSortSep(env Env, lines []string, sep string, args ...string) ([]string, error) {
	if len(lines) < 2 {
		return lines, nil
	}
	bin, ok := LookPath(env, "sort")
	if !ok {
		return nil, fmt.Errorf("no sort on PATH")
	}
	c := Call{Name: bin, Args: args, Env: []string{}}
	for _, k := range []string{"LANG", "LC_ALL", "LC_COLLATE", "LC_CTYPE"} {
		if v, set := env.LookupEnv(k); set {
			c.Env = append(c.Env, k+"="+v)
		}
	}
	c.Stdin = strings.NewReader(strings.Join(lines, sep) + sep)
	r := Runner(env)(c)
	switch {
	case r.Err != nil:
		return nil, fmt.Errorf("sort: %v", r.Err)
	case r.Code != 0:
		return nil, fmt.Errorf("sort: exit status %d", r.Code)
	}
	return strings.Split(strings.TrimSuffix(string(r.Stdout), sep), sep), nil
}
