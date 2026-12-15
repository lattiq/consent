package api

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/lattiq/consent/backend/openapi"
)

func TestSpecIsAlwaysServed(t *testing.T) {
	h := (&Server{Log: debugLogger(io.Discard)}).Handler()
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/openapi.yaml", nil))
	if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "application/yaml" || !bytes.Equal(w.Body.Bytes(), openapi.Spec) {
		t.Fatalf("/openapi.yaml: %d %q, %d bytes", w.Code, w.Header().Get("Content-Type"), w.Body.Len())
	}
}

func TestDocsOffByDefault(t *testing.T) {
	h := (&Server{Log: debugLogger(io.Discard)}).Handler()
	for _, path := range []string{"/docs", "/docs/app.js"} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Code != http.StatusNotFound {
			t.Errorf("%s without --docs: %d, want 404", path, w.Code)
		}
	}
}

func TestDocsWhenOn(t *testing.T) {
	h := (&Server{Log: debugLogger(io.Discard), Docs: true}).Handler()
	get := func(path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		return w
	}

	page := get("/docs")
	if page.Code != http.StatusOK || !strings.HasPrefix(page.Header().Get("Content-Type"), "text/html") {
		t.Fatalf("/docs: %d %q", page.Code, page.Header().Get("Content-Type"))
	}
	csp := page.Header().Get("Content-Security-Policy")
	for _, want := range []string{"script-src 'self' https://cdn.jsdelivr.net;", "connect-src 'self';", "frame-ancestors 'none'"} {
		if !strings.Contains(csp, want) {
			t.Errorf("CSP %q lacks %q", csp, want)
		}
	}
	if strings.Contains(csp, "script-src 'self' https://cdn.jsdelivr.net 'unsafe-inline'") {
		t.Error("CSP allows inline scripts")
	}

	js := get("/docs/app.js")
	if js.Code != http.StatusOK || !strings.HasPrefix(js.Header().Get("Content-Type"), "text/javascript") || !bytes.Equal(js.Body.Bytes(), openapi.Script) {
		t.Errorf("/docs/app.js: %d %q", js.Code, js.Header().Get("Content-Type"))
	}

	// The page loads docs/app.js and openapi.yaml relative to /docs, so /docs/ must redirect.
	if r := get("/docs/"); r.Code != http.StatusMovedPermanently || r.Header().Get("Location") != "/docs" {
		t.Errorf("/docs/: %d to %q", r.Code, r.Header().Get("Location"))
	}
}
