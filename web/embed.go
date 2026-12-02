// Package web serves the embedded single-page web UI.
package web

import (
	"embed"
	"io/fs"
	"net/http"
	"path"
	"strings"
)

//go:embed static
var staticFiles embed.FS

const notBuiltHTML = `<!doctype html>
<html lang="en"><head><meta charset="utf-8"><title>Morse</title></head>
<body><p>The Morse web UI was not included in this build. Run <code>make web</code>,
then rebuild. The API is available at <a href="/api/docs">/api/docs</a>.</p></body></html>
`

// ServeStatic returns an http.Handler that serves the embedded SPA.
func ServeStatic() http.Handler {
	indexHTML, err := staticFiles.ReadFile("static/index.html")
	if err != nil {
		// The frontend was not built before `go build` (a fresh clone
		// embeds only placeholder.txt). The API still works.
		indexHTML = []byte(notBuiltHTML)
	}

	sub, err := fs.Sub(staticFiles, "static")
	if err != nil {
		panic("web: could not sub embedded static FS: " + err.Error())
	}
	fileServer := http.FileServer(http.FS(sub))

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := path.Clean("/" + r.URL.Path)

		if strings.HasPrefix(p, "/assets/") {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
			fileServer.ServeHTTP(w, r)
			return
		}

		if p != "/" && p != "/index.html" {
			f, err := sub.Open(strings.TrimPrefix(p, "/"))
			if err == nil {
				f.Close()
				fileServer.ServeHTTP(w, r)
				return
			}
		}

		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(indexHTML)
	})
}
