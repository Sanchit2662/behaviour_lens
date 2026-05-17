package main

import (
	"embed"
	"io/fs"
	"net/http"
	"strings"
)

//go:embed ui
var uiFiles embed.FS

// uiHandler returns an http.Handler that serves the embedded frontend SPA.
// For any path that doesn't map to a real file (e.g. /settings, /users/foo),
// it falls back to index.html so the React router can handle the route client-side.
func uiHandler() http.Handler {
	sub, err := fs.Sub(uiFiles, "ui")
	if err != nil {
		// Should never happen — the embed directive guarantees the directory exists.
		panic("ui embed: " + err.Error())
	}

	fileServer := http.FileServer(http.FS(sub))

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Clean the path and check whether the file exists in the embedded FS.
		path := strings.TrimPrefix(r.URL.Path, "/")
		if path == "" {
			path = "index.html"
		}

		_, err := sub.Open(path)
		if err != nil {
			// File not found → hand off to index.html (SPA client-side routing).
			r2 := r.Clone(r.Context())
			r2.URL.Path = "/"
			fileServer.ServeHTTP(w, r2)
			return
		}

		fileServer.ServeHTTP(w, r)
	})
}
