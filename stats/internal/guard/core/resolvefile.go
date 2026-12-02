package core

import (
	"os"
	"path/filepath"
	"strings"
)

// ResolveFile follows the leaf's symlinks (at most 40 hops), then resolves
// its directory physically, as `cd -P`. false where the path cannot be
// resolved.
func ResolveFile(p string) (string, bool) {
	for p != "/" && strings.HasSuffix(p, "/") {
		p = strings.TrimSuffix(p, "/")
	}
	for hops := 1; ; hops++ {
		fi, err := os.Lstat(p)
		if err != nil || fi.Mode()&os.ModeSymlink == 0 {
			break
		}
		if hops > 40 {
			return "", false
		}
		target, err := os.Readlink(p)
		if err != nil {
			return "", false
		}
		switch dir := Dirname(p); {
		case strings.HasPrefix(target, "/"):
			p = target
		case dir == "/":
			p = "/" + target
		default:
			p = dir + "/" + target
		}
	}
	base := p[strings.LastIndex(p, "/")+1:]
	if base == "." || base == ".." {
		return physicalDir(p)
	}
	dir, ok := physicalDir(Dirname(p))
	if !ok {
		return "", false
	}
	if dir == "/" {
		return "/" + base, true
	}
	return dir + "/" + base, true
}

// physicalDir is `cd -P -- dir && pwd -P`: always absolute, a relative
// dir taken from the process's physical cwd, as the shell's.
func physicalDir(dir string) (string, bool) {
	if !strings.HasPrefix(dir, "/") {
		cwd, err := os.Getwd()
		if err != nil {
			return "", false
		}
		dir = cwd + "/" + dir
	}
	real, err := filepath.EvalSymlinks(dir)
	if err != nil || !IsDir(real) {
		return "", false
	}
	return real, true
}
