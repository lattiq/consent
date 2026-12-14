package api

import (
	"context"
	"net/http"
)

func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	if s.Version != "" {
		w.Header().Set("X-Consent-Version", s.Version)
	}
	_, _ = w.Write([]byte("ok"))
}

// ready reports 200 once the database answers, a config version is loaded and the last config
// reload succeeded, and the signing key is loaded, and 503 "shutting down" from the moment Drain
// is called. The body is one line and names no data. [design section 18]
func (s *Server) ready(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	if reason := s.notReady(r.Context()); reason != "" {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(reason))
		return
	}
	_, _ = w.Write([]byte("ok"))
}

// Drain makes /readyz answer 503 "shutting down" from now on, so the load balancer stops sending
// new requests while the in-flight ones finish. It is the first step of a graceful shutdown.
func (s *Server) Drain() { s.draining.Store(true) }

func (s *Server) notReady(ctx context.Context) string {
	if s.draining.Load() {
		return "shutting down"
	}
	ctx, cancel := context.WithTimeout(ctx, RequestTimeout/6)
	defer cancel()
	if err := s.Store.Ping(ctx); err != nil {
		return "database unreachable"
	}
	if s.Engine.Config.Current() == nil {
		return "no config version loaded"
	}
	if _, err := s.Engine.Config.LastReload(); err != nil {
		return "last config reload failed"
	}
	if s.Engine.Signer == nil {
		return "signing key not loaded"
	}
	return ""
}
