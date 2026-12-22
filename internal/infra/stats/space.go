package stats

import (
	"context"

	"charm.land/log/v2"
	"github.com/prometheus/client_golang/prometheus"
)

var (
	bundleUsedDesc = prometheus.NewDesc("combine_web_bundle_storage_used_bytes",
		"Bytes of web bundles stored or reserved by uploads in progress", nil, nil)
	bundleBudgetDesc = prometheus.NewDesc("combine_web_bundle_storage_budget_bytes",
		"Bytes that all web bundles together may use (setting web_bundle_budget)", nil, nil)
	appStateUsedDesc = prometheus.NewDesc("combine_app_state_storage_used_bytes",
		"Bytes of app state of all users, counting every snapshot in full, plus those reserved by writes in progress", nil, nil)
	appStateBudgetDesc = prometheus.NewDesc("combine_app_state_storage_budget_bytes",
		"Bytes that the app state of all users together may use (setting web_app_state_budget)", nil, nil)
)

// Space is storage with a budget, both in bytes.
type Space interface {
	Usage(ctx context.Context) (int64, error)
	Budget(ctx context.Context) (int64, error)
}

type appStateKey struct{}

// WithAppState makes NewStatsServer report the space of app state.
func WithAppState(ctx context.Context, s Space) context.Context {
	return context.WithValue(ctx, appStateKey{}, s)
}

// spaceCollector reads the space at scrape time. A value that cannot be read is
// left out.
type spaceCollector struct {
	used, budget *prometheus.Desc
	space        Space
}

func (c spaceCollector) Describe(ch chan<- *prometheus.Desc) {
	ch <- c.used
	ch <- c.budget
}

func (c spaceCollector) Collect(ch chan<- prometheus.Metric) {
	ctx, cancel := context.WithTimeout(context.Background(), dbPingTimeout)
	defer cancel()
	for desc, read := range map[*prometheus.Desc]func(context.Context) (int64, error){
		c.used: c.space.Usage, c.budget: c.space.Budget,
	} {
		n, err := read(ctx)
		if err != nil {
			log.Error("failed to read storage metrics", "metric", desc.String(), "err", err)
			continue
		}
		ch <- prometheus.MustNewConstMetric(desc, prometheus.GaugeValue, float64(n))
	}
}
