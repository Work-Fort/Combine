//go:build !ui

// Package web holds the Combine web UI (a SolidJS 2 module-federation remote).
package web

import "embed"

// Dist is empty when built without the "ui" tag: GET /ui/health then answers
// 503 (service reachable, UI not built). Build the UI with `mise run build:web`
// and compile with -tags ui to embed it.
var Dist embed.FS
