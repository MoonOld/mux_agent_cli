package webui

import (
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestHandlerServesIndexAssetsAndSPAFallback(t *testing.T) {
	handler := Handler()
	request := func(path, accept string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "http://localhost"+path, nil)
		if accept != "" {
			req.Header.Set("Accept", accept)
		}
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, req)
		return response
	}

	root := request("/", "text/html")
	if root.Code != http.StatusOK || !strings.Contains(root.Body.String(), `<div id="root"></div>`) {
		t.Fatalf("root response = %d %q", root.Code, root.Body.String())
	}
	if root.Header().Get("Cache-Control") != "no-cache" {
		t.Errorf("root Cache-Control = %q", root.Header().Get("Cache-Control"))
	}

	fallback := request("/console/session", "text/html")
	if fallback.Code != http.StatusOK || !strings.Contains(fallback.Body.String(), `<div id="root"></div>`) {
		t.Errorf("SPA fallback = %d %q", fallback.Code, fallback.Body.String())
	}
	if missing := request("/missing.js", "*/*"); missing.Code != http.StatusNotFound {
		t.Errorf("missing asset status = %d", missing.Code)
	}

	matches, err := fs.Glob(assets, "dist/assets/*.js")
	if err != nil || len(matches) == 0 {
		t.Fatalf("embedded JS assets = %q, %v", matches, err)
	}
	asset := request("/"+strings.TrimPrefix(matches[0], "dist/"), "*/*")
	if asset.Code != http.StatusOK || asset.Header().Get("Cache-Control") != "public, max-age=31536000, immutable" {
		t.Errorf("asset response = %d, cache = %q", asset.Code, asset.Header().Get("Cache-Control"))
	}
}
