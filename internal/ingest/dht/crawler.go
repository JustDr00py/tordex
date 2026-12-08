// Package dht crawls the public mainline DHT for torrents: BEP 51
// sample_infohashes finds infohashes, BEP 9 (package metafetch) fetches
// their names and file lists, and a junk filter keeps only likely video.
// Kept torrents are stored with source "dht" and matched later (parse
// backlog + local title matching), like DMM torrents.
package dht

import (
	"context"
	"crypto/rand"
	"errors"
	"log/slog"
	"net"
	"sync"
	"time"

	"github.com/anacrolix/dht/v2"
	"github.com/anacrolix/dht/v2/krpc"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/tordex/tordex/internal/metafetch"
	"github.com/tordex/tordex/internal/store"
)

// Source is the torrents.sources name.
const Source = "dht"

// Defaults.
const (
	DefaultMetadataTimeout = 15 * time.Second
	queueSize              = 10_000
	frontierSize           = 20_000
	seenSize               = 500_000
	queryTimeout           = 10 * time.Second
	minInterval            = time.Minute
	maxInterval            = 6 * time.Hour // BEP 51 caps interval at 21600 s
	unsupportedRetry       = 6 * time.Hour // node without BEP 51: ask again much later
	maxInFlight            = 64
)

// Fetcher fetches metadata (metafetch.Fetcher).
type Fetcher interface {
	Fetch(ctx context.Context, h store.InfoHash) (metafetch.Metadata, error)
}

// Store is what the crawler needs from store.Store.
type Store interface {
	KnownInfoHashes(ctx context.Context, hs [][20]byte) (map[[20]byte]bool, error)
	UpsertTorrent(ctx context.Context, t store.Torrent) (bool, error)
}

// Querier sends a DHT query (*dht.Server).
type Querier interface {
	Query(ctx context.Context, addr dht.Addr, q string, input dht.QueryInput) dht.QueryResult
	Nodes() []krpc.NodeInfo
}

// Crawler samples the DHT and stores torrents that pass the junk filter.
type Crawler struct {
	DHT                 Querier
	Fetcher             Fetcher
	Store               Store
	Log                 *slog.Logger
	QueryRate           int // sample_infohashes queries per second
	MetadataConcurrency int
	MetadataTimeout     time.Duration
	Metrics             *Metrics

	frontier *frontier
	seen     *seenSet
	queue    chan [20]byte
}

// Run crawls until ctx ends.
func (c *Crawler) Run(ctx context.Context) error {
	if c.QueryRate <= 0 || c.MetadataConcurrency <= 0 {
		return errors.New("dht crawler: query rate and metadata concurrency must be positive")
	}
	if c.MetadataTimeout <= 0 {
		c.MetadataTimeout = DefaultMetadataTimeout
	}
	if c.Metrics == nil {
		c.Metrics = NewMetrics(nil)
	}
	c.frontier, c.seen = newFrontier(frontierSize), newSeenSet(seenSize)
	c.queue = make(chan [20]byte, queueSize)

	var wg sync.WaitGroup
	for range c.MetadataConcurrency {
		wg.Go(func() { c.fetchLoop(ctx) })
	}
	c.sampleLoop(ctx)
	wg.Wait()
	return nil
}

// sampleLoop sends at most QueryRate queries per second to due nodes.
func (c *Crawler) sampleLoop(ctx context.Context) {
	tick := time.NewTicker(time.Second / time.Duration(c.QueryRate))
	defer tick.Stop()
	inFlight := make(chan struct{}, maxInFlight)
	var wg sync.WaitGroup
	defer wg.Wait()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		c.Metrics.frontier.Set(float64(c.frontier.len()))
		if n, ok := c.DHT.(interface{ NumNodes() int }); ok {
			c.Metrics.routing.Set(float64(n.NumNodes()))
		}
		c.Metrics.queue.Set(float64(len(c.queue)))
		addr := c.frontier.next(time.Now(), queryTimeout*2)
		if addr == nil {
			// Nothing due: seed the frontier from the routing table.
			for _, ni := range c.DHT.Nodes() {
				c.frontier.add(ni.Addr.UDP())
			}
			continue
		}
		select {
		case inFlight <- struct{}{}:
		default:
			continue // too many slow nodes; skip this tick
		}
		wg.Go(func() {
			defer func() { <-inFlight }()
			c.sample(ctx, addr)
		})
	}
}

