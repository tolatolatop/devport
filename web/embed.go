// Package web embeds the browser assets served by DevPort.
package web

import "embed"

// Files contains only public assets, with paths relative to the web root.
//
//go:embed *.html *.css *.js *.svg vendor
var Files embed.FS
