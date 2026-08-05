package webui

import (
	"compress/gzip"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestHandlerServesIndexAssetsAndSPAFallback(t *testing.T) {
	handler := Handler()
	request := func(path, accept, acceptEncoding string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "http://localhost"+path, nil)
		if accept != "" {
			req.Header.Set("Accept", accept)
		}
		if acceptEncoding != "" {
			req.Header.Set("Accept-Encoding", acceptEncoding)
		}
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, req)
		return response
	}

	root := request("/", "text/html", "")
	if root.Code != http.StatusOK || !strings.Contains(root.Body.String(), `id="app-loading"`) {
		t.Fatalf("root response = %d %q", root.Code, root.Body.String())
	}
	if root.Header().Get("Cache-Control") != "no-cache" {
		t.Errorf("root Cache-Control = %q", root.Header().Get("Cache-Control"))
	}

	fallback := request("/console/session", "text/html", "")
	if fallback.Code != http.StatusOK || !strings.Contains(fallback.Body.String(), `id="app-loading"`) {
		t.Errorf("SPA fallback = %d %q", fallback.Code, fallback.Body.String())
	}
	if missing := request("/missing.js", "*/*", ""); missing.Code != http.StatusNotFound {
		t.Errorf("missing asset status = %d", missing.Code)
	}

	matches, err := fs.Glob(assets, "dist/assets/*.js")
	if err != nil || len(matches) == 0 {
		t.Fatalf("embedded JS assets = %q, %v", matches, err)
	}
	assetPath := strings.TrimPrefix(matches[0], "dist/")
	asset := request("/"+assetPath, "*/*", "")
	if asset.Code != http.StatusOK || asset.Header().Get("Cache-Control") != "public, max-age=31536000, immutable" {
		t.Errorf("asset response = %d, cache = %q", asset.Code, asset.Header().Get("Cache-Control"))
	}

	raw, err := fs.ReadFile(assets, matches[0])
	if err != nil {
		t.Fatal(err)
	}
	compressed := request("/"+assetPath, "*/*", "br, gzip")
	if compressed.Code != http.StatusOK || compressed.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("compressed asset = %d, encoding = %q", compressed.Code, compressed.Header().Get("Content-Encoding"))
	}
	if !strings.Contains(compressed.Header().Get("Vary"), "Accept-Encoding") {
		t.Errorf("compressed Vary = %q", compressed.Header().Get("Vary"))
	}
	reader, err := gzip.NewReader(compressed.Body)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
	if string(decoded) != string(raw) {
		t.Error("compressed asset did not decode to the embedded source")
	}
	identity := request("/"+assetPath, "*/*", "gzip;q=0")
	if identity.Header().Get("Content-Encoding") != "" || identity.Body.String() != string(raw) {
		t.Error("gzip;q=0 should return the identity representation")
	}
}
