package main

import (
	_ "embed"
	"net/http"
)

//go:embed tracker.js
var trackerJS []byte

// sdkHandler serves the BehaviourLens tracker SDK at GET /sdk/tracker.js.
// The file is embedded at compile time — zero runtime dependencies.
func sdkHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=3600")
	w.Write(trackerJS)
}
