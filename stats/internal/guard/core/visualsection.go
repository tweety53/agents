package core

import "strings"

// SanitizeDisplay renders each line's C0 bytes, DEL and backslash as visible
// text, every line ending in "\n": callers quote text a pull request can edit,
// which could otherwise forge a verdict on the terminal. Escaped, never
// stripped or refused, so an edit cannot hide a real finding.
// Unlike Sanitize, a line ends at its first NUL byte.
func SanitizeDisplay(text string) string {
	var b strings.Builder
	for _, line := range AwkRecords(text) {
		if i := strings.IndexByte(line, 0); i >= 0 {
			line = line[:i]
		}
		b.WriteString(Sanitize(line))
		b.WriteByte('\n')
	}
	return b.String()
}

// AwkRecords splits text into awk's newline-separated records: a final "\n"
// ends the last record rather than opening an empty one.
func AwkRecords(text string) []string {
	if text == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(text, "\n"), "\n")
}
