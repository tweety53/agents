// Package web embeds the built SPA (stats/web, built by Vite) into the flowd
// binary and serves it, falling back to index.html for client-side routing.
// A missing or empty dist/ fails the build at the embed directive. Vite's
// build.outDir is dist/ here because an embed pattern cannot climb with "../".
package web

import (
	"embed"
	"fmt"
	"io/fs"
	"net/http"
	"path"
	"strings"
)

//go:embed all:dist
var distFS embed.FS

// FS returns the embedded SPA build, rooted so that "index.html" names the
// app's entry point. It fails when index.html is absent: a partial dist/ passes
// the embed check and would otherwise 404 on "/" only at request time.
func FS() (fs.FS, error) {
	sub, err := fs.Sub(distFS, "dist")
	if err != nil {
		return nil, fmt.Errorf("web: dist subtree: %w", err)
	}
	if _, err := fs.Stat(sub, "index.html"); err != nil {
		return nil, fmt.Errorf("web: embedded build has no index.html (was `vite build` run before `go build`?): %w", err)
	}
	return sub, nil
}

// Handler serves fsys (as returned by FS) as the SPA: an existing file is
// served as itself, any other request is answered with index.html. It knows
// nothing of "/api/": the caller must register its own catch-all for unmatched
// API routes (internal/api/server.go), or they are answered with index.html.
func Handler(fsys fs.FS) (http.Handler, error) {
	indexHTML, err := fs.ReadFile(fsys, "index.html")
	if err != nil {
		return nil, fmt.Errorf("web: reading embedded index.html: %w", err)
	}

	fileServer := http.FileServer(http.FS(fsys))

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
		if name == "" || name == "." {
			name = "index.html"
		}

		if _, err := fs.Stat(fsys, name); err != nil {
			// Not a file the build produced -- hand it to the SPA's own
			// router rather than returning a bare 404: everything under
			// "/" that isn't a real static asset is a client-side route
			// by definition, on this daemon's own routing split.
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(indexHTML)
			return
		}
		fileServer.ServeHTTP(w, r)
	}), nil
}
