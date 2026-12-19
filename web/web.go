// Package web holds the embedded single-page console for the ledger.
package web

import "embed"

// FS carries the console's static files.
//
//go:embed index.html app.css app.js
var FS embed.FS
