package addon

import (
	"encoding/json"
	"github.com/tordex/tordex/internal/obs"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/tordex/tordex/internal/store"
)

// Server holds what the addon handlers need.
type Server struct {
	PublicURL string // no trailing slash
	Version   string
	Password  string // TORDEX_ADDON_PASSWORD; "" = open
	Log       *slog.Logger

	Store         *store.Store
	Trackers      []string        // added to streams as tracker: sources
	Jobs          Enqueuer        // nil = never enqueue
	Wake          func()          // optional: nudge the in-process job runner
	SearchEnabled bool            // a search source is configured; enqueue searches on a miss
	WaitForMiss   time.Duration   // TORDEX_WAIT_FOR_MISS_MS: wait for the first search of a title
	Requests      *RequestCounter // optional: counts requests per title for the popular refresh
	Debrid        *Debrid         // nil = debrid configs get plain P2P streams and no play route
	Metrics       *Metrics        // optional

	cache   *cache
	noCache bool // benchmarks: measure the database path
}

// Register adds the addon routes to mux.
func (s *Server) Register(mux *http.ServeMux) {
	if s.cache == nil {
		s.cache = newCache(10000)
	}
	mux.HandleFunc("GET /{cfg}/stream/{type}/{id}", s.withConfig(s.stream))
	mux.HandleFunc("GET /{cfg}/play/{hash}/{idx}", s.withConfig(s.play))
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/configure", http.StatusFound)
	})
	mux.HandleFunc("GET /manifest.json", s.manifest)
	mux.HandleFunc("GET /{cfg}/manifest.json", s.withConfig(s.manifestCfg))
	mux.HandleFunc("GET /configure", s.configure)
	// Stremio's "Configure" button opens {addon base}/configure.
	mux.HandleFunc("GET /{cfg}/configure", s.configure)
}

// Manifest is the Stremio addon manifest.
type Manifest struct {
	ID            string         `json:"id"`
	Version       string         `json:"version"`
	Name          string         `json:"name"`
	Description   string         `json:"description"`
	Resources     []string       `json:"resources"`
	Types         []string       `json:"types"`
	IDPrefixes    []string       `json:"idPrefixes"`
	Catalogs      []any          `json:"catalogs"`
	BehaviorHints map[string]any `json:"behaviorHints"`
}

func (s *Server) buildManifest(configured bool) Manifest {
	return Manifest{
		ID:          "community.tordex",
		Version:     semver(s.Version),
		Name:        "Tordex",
		Description: "Self-hosted torrent streams from DHT, DMM hashlists and Torznab, served from a local index.",
		Resources:   []string{"stream"},
		Types:       []string{"movie", "series"},
		IDPrefixes:  []string{"tt", "kitsu"},
		Catalogs:    []any{},
		BehaviorHints: map[string]any{
			"configurable": true,
			// Without a password the defaults work, so Stremio may install
			// the bare manifest directly.
			"configurationRequired": !configured && s.Password != "",
		},
	}
}

func (s *Server) manifest(w http.ResponseWriter, r *http.Request) {
	if s.Password != "" {
		// Still served (Stremio shows the Configure button from it), but
		// streams need a configured URL carrying the password.
		writeJSON(w, http.StatusOK, s.buildManifest(false), 0)
		return
	}
	writeJSON(w, http.StatusOK, s.buildManifest(false), time.Hour)
}

func (s *Server) manifestCfg(w http.ResponseWriter, r *http.Request, _ Config) {
	writeJSON(w, http.StatusOK, s.buildManifest(true), time.Hour)
}

// withConfig decodes and authorises the {cfg} path segment.
func (s *Server) withConfig(h func(http.ResponseWriter, *http.Request, Config)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		cfg, err := DecodeConfig(r.PathValue("cfg"))
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid config: " + err.Error()}, 0)
			return
		}
		if !passwordOK(s.Password, cfg.Password) {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "wrong or missing addon password"}, 0)
			return
		}
		h(w, r, cfg)
	}
}

var semverRe = regexp.MustCompile(`^\d+\.\d+\.\d+`)

// semver turns a build version into what Stremio accepts ("v1.2.3-4-gabc"
// → "1.2.3"; "dev" → "0.0.0").
func semver(v string) string {
	if m := semverRe.FindString(strings.TrimPrefix(v, "v")); m != "" {
		return m
	}
	return "0.0.0"
}

func writeJSON(w http.ResponseWriter, status int, v any, maxAge time.Duration) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	if maxAge > 0 {
		w.Header().Set("Cache-Control", "public, max-age="+itoa(int(maxAge.Seconds())))
	} else {
		w.Header().Set("Cache-Control", "no-store")
	}
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v) // client went away; nothing useful to do
}

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}

// --- middleware -------------------------------------------------------------

// Middleware wraps the whole mux: CORS for Stremio web/AIOStreams, and an
// access log that never records the config segment (it can hold debrid keys).
func Middleware(next http.Handler, log *slog.Logger, m *obs.HTTPMetrics) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Access-Control-Allow-Origin", "*")
		h.Set("Access-Control-Allow-Headers", "*")
		h.Set("Access-Control-Allow-Methods", "GET, OPTIONS")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		took := time.Since(start)
		m.Observe(r.Pattern, rec.status, took)
		log.Info("http request",
			"method", r.Method,
			"path", RedactPath(r.URL.Path),
			"route", r.Pattern,
			"status", rec.status,
			"took_ms", float64(took.Microseconds())/1000)
	})
}

// RedactPath replaces a config segment with "{cfg}". Any first segment that
// isn't a known fixed route is treated as config.
func RedactPath(p string) string {
	rest, ok := strings.CutPrefix(p, "/")
	if !ok || rest == "" {
		return p
	}
	first, tail, hasTail := strings.Cut(rest, "/")
	switch first {
	case "manifest.json", "configure", "healthz", "readyz", "metrics":
		return p
	}
	if !hasTail {
		return "/{cfg}"
	}
	return "/{cfg}/" + tail
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}
