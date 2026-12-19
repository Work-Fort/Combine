package stats

import (
	"context"
	"errors"
	"runtime"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/version"
)

// dbPingTimeout bounds the database ping behind combine_database_up.
const dbPingTimeout = 5 * time.Second

// livenessCollectors are combine_build_info and combine_database_up.
func livenessCollectors(store domain.Store) []prometheus.Collector {
	ver, commit := version.Version, version.CommitSHA
	if ver == "" {
		ver = "dev"
	}
	if commit == "" {
		commit = "unknown"
	}
	buildInfo := prometheus.NewGauge(prometheus.GaugeOpts{
		Namespace:   "combine",
		Name:        "build_info",
		Help:        "Always 1; labels carry the running build's version, commit and Go version",
		ConstLabels: prometheus.Labels{"version": ver, "commit": commit, "goversion": runtime.Version()},
	})
	buildInfo.Set(1)

	databaseUp := prometheus.NewGaugeFunc(prometheus.GaugeOpts{
		Namespace: "combine",
		Name:      "database_up",
		Help:      "1 if the database answered a ping at scrape time, else 0",
	}, func() float64 {
		if store == nil {
			return 0
		}
		ctx, cancel := context.WithTimeout(context.Background(), dbPingTimeout)
		defer cancel()
		if store.Ping(ctx) != nil {
			return 0
		}
		return 1
	})
	return []prometheus.Collector{buildInfo, databaseUp}
}

// register adds cs to reg, replacing collectors of the same name, so a second
// server in one process (tests) reports its own store.
func register(reg prometheus.Registerer, cs []prometheus.Collector) error {
	for _, c := range cs {
		if err := reg.Register(c); err != nil {
			var dup prometheus.AlreadyRegisteredError
			if !errors.As(err, &dup) {
				return err
			}
			reg.Unregister(dup.ExistingCollector)
			if err := reg.Register(c); err != nil {
				return err
			}
		}
	}
	return nil
}
