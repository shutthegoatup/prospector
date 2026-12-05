// Package web hands the Go side what the web build and the server share.
package web

import (
	"embed"
	"io/fs"
)

// Locales is locales.json: the languages Prospector speaks, which the web build
// compiles catalogues for and the server chooses among.
//
//go:embed locales.json
var Locales []byte

// Pages is pages.json: the app's pages, each of which the server answers with the shell
// and web/src/router.tsx routes.
//
//go:embed pages.json
var Pages []byte

// dist holds a committed .gitkeep, so Go builds before the web build has filled it;
// the build empties dist and copies it back from public/.
//
//go:embed all:dist
var dist embed.FS

// Dist is what the web build writes, served under /assets/.
var Dist, _ = fs.Sub(dist, "dist")
