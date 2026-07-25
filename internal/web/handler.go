package web

import (
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"regexp"
	"strconv"
	"strings"
)

const indexFile = "index.html"

// DefaultCSP is deliberately strict: the dashboard is self-contained, so
// nothing needs to be fetched from a third party. `unsafe-inline` is granted to
// styles only (Vite inlines a critical style block and small assets as data
// URIs); scripts stay 'self'-only, which is what makes an injected <script src>
// useless.
const DefaultCSP = "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; " +
	"img-src 'self' data:; font-src 'self' data:; connect-src 'self'; " +
	"base-uri 'self'; form-action 'self'; frame-ancestors 'none'; object-src 'none'"

// CSPOff disables the Content-Security-Policy header (an operator fronting the
// binary with their own policy sets Handler.CSP to this).
const CSPOff = "off"

// reservedPrefixes are the URL namespaces the HTTP API owns. The SPA fallback
// must NEVER answer for them: a mis-typed API path has to 404 as an API path,
// because an HTML body with status 200 in place of a JSON 404 turns a typo into
// a silent client-side parse error that looks like a server bug.
//
// The list is intentionally static and includes routes that are only mounted in
// some modes (/fleet, /enroll, /heartbeat with a hub; /llm with the gateway).
// A path reserved in one mode stays reserved in all of them, so a dashboard
// build cannot come to depend on a client-side route that breaks the moment the
// operator turns hub mode on.
var reservedPrefixes = []string{
	"/api",
	"/metrics",
	"/healthz",
	"/enroll",
	"/heartbeat",
	"/runs",
	"/fleet",
	"/x",
	"/llm",
	"/mcp",
	"/a2a",
	"/.well-known",
}

// IsReserved reports whether p is inside an API namespace (exact match or a
// child path). Client-side dashboard routes must live outside these.
func IsReserved(p string) bool {
	if p == "" {
		return false
	}
	if p[0] != '/' {
		p = "/" + p
	}
	for _, r := range reservedPrefixes {
		if p == r || strings.HasPrefix(p, r+"/") {
			return true
		}
	}
	return false
}

// ReservedPrefixes returns a copy of the API namespaces, for callers that want
// to report them (e.g. /api/capabilities) without importing the variable.
func ReservedPrefixes() []string {
	out := make([]string, len(reservedPrefixes))
	copy(out, reservedPrefixes)
	return out
}

// Handler serves the embedded dashboard with SPA fallback.
//
// A nil-safe zero value works: Handler{} serves the embedded assets with the
// default CSP.
type Handler struct {
	// FS is the asset tree (nil ⇒ the embedded bundle).
	FS fs.FS
	// CSP is the Content-Security-Policy sent with HTML responses
	// ("" ⇒ DefaultCSP, CSPOff ⇒ no header).
	CSP string
}

// New returns a handler over the embedded bundle.
func New() *Handler { return &Handler{} }

func (h *Handler) assets() fs.FS {
	if h.FS != nil {
		return h.FS
	}
	return Assets()
}

// hashToken isolates the last `-`/`.`/`_` separated token of a filename stem,
// which is where Vite, esbuild, webpack and rollup all put the content hash.
var hashToken = regexp.MustCompile(`[.\-_]([A-Za-z0-9_-]+)$`)

