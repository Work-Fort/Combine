package web

import (
	"context"
	"crypto/tls"
	"net/http"
	"time"

	"charm.land/log/v2"

	"github.com/Work-Fort/Combine/internal/config"
)

// HTTPServer is an HTTP server.
type HTTPServer struct {
	ctx context.Context
	cfg *config.Config

	Server *http.Server
}

// NewHTTPServer creates a new HTTP server listening on cfg.HTTP.ListenAddr.
func NewHTTPServer(ctx context.Context, httpAuth *HTTPAuth) (*HTTPServer, error) {
	return newHTTPServerAt(ctx, config.FromContext(ctx).HTTP.ListenAddr, nil, httpAuth), nil
}

// NewMTLSServer creates a dedicated TLS 1.3 mutual-TLS HTTP server listening on addr.
func NewMTLSServer(ctx context.Context, addr string, tlsCfg *tls.Config, mtlsAuth *HTTPAuth) (*HTTPServer, error) {
	s := newHTTPServerAt(ctx, addr, tlsCfg, mtlsAuth)
	s.Server.Handler = markMTLSListener(s.Server.Handler)
	return s, nil
}

func newHTTPServerAt(ctx context.Context, addr string, tlsCfg *tls.Config, httpAuth *HTTPAuth) *HTTPServer {
	cfg := config.FromContext(ctx)
	logger := log.FromContext(ctx)
	return &HTTPServer{
		ctx: ctx,
		cfg: cfg,
		Server: &http.Server{
			Addr:              addr,
			Handler:           NewRouter(ctx, httpAuth),
			TLSConfig:         tlsCfg,
			ReadHeaderTimeout: time.Second * 10,
			IdleTimeout:       time.Second * 10,
			MaxHeaderBytes:    http.DefaultMaxHeaderBytes,
			ErrorLog:          logger.StandardLog(log.StandardLogOptions{ForceLevel: log.ErrorLevel}),
		},
	}
}

// SetTLSConfig sets the TLS configuration for the HTTP server.
func (s *HTTPServer) SetTLSConfig(tlsConfig *tls.Config) {
	s.Server.TLSConfig = tlsConfig
}

// Close closes the HTTP server.
func (s *HTTPServer) Close() error {
	return s.Server.Close()
}

// ListenAndServe starts the HTTP server.
func (s *HTTPServer) ListenAndServe() error {
	if s.Server.TLSConfig != nil {
		return s.Server.ListenAndServeTLS("", "")
	}
	return s.Server.ListenAndServe()
}

// Shutdown gracefully shuts down the HTTP server.
func (s *HTTPServer) Shutdown(ctx context.Context) error {
	return s.Server.Shutdown(ctx)
}
