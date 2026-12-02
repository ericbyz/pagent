// Package web embeds the built SPA so the host ships as a single static
// binary. Run `npm run build` in this directory before building the host;
// dist/.keep only makes the empty directory visible to go:embed.
package web

import (
	"embed"
	"io/fs"
)

//go:embed all:dist
var dist embed.FS

// Dist returns the root of the built web UI.
func Dist() fs.FS {
	sub, err := fs.Sub(dist, "dist")
	if err != nil {
		// Cannot happen: dist is a directory compiled into the binary.
		panic(err)
	}
	return sub
}
