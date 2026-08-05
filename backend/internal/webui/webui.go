package webui

import (
	"bytes"
	"embed"
	"io/fs"
	"net/http"
	"path"
	"strings"
	"time"
)

//go:embed all:dist
var assets embed.FS

func Handler() http.Handler {
	root, err := fs.Sub(assets, "dist")
	if err != nil {
		panic(err)
	}
	files := http.FileServer(http.FS(root))
	index, err := fs.ReadFile(root, "index.html")
	if err != nil {
		panic(err)
	}
	serveIndex := func(response http.ResponseWriter, request *http.Request) {
		response.Header().Set("Cache-Control", "no-cache")
		http.ServeContent(response, request, "index.html", time.Time{}, bytes.NewReader(index))
	}
	return http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		cleaned := strings.TrimPrefix(path.Clean("/"+request.URL.Path), "/")
		if cleaned == "." || cleaned == "" {
			serveIndex(response, request)
			return
		}
		info, statErr := fs.Stat(root, cleaned)
		if statErr == nil && !info.IsDir() {
			if strings.HasPrefix(cleaned, "assets/") {
				response.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
			} else {
				response.Header().Set("Cache-Control", "no-cache")
			}
			clone := request.Clone(request.Context())
			clone.URL.Path = "/" + cleaned
			files.ServeHTTP(response, clone)
			return
		}
		if !strings.Contains(path.Base(cleaned), ".") && strings.Contains(request.Header.Get("Accept"), "text/html") {
			serveIndex(response, request)
			return
		}
		http.NotFound(response, request)
	})
}
