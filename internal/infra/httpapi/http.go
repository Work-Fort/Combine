package web

import (
	"context"
	"crypto/tls"
	"net"
	"net/http"
	"time"

	"charm.land/log/v2"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/certexpiry"
)

// HTTPServer is an HTTP server.
type HTTPServer struct {
	ctx context.Context

	Server *http.Server
	// wrapListener is nil unless the listener needs more than the TLS configuration.
	wrapListener func(net.Listener) net.Listener
}

// NewHTTPServer creates a new HTTP server listening on settings.HTTP.ListenAddr.
func NewHTTPServer(ctx context.Context, httpAuth *HTTPAuth) (*HTTPServer, error) {
	return ServeHandler(ctx, NewRouter(ctx, httpAuth)), nil
}

// ServeHandler creates an HTTP server for a handler of NewRouter, listening on
// settings.HTTP.ListenAddr.
func ServeHandler(ctx context.Context, h http.Handler) *HTTPServer {
	return newHTTPServerAt(ctx, domain.ServerSettingsFromContext(ctx).HTTP.ListenAddr, nil, h)
}

// NewMTLSHandler is NewRouter for a listener that requires and verifies client
// certificates.
func NewMTLSHandler(ctx context.Context, mtlsAuth *HTTPAuth) http.Handler {
	return certexpiry.Refuse(markMTLSListener(NewRouter(ctx, mtlsAuth)))
}

// NewMTLSServer creates a dedicated TLS 1.3 mutual-TLS HTTP server listening on addr.
// Its connections end when the certificates of their clients expire.
func NewMTLSServer(ctx context.Context, addr string, tlsCfg *tls.Config, mtlsAuth *HTTPAuth) (*HTTPServer, error) {
	return ServeMTLSHandler(ctx, addr, tlsCfg, NewMTLSHandler(ctx, mtlsAuth)), nil
}

// ServeMTLSHandler is NewMTLSServer for a handler of NewMTLSHandler.
func ServeMTLSHandler(ctx context.Context, addr string, tlsCfg *tls.Config, h http.Handler) *HTTPServer {
	s := newHTTPServerAt(ctx, addr, tlsCfg, h)
	s.wrapListener = certexpiry.Listener
	return s
}

func newHTTPServerAt(ctx context.Context, addr string, tlsCfg *tls.Config, h http.Handler) *HTTPServer {
	logger := log.FromContext(ctx)
	return &HTTPServer{
		ctx: ctx,
		Server: &http.Server{
			Addr:              addr,
			Handler:           h,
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
	if s.wrapListener != nil {
		ln, err := (&net.ListenConfig{}).Listen(s.ctx, "tcp", s.Server.Addr)
		if err != nil {
			return err
		}
		return s.Server.ServeTLS(s.wrapListener(ln), "", "")
	}
	if s.Server.TLSConfig != nil {
		return s.Server.ListenAndServeTLS("", "")
	}
	return s.Server.ListenAndServe()
}

// Shutdown gracefully shuts down the HTTP server.
func (s *HTTPServer) Shutdown(ctx context.Context) error {
	return s.Server.Shutdown(ctx)
}
