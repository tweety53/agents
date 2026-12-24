package core

import "strings"

// SanitizeDisplay is the bash libraries' display sanitizer: text (stdin) to
// stdout, one line at a time, with every C0 control byte, DEL and backslash rendered as visible
// text, and every line — the last one included — ending in "\n". Every line a
// caller prints through it quotes text a pull request can edit, so text
// holding an escape sequence would otherwise write that sequence to the
// operator's terminal — a forged-verdict hazard. ESCAPED, NOT STRIPPED AND NOT
// REFUSED: stripping rewrites the text the operator is sent to go and fix,
// and refusing hands whoever edited the file a way to suppress a real
// finding.
//
// Not Sanitize: the bash's awk ends a line at a NUL byte (its escape table
// starts at 1, and the one-true-awk's strings are NUL-terminated), where
// Sanitize escapes the NUL and keeps the rest.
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
