package stats

import (
	"context"

	"charm.land/log/v2"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/Work-Fort/Combine/internal/app/bundles"
)

var (
	bundleUsedDesc = prometheus.NewDesc("combine_web_bundle_storage_used_bytes",
		"Bytes of web bundles stored or reserved by uploads in progress", nil, nil)
	bundleBudgetDesc = prometheus.NewDesc("combine_web_bundle_storage_budget_bytes",
		"Bytes that all web bundles together may use (setting web_bundle_budget)", nil, nil)
)

// bundleCollector reads the space of web bundles at scrape time. A value that
// cannot be read is left out.
type bundleCollector struct {
	svc *bundles.Service
}

func (c bundleCollector) Describe(ch chan<- *prometheus.Desc) {
	ch <- bundleUsedDesc
	ch <- bundleBudgetDesc
}

func (c bundleCollector) Collect(ch chan<- prometheus.Metric) {
	ctx, cancel := context.WithTimeout(context.Background(), dbPingTimeout)
	defer cancel()
	for desc, read := range map[*prometheus.Desc]func(context.Context) (int64, error){
		bundleUsedDesc: c.svc.Usage, bundleBudgetDesc: c.svc.Budget,
	} {
		n, err := read(ctx)
		if err != nil {
			log.Error("failed to read web bundle storage metrics", "err", err)
			continue
		}
		ch <- prometheus.MustNewConstMetric(desc, prometheus.GaugeValue, float64(n))
	}
}