// sample asks one node for a sample of the infohashes it stores.
func (c *Crawler) sample(ctx context.Context, addr *net.UDPAddr) {
	var target krpc.ID
	_, _ = rand.Read(target[:]) // random target: the returned nodes widen the walk
	qctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	res := c.DHT.Query(qctx, dht.NewAddr(addr), "sample_infohashes", dht.QueryInput{
		MsgArgs:  krpc.MsgArgs{Target: target},
		NumTries: 1,
	})
	if res.Err != nil || res.Reply.R == nil {
		if ctx.Err() == nil {
			c.Metrics.queries.WithLabelValues("error").Inc()
			c.frontier.drop(addr)
		}
		return
	}
	r := res.Reply.R
	for _, n := range r.Nodes {
		c.frontier.add(n.Addr.UDP())
	}
	if r.Samples == nil {
		c.Metrics.queries.WithLabelValues("unsupported").Inc()
		c.frontier.schedule(addr, time.Now().Add(unsupportedRetry))
		return
	}
	c.Metrics.queries.WithLabelValues("ok").Inc()
	interval := maxInterval
	if r.Interval != nil {
		interval = min(max(time.Duration(*r.Interval)*time.Second, minInterval), maxInterval)
	}
	c.frontier.schedule(addr, time.Now().Add(interval))

	samples := *r.Samples
	c.Metrics.samples.Add(float64(len(samples)))
	var fresh [][20]byte
	for _, h := range samples {
		if c.seen.add(h) {
			fresh = append(fresh, h)
		}
	}
	if len(fresh) == 0 {
		return
	}
	known, err := c.Store.KnownInfoHashes(ctx, fresh)
	if err != nil {
		c.Log.Warn("dht: known infohashes", "err", err)
		return
	}
	for _, h := range fresh {
		if known[h] {
			c.Metrics.known.Inc()
			continue
		}
		select {
		case c.queue <- h:
		default:
			c.Metrics.dropped.Inc() // metadata workers can't keep up
		}
	}
}

// fetchLoop fetches metadata for queued infohashes and stores keepers.
func (c *Crawler) fetchLoop(ctx context.Context) {
	for {
		var h [20]byte
		select {
		case <-ctx.Done():
			return
		case h = <-c.queue:
		}
		fctx, cancel := context.WithTimeout(ctx, c.MetadataTimeout)
		md, err := c.Fetcher.Fetch(fctx, h)
		cancel()
		switch {
		case ctx.Err() != nil:
			return
		case errors.Is(err, metafetch.ErrTimeout):
			c.Metrics.metadata.WithLabelValues("timeout").Inc()
			continue
		case err != nil:
			c.Metrics.metadata.WithLabelValues("error").Inc()
			continue
		}
		c.Metrics.metadata.WithLabelValues("ok").Inc()
		if ok, reason := Keep(md.Name, md.Files); !ok {
			c.Metrics.rejected.WithLabelValues(reason).Inc()
			continue
		}
		if _, err := c.Store.UpsertTorrent(ctx, store.Torrent{InfoHash: h, Name: md.Name, Files: md.Files, Sources: []string{Source}}); err != nil {
			c.Log.Warn("dht: store torrent", "err", err)
			continue
		}
		c.Metrics.kept.Inc()
	}
}

// Metrics are the crawler's Prometheus metrics (tordex_dht_*).
type Metrics struct {
	queries  *prometheus.CounterVec
	samples  prometheus.Counter
	known    prometheus.Counter
	dropped  prometheus.Counter
	metadata *prometheus.CounterVec
	rejected *prometheus.CounterVec
	kept     prometheus.Counter
	frontier prometheus.Gauge
	routing  prometheus.Gauge
	queue    prometheus.Gauge
}

// NewMetrics creates the metrics and registers them with reg (if not nil).
func NewMetrics(reg prometheus.Registerer) *Metrics {
	m := &Metrics{
		queries: prometheus.NewCounterVec(prometheus.CounterOpts{Name: "tordex_dht_queries_total",
			Help: "sample_infohashes queries by result (ok, unsupported, error)."}, []string{"result"}),
		samples: prometheus.NewCounter(prometheus.CounterOpts{Name: "tordex_dht_samples_total",
			Help: "Infohashes received in samples."}),
		known: prometheus.NewCounter(prometheus.CounterOpts{Name: "tordex_dht_known_total",
			Help: "Sampled infohashes already in the database."}),
		dropped: prometheus.NewCounter(prometheus.CounterOpts{Name: "tordex_dht_queue_dropped_total",
			Help: "New infohashes dropped because the metadata queue was full."}),
		metadata: prometheus.NewCounterVec(prometheus.CounterOpts{Name: "tordex_dht_metadata_total",
			Help: "Metadata fetches by result (ok, timeout, error)."}, []string{"result"}),
		rejected: prometheus.NewCounterVec(prometheus.CounterOpts{Name: "tordex_dht_rejected_total",
			Help: "Fetched torrents dropped by the junk filter, by reason."}, []string{"reason"}),
		kept: prometheus.NewCounter(prometheus.CounterOpts{Name: "tordex_dht_kept_total",
			Help: "Torrents stored from the DHT."}),
		frontier: prometheus.NewGauge(prometheus.GaugeOpts{Name: "tordex_dht_frontier_nodes",
			Help: "DHT nodes known to the sampler."}),
		routing: prometheus.NewGauge(prometheus.GaugeOpts{Name: "tordex_dht_routing_table_nodes",
			Help: "Nodes in the DHT server's routing table."}),
		queue: prometheus.NewGauge(prometheus.GaugeOpts{Name: "tordex_dht_metadata_queue",
			Help: "Infohashes waiting for a metadata fetch."}),
	}
	if reg != nil {
		reg.MustRegister(m.queries, m.samples, m.known, m.dropped, m.metadata, m.rejected, m.kept, m.frontier, m.routing, m.queue)
	}
	return m
}
