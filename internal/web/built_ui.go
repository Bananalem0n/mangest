//go:build ui

package web

import (
	"embed"
	"io/fs"
)

// dist is web/dist, copied here by scripts/build.sh before go build -tags
// ui. "all:" keeps files whose names start with "_", which Vite may give a
// shared bundle.
//
//go:embed all:dist
var dist embed.FS

// Built returns the page built into this binary.
func Built() fs.FS {
	sub, err := fs.Sub(dist, "dist")
	if err != nil {
		// fs.Sub fails only for an invalid name, and "dist" is valid.
		panic(err)
	}
	return sub
}
