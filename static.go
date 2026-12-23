package main

import (
	"bytes"
	"compress/gzip"
	"embed"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"strings"
	"sync"
)

//go:embed web
var ui embed.FS

func (a *App) staticRoutes() {
	files, err := fs.Sub(ui, "web")
	check(err)
	check(fs.WalkDir(files, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		route := name
		if name == "index.html" {
			route = "{$}"
		}
		raw := sync.OnceValue(func() []byte { b, err := fs.ReadFile(files, name); check(err); return b })
		compressed := sync.OnceValue(func() []byte {
			var b bytes.Buffer
			z := gzip.NewWriter(&b)
			z.Write(raw())
			z.Close()
			return b.Bytes()
		})
		a.mux.HandleFunc("GET /"+route, func(w http.ResponseWriter, r *http.Request) {
			b := raw()
			w.Header().Set("Content-Type", mime.TypeByExtension(path.Ext(name)))
			w.Header().Set("Vary", "Accept-Encoding")
			if len(b) > 1024 && strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
				b = compressed()
				w.Header().Set("Content-Encoding", "gzip")
			}
			if strings.HasPrefix(name, "vendor/") {
				w.Header().Set("Cache-Control", "private, max-age=86400")
			}
			w.Write(b)
		})
		return nil
	}))
}
