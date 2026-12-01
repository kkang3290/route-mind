//go:build console

package webui

import (
	"embed"
	"io/fs"
	"net/http"
)

// A console build intentionally fails when frontend assets were not built.
//
//go:embed dist
var files embed.FS

func Handler() http.Handler {
	assets, e := fs.Sub(files, "dist")
	if e != nil {
		panic(e)
	}
	return New(assets)
}
