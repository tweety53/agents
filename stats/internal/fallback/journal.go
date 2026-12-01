package fallback

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
)

// RecordJournalPath is a change's record journal, beside its state
// directory entry. Nothing appends to it any more -- the CLI fails loudly
// when flowd cannot be reached -- but a journal a CLI predating that left
// behind is still counted by the Run timings view (internal/api), and
// `flow setup global` names every such file, since nothing replays it.
func RecordJournalPath(root, projectKey, name string) string {
	return JournalFilePath(root, projectKey, name) + ".record"
}

// CountJournalEntries counts the complete JSON-Lines entries in the journal
// at path. An absent file is 0. Whatever trails the last newline is a
// write that died mid-syscall, never an entry; blank lines carry nothing.
func CountJournalEntries(path string) (int, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return 0, nil
		}
		return 0, err
	}
	n := 0
	for {
		idx := bytes.IndexByte(raw, '\n')
		if idx < 0 {
			break
		}
		if len(bytes.TrimSpace(raw[:idx])) > 0 {
			n++
		}
		raw = raw[idx+1:]
	}
	return n, nil
}
