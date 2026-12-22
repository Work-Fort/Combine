package stats

import (
	"context"
	"net/http"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/config"
	"github.com/Work-Fort/Combine/internal/domain"
)

// StatsServer is a server for collecting and reporting statistics.
type StatsServer struct { //nolint:revive
	ctx    context.Context
	cfg    *config.Config
	server *http.Server
}

// NewStatsServer returns a new StatsServer. Besides the collectors registered
// across Combine it serves combine_build_info and combine_database_up, which
// pings the context's store on every scrape, and the space of web bundles and
// of app state if that is on.
//
// It listens on stats.listen_addr, localhost:23233 by default: set it to a
// reachable address (for example 0.0.0.0:23233 on an internal network) before
// Prometheus can scrape /metrics.
func NewStatsServer(ctx context.Context) (*StatsServer, error) {
	cfg := config.FromContext(ctx)
	collectors := livenessCollectors(domain.StoreFromContext(ctx))
	if be := backend.FromContext(ctx); be != nil {
		collectors = append(collectors, spaceCollector{bundleUsedDesc, bundleBudgetDesc, be.Bundles()})
	}
	if state, ok := ctx.Value(appStateKey{}).(Space); ok {
		collectors = append(collectors, spaceCollector{appStateUsedDesc, appStateBudgetDesc, state})
	}
	if err := register(prometheus.DefaultRegisterer, collectors); err != nil {
		return nil, err
	}
	mux := http.NewServeMux()
	mux.Handle("/metrics", promhttp.Handler())
	return &StatsServer{
		ctx: ctx,
		cfg: cfg,
		server: &http.Server{
			Addr:              cfg.Stats.ListenAddr,
			Handler:           mux,
			ReadHeaderTimeout: time.Second * 10,
			ReadTimeout:       time.Second * 10,
			WriteTimeout:      time.Second * 10,
			MaxHeaderBytes:    http.DefaultMaxHeaderBytes,
		},
	}, nil
}

// ListenAndServe starts the StatsServer.
func (s *StatsServer) ListenAndServe() error {
	return s.server.ListenAndServe()
}

// Shutdown gracefully shuts down the StatsServer.
func (s *StatsServer) Shutdown(ctx context.Context) error {
	return s.server.Shutdown(ctx)
}

// Close closes the StatsServer.
func (s *StatsServer) Close() error {
	return s.server.Close()
}
