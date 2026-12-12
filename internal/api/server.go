// Package api serves the REST API of api/openapi.yaml.
package api

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"runtime/debug"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	rmotel "github.com/zufardhiyaulhaq/runtime-manager/internal/otel"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
)

// Deps are the API's dependencies. Later tasks add services here.
type Deps struct {
	Logger         *slog.Logger
	Store          *store.Store
	Authenticators []adapter.Authenticator
	Authorizer     adapter.Authorizer
	// ExternalURL is the URL browsers use to reach the service
	// (scheme://host[:port]). A change made with a session cookie must come
	// from this Origin. Empty skips the Origin check.
	ExternalURL string
	Services
}

// Server holds handler state.
type Server struct {
	d   Deps
	log *slog.Logger
}

// NewHandler returns the /v1 API handler.
func NewHandler(d Deps) http.Handler {
	if d.Logger == nil {
		d.Logger = slog.Default()
	}
	s := &Server{d: d, log: d.Logger}
	handlers := s.handlers()
	mux := buildMux(func(rt route) http.Handler {
		h, ok := handlers[rt.opID]
		if !ok {
			h = notImplemented
		}
		return s.authorize(rt.action, h)
	})
	// Route names the server span after the matched route, never the path.
	routed := rmotel.Route(mux)
	root := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, pattern := mux.Handler(r); pattern == "" {
			WriteProblem(w, http.StatusNotFound, "", "no such route: "+r.Method+" "+r.URL.Path)
			return
		}
		routed.ServeHTTP(w, r)
	})
	return s.logRequests(s.recover(s.authenticate(root)))
}

func notImplemented(w http.ResponseWriter, _ *http.Request) {
	WriteProblem(w, http.StatusNotImplemented, "", "not implemented yet")
}

type logWriter struct {
	http.ResponseWriter
	status  int
	subject string
}

func (l *logWriter) WriteHeader(code int) {
	if l.status == 0 {
		l.status = code
	}
	l.ResponseWriter.WriteHeader(code)
}

func (l *logWriter) Write(b []byte) (int, error) {
	if l.status == 0 {
		l.status = http.StatusOK
	}
	return l.ResponseWriter.Write(b)
}

// logRequests logs method, path (no query: it may hold secrets), status,
// duration and subject. Headers are never logged.
func (s *Server) logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		lw := &logWriter{ResponseWriter: w}
		next.ServeHTTP(lw, r)
		s.log.Info("http", "method", r.Method, "path", r.URL.Path, "status", lw.status,
			"duration_ms", time.Since(start).Milliseconds(), "subject", lw.subject)
	})
}

func (s *Server) recover(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if v := recover(); v != nil {
				s.log.Error("panic", "path", r.URL.Path, "panic", fmt.Sprint(v), "stack", string(debug.Stack()))
				WriteProblem(w, http.StatusInternalServerError, "", "internal error")
			}
		}()
		next.ServeHTTP(w, r)
	})
}

// decode reads a JSON body of at most 1 MiB and refuses unknown fields.
func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(io.LimitReader(r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		WriteProblem(w, http.StatusBadRequest, "", "invalid JSON body: "+err.Error())
		return false
	}
	return true
}

// NewOpsHandler serves /healthz, /readyz and /metrics on the ops port.
func NewOpsHandler(st *store.Store, reg *prometheus.Registry) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok\n") })
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		if err := st.Ping(r.Context()); err != nil {
			http.Error(w, "database: "+err.Error(), http.StatusServiceUnavailable)
			return
		}
		ok, err := st.Migrated(r.Context())
		if err != nil || !ok {
			http.Error(w, "migrations not applied", http.StatusServiceUnavailable)
			return
		}
		_, _ = io.WriteString(w, "ok\n")
	})
	mux.Handle("GET /metrics", promhttp.HandlerFor(reg, promhttp.HandlerOpts{}))
	return mux
}
