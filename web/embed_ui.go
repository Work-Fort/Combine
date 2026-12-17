//go:build ui

// Package web holds the Combine web UI (a SolidJS 2 module-federation remote).
package web

import "embed"

// Dist holds the Vite build output. Built via:
//
//	mise run build:web
//	go build -tags ui
//
//go:embed all:dist
var Dist embed.FS
