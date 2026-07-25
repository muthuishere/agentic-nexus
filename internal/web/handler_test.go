package web

import (
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

// bundle is a stand-in for a real Vite build: a shell, a hashed script with
// pre-compressed siblings, a hashed stylesheet, and an unhashed static file.
func bundle() fs.FS {
	return fstest.MapFS{
		"index.html":                  {Data: []byte("<!doctype html><div id=app></div>")},
		"assets/index-DhZ7pQ2s.js":    {Data: []byte("console.log(1)")},
		"assets/index-DhZ7pQ2s.js.br": {Data: []byte("BROTLI")},
		"assets/index-DhZ7pQ2s.js.gz": {Data: []byte("GZIP")},
		"assets/main-a1b2c3d4.css":    {Data: []byte("body{}")},
		"favicon.ico":                 {Data: []byte("ICO")},
	}
}

func get(t *testing.T, h http.Handler, method, path string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, path, nil)
	for k, v := range headers {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

// ---- 1.1 SPA fallback and the reserved namespaces ----

func TestSPAFallbackAndReservedPaths(t *testing.T) {
	h := &Handler{FS: bundle()}

	cases := []struct {
		name     string
		path     string
		code     int
		wantHTML bool
	}{
		{"root serves the shell", "/", http.StatusOK, true},
		{"client route serves the shell", "/ui/agents/helper", http.StatusOK, true},
		{"deep client route serves the shell", "/ui/ops/cost/by-model", http.StatusOK, true},
		{"real asset is served as itself", "/assets/index-DhZ7pQ2s.js", http.StatusOK, false},
		{"unhashed static file", "/favicon.ico", http.StatusOK, false},

		// The defect this design invites: a mis-typed API path must 404 as an
		// API path, never return the HTML shell with status 200.
		{"mistyped api path", "/api/agnets", http.StatusNotFound, false},
		{"api root", "/api", http.StatusNotFound, false},
		{"metrics child", "/metrics/extra", http.StatusNotFound, false},
		{"healthz child", "/healthz/deep", http.StatusNotFound, false},
		{"enroll", "/enroll", http.StatusNotFound, false},
		{"heartbeat", "/heartbeat", http.StatusNotFound, false},
		{"hub runs", "/runs", http.StatusNotFound, false},
		{"hub runs child", "/runs/abc", http.StatusNotFound, false},
		{"fleet", "/fleet", http.StatusNotFound, false},
		{"fleet node", "/fleet/nodes/n1", http.StatusNotFound, false},
		{"custom route namespace", "/x/support/ask", http.StatusNotFound, false},
		{"gateway namespace", "/llm/openai/v1/chat/completions", http.StatusNotFound, false},
		{"mcp", "/mcp", http.StatusNotFound, false},
		{"a2a", "/a2a", http.StatusNotFound, false},
		{"well-known", "/.well-known/agent-card.json", http.StatusNotFound, false},

		// Path traversal must not escape the bundle, and must not be normalised
		// into an HTML answer for a reserved path either.
		{"traversal into api", "/ui/../api/nope", http.StatusNotFound, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := get(t, h, "GET", tc.path, nil)
			if w.Code != tc.code {
				t.Fatalf("%s: got %d, want %d (body %q)", tc.path, w.Code, tc.code, w.Body.String())
			}
			isHTML := strings.Contains(w.Header().Get("Content-Type"), "text/html")
			if isHTML != tc.wantHTML {
				t.Fatalf("%s: html=%v, want %v (type %q)", tc.path, isHTML, tc.wantHTML,
					w.Header().Get("Content-Type"))
			}
			if tc.wantHTML && !strings.Contains(w.Body.String(), "id=app") {
				t.Fatalf("%s: expected the shell body, got %q", tc.path, w.Body.String())
			}
		})
	}
}

func TestReservedPathsNeverServeHTMLBody(t *testing.T) {
	h := &Handler{FS: bundle()}
	for _, p := range ReservedPrefixes() {
		for _, path := range []string{p, p + "/typo", p + "/a/b"} {
			w := get(t, h, "GET", path, nil)
			if w.Code != http.StatusNotFound {
				t.Errorf("%s: got %d, want 404", path, w.Code)
			}
			if strings.Contains(w.Body.String(), "id=app") {
				t.Errorf("%s: SPA shell leaked into an API namespace", path)
			}
		}
	}
}

func TestMethodsOtherThanGetHeadRejected(t *testing.T) {
	h := &Handler{FS: bundle()}
	for _, m := range []string{"POST", "PUT", "DELETE", "PATCH"} {
		w := get(t, h, m, "/ui/agents", nil)
		if w.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s: got %d, want 405", m, w.Code)
		}
	}
	w := get(t, h, "HEAD", "/", nil)
	if w.Code != http.StatusOK || w.Body.Len() != 0 {
		t.Errorf("HEAD: %d body=%q, want 200 with empty body", w.Code, w.Body.String())
	}
	if w.Header().Get("Content-Length") == "" {
		t.Error("HEAD: missing Content-Length")
	}
}

