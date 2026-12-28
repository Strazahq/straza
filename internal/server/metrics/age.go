package metrics

import (
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

// ageGauge is a gauge that exports how old a point in time is at the scrape,
// so its value grows while nothing sets it. A point in the future, which a
// clock that ran ahead sets, is zero seconds old. Without a point it exports
// no series at all, which a plain gauge cannot do.
type ageGauge struct {
	desc *prometheus.Desc
	at   atomic.Pointer[time.Time]
}

// Describe implements prometheus.Collector.
func (g *ageGauge) Describe(ch chan<- *prometheus.Desc) { ch <- g.desc }

// Collect implements prometheus.Collector.
func (g *ageGauge) Collect(ch chan<- prometheus.Metric) {
	if at := g.at.Load(); at != nil && !at.IsZero() {
		ch <- prometheus.MustNewConstMetric(g.desc, prometheus.GaugeValue, max(0, time.Since(*at).Seconds()))
	}
}
