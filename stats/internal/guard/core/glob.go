package core

import (
	"regexp"
	"strings"
)

// GlobRegexp anchors glob as a regexp, a leading `./` then `/` stripped: `**`
// spans `/`, `*` stays in one segment, `?` is one non-`/` byte, all else is
// literal. It matches byte by byte: run the path through BytesAsRunes too, so
// a non-UTF-8 byte is an ordinary character.
func GlobRegexp(glob string) *regexp.Regexp {
	glob = strings.TrimPrefix(strings.TrimPrefix(glob, "./"), "/")
	var b strings.Builder
	b.WriteString("^")
	for i := 0; i < len(glob); i++ {
		switch c := glob[i]; c {
		case '*':
			if i+1 < len(glob) && glob[i+1] == '*' {
				b.WriteString(".*")
				i++
				continue
			}
			b.WriteString("[^/]*")
		case '?':
			b.WriteString("[^/]")
		case '.', '+', '(', ')', '{', '}', '|', '^', '$', '\\', '[', ']':
			b.WriteByte('\\')
			b.WriteByte(c)
		default:
			b.WriteRune(rune(c))
		}
	}
	b.WriteString("$")
	return regexp.MustCompile(b.String())
}

// BytesAsRunes maps each byte of s to the rune of the same value, so a
// regexp over the result matches byte by byte.
func BytesAsRunes(s string) string {
	r := make([]rune, len(s))
	for i := 0; i < len(s); i++ {
		r[i] = rune(s[i])
	}
	return string(r)
}
