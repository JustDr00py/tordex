package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/tordex/tordex/internal/addon"
	"github.com/tordex/tordex/internal/config"
	"github.com/tordex/tordex/internal/ingest/dmm"
	"github.com/tordex/tordex/internal/ingest/torznab"
	"github.com/tordex/tordex/internal/jobs"
	"github.com/tordex/tordex/internal/match"
	"github.com/tordex/tordex/internal/meta"
	"github.com/tordex/tordex/internal/metafetch"
	"github.com/tordex/tordex/internal/obs"
	"github.com/tordex/tordex/internal/store"
	"github.com/tordex/tordex/internal/trackerscrape"
)

const shutdownTimeout = 10 * time.Second

func serve(getenv func(string) string, stderr io.Writer) int {
	cfg, err := config.Load(getenv)
	if err != nil {
		fmt.Fprintf(stderr, "invalid configuration:\n%v\n", err)
		return 1
	}
	log := obs.NewLogger(stderr, cfg.LogLevel)
	slog.SetDefault(log)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	db, err := store.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		log.Error("cannot create database pool", "err", err)
		return 1
	}
	defer db.Close()

	applied, err := migrateWithRetry(ctx, db, log)
	if err != nil {
		log.Error("database migration failed", "err", err)
		return 1
	}
	for _, m := range applied {
		log.Info("applied migration", "version", m.Version, "source", m.Source)
	}

	queue := jobs.NewQueue(db.Pool)
	metaSvc := meta.New(db, cfg.TMDBAPIKey, version, log)
	matcher := &match.Service{Store: db, Titles: metaSvc, Log: log}
	var tz *torznab.Client
	if cfg.ProwlarrURL != "" {
		tz = torznab.New(cfg.ProwlarrURL, cfg.ProwlarrAPIKey, db, log)
	}
	var dmmImp *dmm.Importer
	if cfg.DMMEnabled {
		dmmImp = dmm.New(db, version, log)
	}
	var mf *metafetch.Fetcher
	if cfg.Has(config.RoleIngest) && cfg.FileFetch {
		if mf, err = metafetch.New(cfg.DHTPort, cfg.Trackers, log); err != nil {
			log.Error("cannot start the metadata fetcher; file lists won't be fetched", "err", err)
			mf = nil
		} else {
			defer mf.Close()
		}
	}
	var seeds *trackerscrape.Refresher
	if cfg.Has(config.RoleSeeds) {
		trackers := trackerscrape.Trackers(cfg.Trackers)
		defer func() {
			for _, t := range trackers {
				t.Close()
			}
		}()
		seeds = &trackerscrape.Refresher{Store: db, Trackers: trackers, Log: log,
			HotAge: trackerscrape.DefaultHotAge, ColdAge: trackerscrape.DefaultColdAge, MaxRun: trackerscrape.DefaultMaxRun}
	}
	handlers := jobHandlers(db, queue, metaSvc, matcher, tz, dmmImp, mf, seeds, log)
	if !cfg.Has(config.RoleIngest) {
		// Run only this process's own roles' jobs; ingest jobs wait for an
		// ingest process.
		for kind := range handlers {
			if kind != JobScrapeSeeds {
				delete(handlers, kind)
			}
		}
	}
	runner := &jobs.Runner{Queue: queue, Handlers: handlers, Log: log}
	var workers sync.WaitGroup
	if len(handlers) > 0 && (cfg.Has(config.RoleIngest) || cfg.Has(config.RoleSeeds)) {
		workers.Go(func() {
			if err := runner.Run(ctx); err != nil {
				log.Error("job runner stopped", "err", err)
			}
		})
	}
	if seeds != nil {
		workers.Go(func() {
			every(ctx, queue, runner.Wake, 30*time.Minute, jobs.NewJob{Kind: JobScrapeSeeds, DedupeKey: "all"}, log)
		})
	}
	if cfg.Has(config.RoleIngest) {
		// Parse new torrents promptly; slowly match the backlog in the background.
		workers.Go(func() {
			every(ctx, queue, runner.Wake, time.Hour, jobs.NewJob{Kind: JobParsePending, DedupeKey: "all"}, log)
		})
		workers.Go(func() {
			every(ctx, queue, runner.Wake, time.Hour, jobs.NewJob{Kind: JobMatchPending, DedupeKey: "all"}, log)
		})
		if mf != nil {
			workers.Go(func() {
				every(ctx, queue, runner.Wake, 15*time.Minute, jobs.NewJob{Kind: JobFetchFiles, DedupeKey: "all"}, log)
			})
		}
		if dmmImp != nil {
			workers.Go(func() {
				every(ctx, queue, runner.Wake, 6*time.Hour, jobs.NewJob{Kind: JobDMMImport, DedupeKey: "all"}, log)
			})
		}
	}
	// Request counts drive the popular-title refresh (searches always run).
	requests := &addon.RequestCounter{Store: db, Log: log}
	if cfg.Has(config.RoleAPI) {
		workers.Go(func() { requests.Run(ctx, time.Minute) })
	}
	if cfg.Has(config.RoleIngest) {
		refresher := &addon.PopularRefresher{Store: db, Jobs: queue, Wake: runner.Wake, Log: log,
			Top: addon.DefaultRefreshTop, Window: addon.DefaultRefreshWindow,
			MaxAge: addon.DefaultRefreshMaxAge, Every: addon.DefaultRefreshEvery}
		workers.Go(func() { refresher.Run(ctx) })
	}
	// Stop and drain the workers on every return path (stop cancels ctx even
	// when the HTTP server failed on its own).
	defer func() { stop(); workers.Wait() }()

	mux := http.NewServeMux()
	obs.Register(mux, obs.NewRegistry(version), db, version, log)
	if cfg.Has(config.RoleAPI) {
		(&addon.Server{
			PublicURL: cfg.PublicURL.String(), Version: version, Password: cfg.AddonPassword, Log: log,
			Store: db, Trackers: cfg.Trackers, Jobs: queue, Wake: runner.Wake,
			// Searches always run: stored torrents are matched locally by
			// title, plus Prowlarr when configured.
			SearchEnabled: true, WaitForMiss: cfg.WaitForMiss, Requests: requests,
		}).Register(mux)
	}

	srv := &http.Server{
		Addr:              cfg.HTTPAddr,
		Handler:           addon.Middleware(mux, log),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       120 * time.Second,
		ErrorLog:          slog.NewLogLogger(log.Handler(), slog.LevelWarn),
	}

	errCh := make(chan error, 1)
	go func() {
		log.Info("tordex starting", "version", version, "config", cfg)
		errCh <- srv.ListenAndServe()
	}()

	select {
	case err := <-errCh:
		if !errors.Is(err, http.ErrServerClosed) {
			log.Error("http server failed", "err", err)
			return 1
		}
		return 0
	case <-ctx.Done():
	}

	log.Info("shutting down", "timeout", shutdownTimeout.String())
	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		log.Error("graceful shutdown failed", "err", err)
		return 1
	}
	log.Info("stopped")
	return 0
}
