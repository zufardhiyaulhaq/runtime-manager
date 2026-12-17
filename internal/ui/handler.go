// Package ui serves the web UI from the binary. A build with the ui tag
// embeds the built files from dist/; a build without it serves one page that
// says the UI is not built.
package ui

import (
	"bytes"
	"encoding/json"
	"html"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"strings"
	"time"
)

// Config is what the server tells the page at start.
type Config struct {
	// Login is true when login with a provider (auth.oidc) is set up.
	Login bool
	// TokenLogin is true when a browser can log in with a static token.
	TokenLogin bool
	// Version is the build version, shown in the page footer.
	Version string
}

const (
	csp = "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; " +
		"font-src 'self'; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'"
	immutable   = "public, max-age=31536000, immutable"
	placeholder = "__RM_CONFIG__"
)

func init() {
	// Not in every system table.
	_ = mime.AddExtensionType(".woff2", "font/woff2")
}

// Handler serves the UI. It answers GET and HEAD only: files under /assets/
// (hashed names, cached for a year), and index.html for every other path so
// the browser router can handle it.
func Handler(cfg Config) http.Handler {
	fsys, ok := distFS()
	if !ok {
		return noUIHandler()
	}
	return newHandler(cfg, fsys)
}

// secure sets the headers every UI response carries.
func secure(w http.ResponseWriter) {
	h := w.Header()
	h.Set("Content-Security-Policy", csp)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "same-origin")
}

// newHandler is Handler over a given file tree, so a test can inject one.
func newHandler(cfg Config, fsys fs.FS) http.Handler {
	index := renderIndex(cfg, fsys)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		secure(w)
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/assets/") {
			serveAsset(w, r, fsys)
			return
		}
		if index == nil {
			http.Error(w, "index.html is missing from the UI build", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		http.ServeContent(w, r, "index.html", time.Time{}, bytes.NewReader(index))
	})
}

// renderIndex reads index.html once and puts the config into its meta tag.
// The JSON is escaped for an HTML attribute, so a hostile version string
// cannot leave the attribute.
func renderIndex(cfg Config, fsys fs.FS) []byte {
	raw, err := fs.ReadFile(fsys, "index.html")
	if err != nil {
		return nil
	}
	js, _ := json.Marshal(struct {
		Login      bool   `json:"login"`
		TokenLogin bool   `json:"token_login"`
		Version    string `json:"version"`
	}{cfg.Login, cfg.TokenLogin, cfg.Version})
	return bytes.ReplaceAll(raw, []byte(placeholder), []byte(html.EscapeString(string(js))))
}

func serveAsset(w http.ResponseWriter, r *http.Request, fsys fs.FS) {
	name := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
	if !strings.HasPrefix(name, "assets/") {
		http.NotFound(w, r)
		return
	}
	b, err := fs.ReadFile(fsys, name)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", immutable)
	http.ServeContent(w, r, path.Base(name), time.Time{}, bytes.NewReader(b))
}

const noUIPage = `<!doctype html>
<html lang="en">
<head><meta charset="utf-8"><title>runtime-manager</title></head>
<body><p>UI not built: run make web</p></body>
</html>
`

// noUIHandler is what a build without the UI serves for every non-API path.
func noUIHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		secure(w)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		w.WriteHeader(http.StatusOK)
		if r.Method != http.MethodHead {
			_, _ = w.Write([]byte(noUIPage))
		}
	})
}