// ---- 1.2 content types and cache headers ----

func TestContentTypeAndCacheHeaders(t *testing.T) {
	h := &Handler{FS: bundle()}
	cases := []struct {
		path, ctype, cache string
	}{
		{"/", "text/html; charset=utf-8", "no-store, must-revalidate"},
		{"/index.html", "text/html; charset=utf-8", "no-store, must-revalidate"},
		{"/ui/runs", "text/html; charset=utf-8", "no-store, must-revalidate"},
		{"/assets/index-DhZ7pQ2s.js", "text/javascript; charset=utf-8", "public, max-age=31536000, immutable"},
		{"/assets/main-a1b2c3d4.css", "text/css; charset=utf-8", "public, max-age=31536000, immutable"},
		{"/favicon.ico", "image/x-icon", "public, max-age=300, must-revalidate"},
	}
	for _, tc := range cases {
		t.Run(tc.path, func(t *testing.T) {
			w := get(t, h, "GET", tc.path, nil)
			if got := w.Header().Get("Content-Type"); got != tc.ctype {
				t.Errorf("content type: got %q want %q", got, tc.ctype)
			}
			if got := w.Header().Get("Cache-Control"); got != tc.cache {
				t.Errorf("cache control: got %q want %q", got, tc.cache)
			}
			if got := w.Header().Get("X-Content-Type-Options"); got != "nosniff" {
				t.Errorf("nosniff: got %q", got)
			}
		})
	}
}

func TestHTMLCarriesCSPAndCanBeDisabled(t *testing.T) {
	w := get(t, &Handler{FS: bundle()}, "GET", "/", nil)
	csp := w.Header().Get("Content-Security-Policy")
	if csp != DefaultCSP {
		t.Fatalf("csp: got %q", csp)
	}
	for _, want := range []string{"default-src 'self'", "script-src 'self'", "frame-ancestors 'none'"} {
		if !strings.Contains(csp, want) {
			t.Errorf("csp missing %q", want)
		}
	}
	w = get(t, &Handler{FS: bundle(), CSP: CSPOff}, "GET", "/", nil)
	if got := w.Header().Get("Content-Security-Policy"); got != "" {
		t.Errorf("csp off: got %q", got)
	}
	w = get(t, &Handler{FS: bundle(), CSP: "default-src 'none'"}, "GET", "/", nil)
	if got := w.Header().Get("Content-Security-Policy"); got != "default-src 'none'" {
		t.Errorf("csp override: got %q", got)
	}
	// A JS asset carries no CSP: the policy belongs to the document.
	w = get(t, &Handler{FS: bundle()}, "GET", "/assets/index-DhZ7pQ2s.js", nil)
	if got := w.Header().Get("Content-Security-Policy"); got != "" {
		t.Errorf("asset csp: got %q", got)
	}
}

