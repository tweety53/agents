package core

import (
	"path/filepath"
	"strings"
)

// DesignRepoRow parses the project's `design repo` row, `<clone> <remote>`,
// the clone resolved against root.
func DesignRepoRow(root string, cells map[string]string) (clone, remote string, ok bool) {
	f := strings.Fields(strings.ReplaceAll(cells["design repo"], "`", ""))
	if len(f) != 2 {
		return "", "", false
	}
	clone = f[0]
	if !filepath.IsAbs(clone) {
		clone = filepath.Join(root, clone)
	}
	return clone, f[1], true
}
