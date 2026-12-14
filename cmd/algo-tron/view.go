package main

import (
	"context"
	"crypto/subtle"
	"embed"
	"errors"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"path"
	"strings"
	"testing/fstest"
	"time"

	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/tdewolff/minify/v2"
	"github.com/tdewolff/minify/v2/css"
	"github.com/tdewolff/minify/v2/js"
)

//go:embed viewer/*
var viewerFS embed.FS

var viewTemplate = template.Must(template.ParseFS(viewerFS, "viewer/index.html"))

// view.go is the HTTP/WS layer for the viewer:
//   - serves the page and static files
//   - upgrades /ws and runs one reader + one writer goroutine per viewer
//   - exposes broadcast* helpers used by game_tick.go to push deltas
//
// The wire-format message structs and protocol overview live in
// view_messages.go.

// viewerHandler builds the HTTP mux for the viewer. Extracted so the e2e
// tests (viewer_e2e_test.go) can wrap it in an httptest.Server without
// reproducing the routing.
// minifyStatic returns an in-memory copy of src with .js and .css files
// minified. Runs once at startup, so sources in the repo stay readable and
// there is no extra build step. A file that fails to minify is served as-is.
func minifyStatic(src fs.FS) fs.FS {
	m := minify.New()
	m.AddFunc(".js", js.Minify)
	m.AddFunc(".css", css.Minify)
	modTime := time.Now().UTC().Truncate(time.Second)
	out := fstest.MapFS{}
	fs.WalkDir(src, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := fs.ReadFile(src, p)
		if err != nil {
			return err
		}
		if ext := path.Ext(p); ext == ".js" || ext == ".css" {
			if minified, err := m.Bytes(ext, data); err == nil {
				data = minified
			} else {
				slog.Warn("minify failed, serving original", "file", p, "err", err)
			}
		}
		out[p] = &fstest.MapFile{Data: data, ModTime: modTime}
		return nil
	})
	return out
}

func staticFileHandler(staticFS fs.FS) http.Handler {
	fileServer := http.FileServer(http.FS(staticFS))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rel := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
		if rel == "" || strings.HasSuffix(r.URL.Path, "/") {
			http.NotFound(w, r)
			return
		}
		info, err := fs.Stat(staticFS, rel)
		if err != nil || info.IsDir() {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Cache-Control", "public, max-age=60, must-revalidate")
		fileServer.ServeHTTP(w, r)
	})
}

func (s *Server) viewerHandler(metricsAuth string) http.Handler {
	sub, _ := fs.Sub(viewerFS, "viewer")
	staticFS := minifyStatic(sub)
	mux := http.NewServeMux()
	mux.HandleFunc("/screen", s.viewPage)
	mux.HandleFunc("/", s.viewPage)
	mux.HandleFunc("/robots.txt", func(w http.ResponseWriter, r *http.Request) {
		http.ServeFileFS(w, r, staticFS, "robots.txt")
	})
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok\n"))
	})
	mux.HandleFunc("/play", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://github.com/erikgoldenstein/algo-tron/tree/main/example_bots", http.StatusFound)
	})
	mux.HandleFunc("/api/scoreboard", s.scoreboardHTTP)
	mux.HandleFunc("/api/history", s.history)
	mux.HandleFunc("/api/admin/login", s.adminLoginHTTP)
	mux.HandleFunc("/api/admin/status", s.adminStatusHTTP)
	mux.HandleFunc("/api/admin/users/", s.adminResetUserPasswordHTTP)
	mux.HandleFunc("/api/admin/lobbies", s.adminLobbiesHTTP)
	mux.HandleFunc("/api/admin/lobbies/", s.adminLobbiesHTTP)
	mux.HandleFunc("/ws", s.viewWS)
	mux.Handle("/static/", http.StripPrefix("/static/", staticFileHandler(staticFS)))
	if metricsAuth != "" {
		mux.Handle("/metrics", basicAuth("metrics", metricsAuth, promhttp.Handler()))
	}
	return instrumentHTTP(mux)
}

func (s *Server) listenHTTP(ctx context.Context, addr, metricsAuth string) error {
	srv := &http.Server{
		Addr:              addr,
		Handler:           s.viewerHandler(metricsAuth),
		ReadHeaderTimeout: httpReadHeaderTimeout,
		IdleTimeout:       httpIdleTimeout,
	}
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		srv.Shutdown(shutdownCtx)
	}()
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// basicAuth wraps next in HTTP Basic auth. credentials is "user:pass"; the
// comparison is constant-time so it doesn't leak via timing. Returns 401
// with WWW-Authenticate on failure so curl / Prometheus drivers can prompt.
func basicAuth(realm, credentials string, next http.Handler) http.Handler {
	user, pass, _ := strings.Cut(credentials, ":")
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, p, ok := r.BasicAuth()
		if !ok ||
			subtle.ConstantTimeCompare([]byte(u), []byte(user)) != 1 ||
			subtle.ConstantTimeCompare([]byte(p), []byte(pass)) != 1 {
			w.Header().Set("WWW-Authenticate", `Basic realm="`+realm+`"`)
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) viewPage(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" && r.URL.Path != "/screen" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	// The viewer has no inline scripts. Keep inline styles for the existing
	// palette/color attributes, while preventing injected script, object, or
	// framing content from turning a missed escaping path into XSS. The public
	// viewer is intentionally embeddable for marketing pages.
	w.Header().Set("Content-Security-Policy", "default-src 'self'; base-uri 'none'; object-src 'none'; frame-ancestors *; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; connect-src 'self' https:")
	if err := viewTemplate.Execute(w, struct{ ScheduleURL, PublicViewURL string }{s.scheduleURL, s.publicViewURL}); err != nil {
		slog.Error("viewer template", "err", err)
	}
}
