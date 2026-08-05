package webui

import (
	"bytes"
	"compress/gzip"
	"embed"
	"io/fs"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"
)

//go:embed all:dist
var assets embed.FS

func acceptsGzip(value string) bool {
	for _, item := range strings.Split(value, ",") {
		parts := strings.Split(item, ";")
		encoding := strings.ToLower(strings.TrimSpace(parts[0]))
		if encoding != "gzip" && encoding != "*" {
			continue
		}
		quality := 1.0
		for _, parameter := range parts[1:] {
			name, raw, found := strings.Cut(strings.TrimSpace(parameter), "=")
			if !found || !strings.EqualFold(strings.TrimSpace(name), "q") {
				continue
			}
			parsed, err := strconv.ParseFloat(strings.TrimSpace(raw), 64)
			if err != nil {
				quality = 0
			} else {
				quality = parsed
			}
		}
		if quality > 0 {
			return true
		}
	}
	return false
}

func compressedAssets(root fs.FS) map[string][]byte {
	result := make(map[string][]byte)
	_ = fs.WalkDir(root, "assets", func(name string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil || entry.IsDir() {
			return nil
		}
		content, err := fs.ReadFile(root, name)
		if err != nil || len(content) < 1024 {
			return nil
		}
		var buffer bytes.Buffer
		writer := gzip.NewWriter(&buffer)
		if _, err = writer.Write(content); err != nil {
			return nil
		}
		if err = writer.Close(); err != nil || buffer.Len() >= len(content) {
			return nil
		}
		result[name] = append([]byte(nil), buffer.Bytes()...)
		return nil
	})
	return result
}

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
	gzipAssets := compressedAssets(root)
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
				if compressed, ok := gzipAssets[cleaned]; ok {
					response.Header().Add("Vary", "Accept-Encoding")
					if request.Header.Get("Range") == "" && acceptsGzip(request.Header.Get("Accept-Encoding")) {
						response.Header().Set("Content-Encoding", "gzip")
						http.ServeContent(response, request, path.Base(cleaned), time.Time{}, bytes.NewReader(compressed))
						return
					}
				}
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
