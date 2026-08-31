// Package server exposes the localBuffer HTTP API and the embedded web UI.
package server

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/LoopCh/localBuffer/internal/config"
	"github.com/LoopCh/localBuffer/internal/store"
)

// Version is stamped at build time with -ldflags.
var Version = "dev"

type Server struct {
	cfg    *config.Config
	store  *store.Store
	hub    *hub
	auth   *auth
	assets fs.FS
	mux    *http.ServeMux
	logger *log.Logger
}

// New wires the store, the event hub and the routes together. assets is the
// embedded web/ directory.
func New(cfg *config.Config, st *store.Store, assets fs.FS, logger *log.Logger) (*Server, error) {
	a, err := newAuth(cfg.Password, cfg.DataDir)
	if err != nil {
		return nil, err
	}
	s := &Server{
		cfg:    cfg,
		store:  st,
		hub:    newHub(),
		auth:   a,
		assets: assets,
		mux:    http.NewServeMux(),
		logger: logger,
	}
	st.Notify = s.publishRoom
	s.routes()
	return s, nil
}

func (s *Server) routes() {
	// API. Everything under /api (except login and config) requires auth.
	s.mux.HandleFunc("POST /api/login", s.handleLogin)
	s.mux.HandleFunc("POST /api/logout", s.handleLogout)
	s.mux.HandleFunc("GET /api/config", s.handleConfig)

	s.mux.Handle("GET /api/items", s.protect(s.handleListItems))
	s.mux.Handle("POST /api/items", s.protect(s.handleCreateItem))
	s.mux.Handle("GET /api/items/{id}/raw", s.protect(s.handleRawItem))
	s.mux.Handle("DELETE /api/items/{id}", s.protect(s.handleDeleteItem))
	s.mux.Handle("POST /api/items/{id}/pin", s.protect(s.handlePinItem))

	s.mux.Handle("GET /api/rooms", s.protect(s.handleRooms))
	s.mux.Handle("POST /api/rooms/{room}/clear", s.protect(s.handleClearRoom))
	s.mux.Handle("GET /api/rooms/{room}/zip", s.protect(s.handleRoomZip))

	s.mux.Handle("GET /api/events", s.protect(s.handleEvents))
	s.mux.Handle("GET /api/share", s.protect(s.handleShare))
	s.mux.Handle("GET /api/qr", s.protect(s.handleQR))

	s.mux.HandleFunc("GET /healthz", s.handleHealth)

	// UI.
	s.mux.HandleFunc("GET /r/{room}", s.serveIndex)
	s.mux.HandleFunc("GET /{$}", s.serveIndex)
	s.mux.Handle("GET /", http.FileServer(http.FS(s.assets)))
}

// Handler returns the fully wrapped HTTP handler.
func (s *Server) Handler() http.Handler {
	return s.securityHeaders(s.logRequests(s.mux))
}

// protect rejects unauthenticated requests to the API.
func (s *Server) protect(h http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.auth.authorized(r) {
			writeError(w, http.StatusUnauthorized, "authentication required")
			return
		}
		h(w, r)
	})
}

func (s *Server) securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("X-Frame-Options", "SAMEORIGIN")
		// The UI is fully self-contained; nothing may be loaded off-origin.
		if !strings.HasPrefix(r.URL.Path, "/api/items/") {
			h.Set("Content-Security-Policy",
				"default-src 'self'; img-src 'self' data: blob:; media-src 'self' blob:; "+
					"style-src 'self' 'unsafe-inline'; script-src 'self'; connect-src 'self'; "+
					"frame-ancestors 'self'; base-uri 'none'; form-action 'self'")
		}
		next.ServeHTTP(w, r)
	})
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

// Unwrap lets http.ResponseController reach the underlying writer, which the
// SSE handler needs for flushing and deadline control.
func (r *statusRecorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

func (s *Server) logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		// Static assets and event streams would drown out anything useful.
		if strings.HasPrefix(r.URL.Path, "/api/") && r.URL.Path != "/api/events" {
			s.logger.Printf("%s %s %s %d %s", clientIP(r, s.cfg.TrustProxy),
				r.Method, r.URL.Path, rec.status, time.Since(start).Round(time.Millisecond))
		}
	})
}

func (s *Server) serveIndex(w http.ResponseWriter, r *http.Request) {
	// A link shared by QR code carries its credential in the query string.
	// Trade it for a session cookie and drop it from the address bar, so the
	// token does not linger in history or get copy-pasted onward.
	if token := r.URL.Query().Get("token"); token != "" && s.auth.required() {
		if s.auth.validToken(token) {
			s.auth.setCookie(w, r, s.isSecureRequest(r))
			clean := *r.URL
			q := clean.Query()
			q.Del("token")
			clean.RawQuery = q.Encode()
			http.Redirect(w, r, clean.RequestURI(), http.StatusSeeOther)
			return
		}
	}

	data, err := fs.ReadFile(s.assets, "index.html")
	if err != nil {
		http.Error(w, "ui not built", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Write(data)
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "ok",
		"version": Version,
		"stats":   s.store.Stats(),
	})
}

// --- helpers ---------------------------------------------------------------

var roomPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,39}$`)

// DefaultRoom is used when a request does not name one.
const DefaultRoom = "main"

// normalizeRoom lower-cases and validates a room name, falling back to the
// default room for anything unusable.
func normalizeRoom(name string) string {
	name = strings.ToLower(strings.TrimSpace(name))
	if name == "" || !roomPattern.MatchString(name) {
		return DefaultRoom
	}
	return name
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		return
	}
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

// requestBaseURL reconstructs the URL a client used to reach us.
func (s *Server) requestBaseURL(r *http.Request) string {
	if s.cfg.BaseURL != "" {
		return s.cfg.BaseURL
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	if s.cfg.TrustProxy {
		if p := r.Header.Get("X-Forwarded-Proto"); p != "" {
			scheme = strings.TrimSpace(strings.Split(p, ",")[0])
		}
	}
	return scheme + "://" + r.Host
}

// lanURLs lists addresses this server is probably reachable at from other
// devices on the same network. Handing the user a QR code for "localhost"
// would be useless, so the UI offers these instead.
func (s *Server) lanURLs(r *http.Request) []string {
	if s.cfg.BaseURL != "" {
		return []string{s.cfg.BaseURL}
	}
	_, port, err := net.SplitHostPort(s.cfg.Addr)
	if err != nil || port == "" {
		port = "8080"
	}
	// If the client reached us through a real hostname, that one works best.
	var out []string
	if host, _, err := net.SplitHostPort(r.Host); err == nil {
		if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
			out = append(out, s.requestBaseURL(r))
		}
	} else if net.ParseIP(r.Host) == nil && r.Host != "" {
		out = append(out, s.requestBaseURL(r))
	}

	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return out
	}
	for _, a := range addrs {
		ipnet, ok := a.(*net.IPNet)
		if !ok || ipnet.IP.IsLoopback() || ipnet.IP.To4() == nil {
			continue
		}
		u := fmt.Sprintf("http://%s", net.JoinHostPort(ipnet.IP.String(), port))
		if !contains(out, u) {
			out = append(out, u)
		}
	}
	return out
}

func contains(list []string, want string) bool {
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}

// isSecureRequest reports whether the browser is talking to us over TLS, which
// decides whether the session cookie may carry the Secure attribute.
func (s *Server) isSecureRequest(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	if s.cfg.TrustProxy && strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
		return true
	}
	return false
}
