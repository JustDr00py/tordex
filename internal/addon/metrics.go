package addon

import "github.com/prometheus/client_golang/prometheus"

// Metrics are the addon's Prometheus counters. A nil *Metrics does nothing.
type Metrics struct {
	cache    *prometheus.CounterVec
	checks   *prometheus.CounterVec
	resolves *prometheus.CounterVec
}

// NewMetrics registers the addon metrics with reg.
func NewMetrics(reg prometheus.Registerer) *Metrics {
	m := &Metrics{
		cache: prometheus.NewCounterVec(prometheus.CounterOpts{Name: "tordex_stream_cache_total",
			Help: "Stream responses by response-cache result (hit, miss)."}, []string{"result"}),
		checks: prometheus.NewCounterVec(prometheus.CounterOpts{Name: "tordex_debrid_checks_total",
			Help: "Background debrid cache checks by provider and result (ok, error)."}, []string{"provider", "result"}),
		resolves: prometheus.NewCounterVec(prometheus.CounterOpts{Name: "tordex_debrid_resolves_total",
			Help: "Debrid play resolves by provider and result (ok, cached, error, busy)."}, []string{"provider", "result"}),
	}
	reg.MustRegister(m.cache, m.checks, m.resolves)
	return m
}

func (m *Metrics) cacheResult(hit bool) {
	if m == nil {
		return
	}
	if hit {
		m.cache.WithLabelValues("hit").Inc()
	} else {
		m.cache.WithLabelValues("miss").Inc()
	}
}

func (m *Metrics) check(provider string, err error) {
	if m != nil {
		m.checks.WithLabelValues(provider, okOr(err, "error")).Inc()
	}
}

func (m *Metrics) resolve(provider, result string) {
	if m != nil {
		m.resolves.WithLabelValues(provider, result).Inc()
	}
}

func okOr(err error, bad string) string {
	if err != nil {
		return bad
	}
	return "ok"
}
