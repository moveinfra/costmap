// Package web holds the local web page of CostMap: plain HTML, CSS and JavaScript without a build step. The page
// talks only to the HTTP API of internal/server and makes no request to any other host. The same files also run as
// the static demo of the website (internal/staticdemo), which reads the demo's answers from files instead.
package web

import "embed"

// FS contains index.html, app.js and app.css. The server serves them from the root path.
//
//go:embed index.html app.js app.css
var FS embed.FS