// IsHashed reports whether base looks like a content-hashed asset filename
// (`index-DhZ7pQ2s.js`, `vendor.9f1c2ab4.css`). Such a file may be cached
// forever, because its name changes whenever its bytes do.
//
// The test is deliberately conservative — at least eight characters, mixing
// letters and digits — so an ordinary name like `some_long_name.js` is NOT
// mistaken for a hash and frozen in every browser cache for a year.
func IsHashed(base string) bool {
	stem := strings.TrimSuffix(base, path.Ext(base))
	m := hashToken.FindStringSubmatch(stem)
	if m == nil {
		return false
	}
	tok := m[1]
	if len(tok) < 8 || len(tok) > 40 {
		return false
	}
	var digits, letters int
	for _, c := range tok {
		switch {
		case c >= '0' && c <= '9':
			digits++
		case (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z'):
			letters++
		}
	}
	return digits > 0 && letters > 0
}

// contentTypes pins the types that matter, because mime.TypeByExtension reads
// the host's mime database and has been observed to return text/plain for .js
// on a bare container — which breaks a module script load.
var contentTypes = map[string]string{
	".html":        "text/html; charset=utf-8",
	".js":          "text/javascript; charset=utf-8",
	".mjs":         "text/javascript; charset=utf-8",
	".css":         "text/css; charset=utf-8",
	".json":        "application/json",
	".map":         "application/json",
	".svg":         "image/svg+xml",
	".ico":         "image/x-icon",
	".png":         "image/png",
	".jpg":         "image/jpeg",
	".jpeg":        "image/jpeg",
	".gif":         "image/gif",
	".webp":        "image/webp",
	".avif":        "image/avif",
	".woff":        "font/woff",
	".woff2":       "font/woff2",
	".ttf":         "font/ttf",
	".otf":         "font/otf",
	".wasm":        "application/wasm",
	".txt":         "text/plain; charset=utf-8",
	".webmanifest": "application/manifest+json",
}

// ContentType resolves the type for a served path.
func ContentType(name string) string {
	ext := strings.ToLower(path.Ext(name))
	if ct, ok := contentTypes[ext]; ok {
		return ct
	}
	if ct := mime.TypeByExtension(ext); ct != "" {
		return ct
	}
	return "application/octet-stream"
}

// CacheControl is the caching policy for a served path.
//
//   - index.html (any .html): no-store. A redeployed dashboard MUST NOT serve a
//     stale shell that references assets the new binary no longer has, nor talk
//     an older API dialect than the server it was fetched from.
//   - content-hashed assets: immutable for a year.
//   - everything else (favicon, manifest, unhashed static files): a short
//     revalidating window.
func CacheControl(name string) string {
	if strings.HasSuffix(strings.ToLower(name), ".html") {
		return "no-store, must-revalidate"
	}
	if IsHashed(path.Base(name)) {
		return "public, max-age=31536000, immutable"
	}
	return "public, max-age=300, must-revalidate"
}

// encodings maps a pre-compressed sibling extension to its Content-Encoding,
// best first.
var encodings = []struct{ ext, enc string }{
	{".br", "br"},
	{".gz", "gzip"},
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	upath := r.URL.Path
	if !strings.HasPrefix(upath, "/") {
		upath = "/" + upath
	}
	clean := path.Clean(upath)

	// An API namespace is never answered by the dashboard, not even when the
	// route happens to be unmounted in this mode. Checked BEFORE the method so a
	// POST to a mis-typed API path is a 404 on that path, not a 405 claiming the
	// dashboard owns it.
	if IsReserved(clean) {
		http.NotFound(w, r)
		return
	}

	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	name := strings.TrimPrefix(clean, "/")
	if name == "" || name == "." {
		h.serveIndex(w, r)
		return
	}

	// A real file wins; anything else is a client-side route → the shell.
	if data, ok := h.read(name); ok {
		h.write(w, r, name, data)
		return
	}
	h.serveIndex(w, r)
}

func (h *Handler) serveIndex(w http.ResponseWriter, r *http.Request) {
	data, ok := h.read(indexFile)
	if !ok {
		http.Error(w, "dashboard bundle missing", http.StatusInternalServerError)
		return
	}
	h.write(w, r, indexFile, data)
}

// read returns the file's bytes, refusing directories.
func (h *Handler) read(name string) ([]byte, bool) {
	if !fs.ValidPath(name) {
		return nil, false
	}
	f, err := h.assets().Open(name)
	if err != nil {
		return nil, false
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || st.IsDir() {
		return nil, false
	}
	data, err := fs.ReadFile(h.assets(), name)
	if err != nil {
		return nil, false
	}
	return data, true
}

// write emits one asset, negotiating a pre-compressed sibling when the client
// accepts it. The Content-Type always comes from the LOGICAL name, so
// `app.js.br` is still served as JavaScript.
func (h *Handler) write(w http.ResponseWriter, r *http.Request, name string, data []byte) {
	head := w.Header()
	head.Set("Content-Type", ContentType(name))
	head.Set("Cache-Control", CacheControl(name))
	head.Set("X-Content-Type-Options", "nosniff")
	head.Set("Vary", "Accept-Encoding")

	if strings.HasSuffix(strings.ToLower(name), ".html") {
		if csp := h.CSP; csp != CSPOff {
			if csp == "" {
				csp = DefaultCSP
			}
			head.Set("Content-Security-Policy", csp)
		}
		head.Set("Referrer-Policy", "same-origin")
	}

	if enc, body, ok := h.precompressed(r, name); ok {
		head.Set("Content-Encoding", enc)
		data = body
	}

	sum := sha256.Sum256(data)
	etag := `"` + hex.EncodeToString(sum[:16]) + `"`
	head.Set("ETag", etag)
	if match := r.Header.Get("If-None-Match"); match != "" && etagMatches(match, etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}

	head.Set("Content-Length", strconv.Itoa(len(data)))
	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

// precompressed picks the best `.br`/`.gz` sibling the client accepts, if the
// build produced one. An HTML shell is included: it compresses well and its
// no-store policy is unaffected.
func (h *Handler) precompressed(r *http.Request, name string) (string, []byte, bool) {
	accept := r.Header.Get("Accept-Encoding")
	if accept == "" {
		return "", nil, false
	}
	for _, e := range encodings {
		if !acceptsEncoding(accept, e.enc) {
			continue
		}
		if data, ok := h.read(name + e.ext); ok {
			return e.enc, data, true
		}
	}
	return "", nil, false
}

// acceptsEncoding reports whether the Accept-Encoding header lists enc with a
// non-zero quality value.
func acceptsEncoding(header, enc string) bool {
	for _, part := range strings.Split(header, ",") {
		fields := strings.Split(strings.TrimSpace(part), ";")
		if !strings.EqualFold(strings.TrimSpace(fields[0]), enc) {
			continue
		}
		for _, p := range fields[1:] {
			p = strings.ToLower(strings.ReplaceAll(strings.TrimSpace(p), " ", ""))
			if p == "q=0" || p == "q=0.0" || p == "q=0.00" || p == "q=0.000" {
				return false
			}
		}
		return true
	}
	return false
}

func etagMatches(header, etag string) bool {
	for _, candidate := range strings.Split(header, ",") {
		candidate = strings.TrimSpace(candidate)
		if candidate == "*" || candidate == etag || strings.TrimPrefix(candidate, "W/") == etag {
			return true
		}
	}
	return false
}
