package obs

import (
	"context"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

// Sample is one gauge value read at scrape time.
type Sample struct {
	Name   string // a metric registered in the collector's descs
	Labels []string
	Value  float64
}

// FuncCollector reports gauges computed at scrape time (database counts,
// in-memory breaker states). Read must be quick; it gets a timeout.
type FuncCollector struct {
	descs   map[string]*prometheus.Desc
	read    func(ctx context.Context) ([]Sample, error)
	timeout time.Duration
	errs    prometheus.Counter
}

// GaugeDef declares one gauge of a FuncCollector.
type GaugeDef struct {
	Name, Help string
	Labels     []string
}

// NewFuncCollector returns a collector of the given gauges. Failed reads
// count in tordex_scrape_errors_total{collector=name} and report nothing.
func NewFuncCollector(name string, defs []GaugeDef, read func(ctx context.Context) ([]Sample, error)) *FuncCollector {
	c := &FuncCollector{descs: map[string]*prometheus.Desc{}, read: read, timeout: 2 * time.Second,
		errs: prometheus.NewCounter(prometheus.CounterOpts{Name: "tordex_scrape_errors_total",
			Help: "Failed reads of scrape-time metrics.", ConstLabels: prometheus.Labels{"collector": name}})}
	for _, d := range defs {
		c.descs[d.Name] = prometheus.NewDesc(d.Name, d.Help, d.Labels, nil)
	}
	return c
}

// Describe implements prometheus.Collector.
func (c *FuncCollector) Describe(ch chan<- *prometheus.Desc) {
	for _, d := range c.descs {
		ch <- d
	}
	c.errs.Describe(ch)
}

// Collect implements prometheus.Collector.
func (c *FuncCollector) Collect(ch chan<- prometheus.Metric) {
	ctx, cancel := context.WithTimeout(context.Background(), c.timeout)
	defer cancel()
	samples, err := c.read(ctx)
	if err != nil {
		c.errs.Inc()
	}
	for _, s := range samples {
		if d, ok := c.descs[s.Name]; ok {
			if m, err := prometheus.NewConstMetric(d, prometheus.GaugeValue, s.Value, s.Labels...); err == nil {
				ch <- m
			}
		}
	}
	c.errs.Collect(ch)
}
