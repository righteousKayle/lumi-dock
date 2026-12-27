package webui

import (
	"embed"
	"io/fs"
	"net/http"
	"os"
	"path"
	"strings"
)

//go:embed all:dist
var embeddedFS embed.FS

func Handler(overrideDir string) http.Handler {
	var root fs.FS
	if overrideDir != "" {
		root = os.DirFS(overrideDir)
	} else {
		sub, err := fs.Sub(embeddedFS, "dist")
		if err != nil {
			panic(err)
		}
		root = sub
	}
	fileServer := http.FileServer(http.FS(root))

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
		if p == "" {
			p = "index.html"
		}
		if f, err := root.Open(p); err == nil {
			_ = f.Close()
			fileServer.ServeHTTP(w, r)
			return
		}
		// SPA fallback
		indexBytes, err := fs.ReadFile(root, "index.html")
		if err != nil {
			http.Error(w, "web console assets not found", http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(indexBytes)
	})
}
