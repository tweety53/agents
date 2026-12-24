// changename.go holds the change-name helper several guards share.

package core

import "strings"

// PlainChangeName is the allowlist for a change name: it cannot leave the
// repository (no `/`, so the symlink-following file tests stay on these paths)
// and holds no glob metacharacter. The allowed characters are enumerated and
// compared byte by byte, never written as ranges, so no locale's collation can
// widen them. An empty name is refused here rather than indexed.
func PlainChangeName(name string) bool {
	if name == "" || strings.IndexByte(ccAllowFirst, name[0]) < 0 {
		return false
	}
	for i := 0; i < len(name); i++ {
		if strings.IndexByte(ccAllowRest, name[i]) < 0 {
			return false
		}
	}
	return true
}

const (
	ccAllowFirst = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
	ccAllowRest  = ccAllowFirst + "._-"
)
