// Package web serves the embedded React dashboard (M2 task 1.1-1.2).
//
// The bundle lives in `dist/`, embedded with `go:embed`, so a built binary
// carries the UI and needs no CDN, no npm at runtime, and no second process.
// A PLACEHOLDER `dist/index.html` is committed, which is what keeps
// `go build ./...` working on a machine with no npm installed: the embed
// directive always has a directory and an index to point at, and a release
// build simply overwrites dist/ with the real Vite output.
package web

import (
	"embed"
	"io/fs"
)

// dist holds the built dashboard. The `all:` prefix keeps dot-files (e.g. a
// generated `.vite` manifest) in the embed rather than silently dropping them.
//
//go:embed all:dist
var dist embed.FS

// Assets returns the dashboard file tree rooted at the bundle (so "index.html",
// not "dist/index.html"). It never returns nil: the committed placeholder
// guarantees a usable tree.
func Assets() fs.FS {
	sub, err := fs.Sub(dist, "dist")
	if err != nil {
		// Unreachable: "dist" is embedded at compile time.
		panic("web: embedded dist missing: " + err.Error())
	}
	return sub
}

// HasIndex reports whether the embedded tree carries a non-empty index.html.
// An empty or missing index means the embed is broken and the dashboard would
// serve a blank page — cheaper to catch in a test than in a browser.
func HasIndex() bool {
	b, err := fs.ReadFile(Assets(), indexFile)
	return err == nil && len(b) > 0
}

// HasBundle reports whether the real built bundle is present (as opposed to the
// committed placeholder alone). It is what /api/capabilities uses to tell a
// client that the shell it just loaded is a placeholder, not the app.
func HasBundle() bool {
	entries, err := fs.ReadDir(Assets(), "assets")
	return err == nil && len(entries) > 0
}
