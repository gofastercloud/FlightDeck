package web

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"strings"
	"time"
)

//go:embed static
var staticFS embed.FS

const (
	staticRoot       = "static"
	staticIndex      = "index.html"
	staticServiceSW  = "sw.js"
	apiPathPrefix    = "/api/"
	apiPathExact     = "/api"
	cacheRevalidate  = "no-cache"
	contentTypeJSONM = "application/manifest+json"
	swScopeHeader    = "Service-Worker-Allowed"
	swScopeRoot      = "/"
)

// staticContentTypes pins the types the PWA depends on so behaviour does not
// vary with the host's mime database.
var staticContentTypes = map[string]string{
	".html":        "text/html; charset=utf-8",
	".css":         "text/css; charset=utf-8",
	".js":          "text/javascript; charset=utf-8",
	".webmanifest": contentTypeJSONM,
	".png":         "image/png",
	".ico":         "image/png",
	".svg":         "image/svg+xml",
}

type staticAsset struct {
	body        []byte
	contentType string
	etag        string
}

type staticHandler struct {
	assets  map[string]*staticAsset // keyed by slash-less path, e.g. "icons/icon-192.png"
	swScope string
}

// NewStaticHandler returns the handler serving the embedded PWA shell at "/".
//
//   - Anything under /api/ is never served (404).
//   - Extension-less unknown paths fall back to index.html (SPA routing).
//   - Unknown paths that look like files (have an extension) are 404.
//   - Mascot icons are embedded from static/icons/*.png (see icons.go).
func NewStaticHandler() http.Handler {
	return NewStaticHandlerWithBasePath(swScopeRoot)
}

// NewStaticHandlerWithBasePath returns the embedded PWA shell handler with
// Service-Worker-Allowed scoped to basePath (e.g. "/flightdeck/" or "/").
func NewStaticHandlerWithBasePath(basePath string) http.Handler {
	norm := normalizeBasePath(basePath)
	scope := swScopeRoot
	if norm != "/" {
		scope = norm + "/"
	}
	h := &staticHandler{
		assets:  make(map[string]*staticAsset),
		swScope: scope,
	}

	err := fs.WalkDir(staticFS, staticRoot, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		body, err := staticFS.ReadFile(p)
		if err != nil {
			return err
		}
		name := strings.TrimPrefix(p, staticRoot+"/")
		h.add(name, body)
		return nil
	})
	if err != nil {
		// The embed directive guarantees the tree exists; a failure here is a
		// programming error, not a runtime condition.
		panic("web: walk embedded static assets: " + err.Error())
	}
	for urlPath, body := range iconAssets() {
		h.add(strings.TrimPrefix(urlPath, "/"), body)
	}
	return h
}

func (h *staticHandler) add(name string, body []byte) {
	ext := path.Ext(name)
	ct, ok := staticContentTypes[ext]
	if !ok {
		ct = mime.TypeByExtension(ext)
	}
	if ct == "" {
		ct = "application/octet-stream"
	}
	sum := sha256.Sum256(body)
	h.assets[name] = &staticAsset{
		body:        body,
		contentType: ct,
		etag:        `"` + hex.EncodeToString(sum[:8]) + `"`,
	}
}

func (h *staticHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	clean := path.Clean("/" + r.URL.Path)
	if clean == apiPathExact || strings.HasPrefix(clean, apiPathPrefix) {
		http.NotFound(w, r)
		return
	}

	name := strings.TrimPrefix(clean, "/")
	if name == "" {
		name = staticIndex
	}
	asset, ok := h.assets[name]
	if !ok {
		if path.Ext(name) != "" {
			http.NotFound(w, r)
			return
		}
		name = staticIndex
		asset = h.assets[staticIndex]
		if asset == nil {
			http.NotFound(w, r)
			return
		}
	}

	hdr := w.Header()
	hdr.Set("Content-Type", asset.contentType)
	hdr.Set("Cache-Control", cacheRevalidate)
	hdr.Set("ETag", asset.etag)
	if name == staticServiceSW {
		hdr.Set(swScopeHeader, h.swScope)
	}
	http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(asset.body))
}