func TestPrecompressedSiblings(t *testing.T) {
	h := &Handler{FS: bundle()}
	cases := []struct {
		name, accept, enc, body string
	}{
		{"brotli preferred", "gzip, deflate, br", "br", "BROTLI"},
		{"gzip when br absent", "gzip, deflate", "gzip", "GZIP"},
		{"identity when nothing accepted", "", "", "console.log(1)"},
		{"identity when br and gzip refused", "deflate", "", "console.log(1)"},
		{"q=0 is a refusal", "br;q=0, gzip", "gzip", "GZIP"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			hdr := map[string]string{}
			if tc.accept != "" {
				hdr["Accept-Encoding"] = tc.accept
			}
			w := get(t, h, "GET", "/assets/index-DhZ7pQ2s.js", hdr)
			if got := w.Header().Get("Content-Encoding"); got != tc.enc {
				t.Fatalf("encoding: got %q want %q", got, tc.enc)
			}
			if w.Body.String() != tc.body {
				t.Fatalf("body: got %q want %q", w.Body.String(), tc.body)
			}
			// The logical type survives compression negotiation.
			if got := w.Header().Get("Content-Type"); got != "text/javascript; charset=utf-8" {
				t.Fatalf("type: got %q", got)
			}
			if got := w.Header().Get("Vary"); got != "Accept-Encoding" {
				t.Fatalf("vary: got %q", got)
			}
		})
	}

	// A compressed sibling with no plain original is not reachable directly as
	// a decompressed body — but requesting it by name still serves those bytes.
	w := get(t, h, "GET", "/assets/index-DhZ7pQ2s.js.br", nil)
	if w.Code != http.StatusOK || w.Body.String() != "BROTLI" {
		t.Fatalf("direct .br: %d %q", w.Code, w.Body.String())
	}
}

func TestETagAndNotModified(t *testing.T) {
	h := &Handler{FS: bundle()}
	w := get(t, h, "GET", "/assets/index-DhZ7pQ2s.js", nil)
	etag := w.Header().Get("ETag")
	if etag == "" {
		t.Fatal("no ETag")
	}
	w2 := get(t, h, "GET", "/assets/index-DhZ7pQ2s.js", map[string]string{"If-None-Match": etag})
	if w2.Code != http.StatusNotModified {
		t.Fatalf("revalidate: got %d want 304", w2.Code)
	}
	w3 := get(t, h, "GET", "/assets/index-DhZ7pQ2s.js", map[string]string{"If-None-Match": `"stale"`})
	if w3.Code != http.StatusOK {
		t.Fatalf("stale etag: got %d want 200", w3.Code)
	}
}

func TestIsHashed(t *testing.T) {
	cases := []struct {
		base string
		want bool
	}{
		{"index-DhZ7pQ2s.js", true},
		{"main.9f1c2ab4.css", true},
		{"chunk_a1b2c3d4e5.js", true},
		{"index.html", false},
		{"favicon.ico", false},
		{"manifest.webmanifest", false},
		{"some_long_name.js", false}, // letters only: not a hash
		{"logo.svg", false},
		{"app-12.js", false}, // too short to be a hash
	}
	for _, tc := range cases {
		if got := IsHashed(tc.base); got != tc.want {
			t.Errorf("IsHashed(%q) = %v, want %v", tc.base, got, tc.want)
		}
	}
}

func TestDirectoryIsNotServed(t *testing.T) {
	h := &Handler{FS: bundle()}
	// "/assets" is a directory: it must fall through to the shell, never to a
	// directory listing.
	w := get(t, h, "GET", "/assets", nil)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "id=app") {
		t.Fatalf("directory: %d %q", w.Code, w.Body.String())
	}
}

// ---- the embedded bundle itself ----

func TestEmbeddedBundleIsUsable(t *testing.T) {
	if !HasIndex() {
		t.Fatal("embedded dist has no non-empty index.html: the no-npm build would serve a blank page")
	}
	data, err := fs.ReadFile(Assets(), "index.html")
	if err != nil {
		t.Fatal(err)
	}
	page := string(data)
	if !strings.Contains(strings.ToLower(page), "<!doctype html>") {
		t.Error("placeholder is not an HTML document")
	}
	// Offline + strict CSP: nothing may be fetched from a third party.
	for _, bad := range []string{"http://", "https://", "//cdn", "fonts.googleapis", "unpkg", "jsdelivr"} {
		if strings.Contains(page, bad) {
			t.Errorf("placeholder references external resource %q", bad)
		}
	}
}

func TestEmbeddedBundleServesThroughTheHandler(t *testing.T) {
	w := get(t, New(), "GET", "/", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("embedded index: %d", w.Code)
	}
	if !strings.Contains(w.Header().Get("Content-Type"), "text/html") {
		t.Fatalf("embedded index type: %q", w.Header().Get("Content-Type"))
	}
	if w.Body.Len() == 0 {
		t.Fatal("embedded index served an empty body")
	}
}
