// Package config loads Tordex configuration from environment variables.
// Environment variables are the only configuration source (see Plans/TDD.md §9).
package config

import (
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Role is a group of work that a tordex process can run.
type Role string

const (
	RoleAPI    Role = "api"    // Stremio addon HTTP API
	RoleIngest Role = "ingest" // Torznab + DMM ingest workers
	RoleDHT    Role = "dht"    // DHT crawler
	RoleSeeds  Role = "seeds"  // tracker scrape / seed refresh
	RoleDebrid Role = "debrid" // background debrid cache checks
)

// AllRoles lists every role in a stable order.
var AllRoles = []Role{RoleAPI, RoleIngest, RoleDHT, RoleSeeds, RoleDebrid}

// MaxWaitForMiss is the upper bound for TORDEX_WAIT_FOR_MISS_MS. It stays
// below AIOStreams' default per-addon timeout (7 s). The wait usually ends
// sooner: as soon as the search's local matches are stored.
const MaxWaitForMiss = 5 * time.Second

// DefaultTrackers is used for tracker scraping and magnet sources when
// TORDEX_TRACKERS is not set.
var DefaultTrackers = []string{
	"udp://tracker.opentrackr.org:1337/announce",
	"udp://open.demonii.com:1337/announce",
	"udp://open.stealth.si:80/announce",
	"udp://tracker.torrent.eu.org:451/announce",
	"udp://exodus.desync.com:6969/announce",
}

// Config is the full, checked runtime configuration.
type Config struct {
	HTTPAddr    string
	PublicURL   *url.URL
	DatabaseURL string
	Roles       map[Role]bool

	ProwlarrURL    string
	ProwlarrAPIKey string
	DMMEnabled     bool

	DHTPort                int  // also the metadata fetcher's peer port (TCP + UDP)
	FileFetch              bool // TORDEX_FILE_FETCH: fetch file lists of season packs (BEP 9)
	DHTQueryRate           int  // sample_infohashes queries per second
	DHTMetadataConcurrency int

	Trackers    []string
	TMDBAPIKey  string
	WaitForMiss time.Duration
	// DebridAllowKeyLinks lets play redirects carry the debrid key (TorBox
	// links do). Only for clients that don't pass links on, like Blockbustr.
	DebridAllowKeyLinks bool
	AddonPassword       string
	LogLevel            slog.Level
}

// Has reports whether the process should run the given role.
func (c *Config) Has(r Role) bool { return c.Roles[r] }

// RoleList returns the enabled roles in AllRoles order.
func (c *Config) RoleList() []string {
	out := make([]string, 0, len(c.Roles))
	for _, r := range AllRoles {
		if c.Roles[r] {
			out = append(out, string(r))
		}
	}
	return out
}

// LogValue keeps secrets (DB password, API keys, addon password) out of logs.
func (c *Config) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("http_addr", c.HTTPAddr),
		slog.String("public_url", c.PublicURL.String()),
		slog.Any("roles", c.RoleList()),
		slog.Bool("prowlarr", c.ProwlarrURL != ""),
		slog.Bool("dmm", c.DMMEnabled),
		slog.Int("dht_port", c.DHTPort),
		slog.Bool("file_fetch", c.FileFetch),
		slog.Int("trackers", len(c.Trackers)),
		slog.Bool("tmdb", c.TMDBAPIKey != ""),
		slog.String("wait_for_miss", c.WaitForMiss.String()),
		slog.Bool("debrid_allow_key_links", c.DebridAllowKeyLinks),
		slog.Bool("addon_password", c.AddonPassword != ""),
		slog.String("log_level", c.LogLevel.String()),
	)
}

// Load reads and checks configuration using getenv (normally os.Getenv).
// It reports every problem at once instead of stopping at the first one.
func Load(getenv func(string) string) (*Config, error) {
	l := loader{getenv: getenv}
	c := &Config{
		HTTPAddr:               l.str("TORDEX_HTTP_ADDR", ":7000"),
		DatabaseURL:            l.str("TORDEX_DATABASE_URL", ""),
		ProwlarrURL:            strings.TrimRight(l.str("TORDEX_PROWLARR_URL", ""), "/"),
		ProwlarrAPIKey:         l.str("TORDEX_PROWLARR_API_KEY", ""),
		DMMEnabled:             l.boolean("TORDEX_DMM_ENABLED", true),
		DHTPort:                l.integer("TORDEX_DHT_PORT", 6881, 1, 65535),
		FileFetch:              l.boolean("TORDEX_FILE_FETCH", true),
		DHTQueryRate:           l.integer("TORDEX_DHT_QUERY_RATE", 20, 1, 1000),
		DHTMetadataConcurrency: l.integer("TORDEX_DHT_METADATA_CONCURRENCY", 64, 1, 4096),
		TMDBAPIKey:             l.str("TORDEX_TMDB_API_KEY", ""),
		AddonPassword:          l.str("TORDEX_ADDON_PASSWORD", ""),
	}

	if _, _, err := net.SplitHostPort(c.HTTPAddr); err != nil {
		l.fail("TORDEX_HTTP_ADDR must be host:port or :port, got %q", c.HTTPAddr)
	}

	c.PublicURL = l.absURL("TORDEX_PUBLIC_URL", true)

	if c.DatabaseURL == "" {
		l.fail("TORDEX_DATABASE_URL is required")
	} else if u, err := url.Parse(c.DatabaseURL); err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") {
		l.fail("TORDEX_DATABASE_URL must be a postgres:// URL")
	}

	if (c.ProwlarrURL == "") != (c.ProwlarrAPIKey == "") {
		l.fail("TORDEX_PROWLARR_URL and TORDEX_PROWLARR_API_KEY must be set together")
	}
	if c.ProwlarrURL != "" {
		l.absURL("TORDEX_PROWLARR_URL", false)
	}

	c.Roles = l.roles("TORDEX_ROLES")
	c.Trackers = l.trackers("TORDEX_TRACKERS")

	waitMS := l.integer("TORDEX_WAIT_FOR_MISS_MS", 0, 0, int(MaxWaitForMiss/time.Millisecond))
	c.WaitForMiss = time.Duration(waitMS) * time.Millisecond
	c.DebridAllowKeyLinks = l.boolean("TORDEX_DEBRID_ALLOW_KEY_LINKS", false)

	if err := c.LogLevel.UnmarshalText([]byte(l.str("TORDEX_LOG_LEVEL", "info"))); err != nil {
		l.fail("TORDEX_LOG_LEVEL must be one of debug, info, warn, error")
	}

	if len(l.errs) > 0 {
		return nil, errors.Join(l.errs...)
	}
	return c, nil
}

type loader struct {
	getenv func(string) string
	errs   []error
}

func (l *loader) fail(format string, args ...any) {
	l.errs = append(l.errs, fmt.Errorf(format, args...))
}

func (l *loader) str(key, def string) string {
	if v := strings.TrimSpace(l.getenv(key)); v != "" {
		return v
	}
	return def
}

func (l *loader) integer(key string, def, minV, maxV int) int {
	raw := l.str(key, "")
	if raw == "" {
		return def
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < minV || n > maxV {
		l.fail("%s must be an integer between %d and %d, got %q", key, minV, maxV, raw)
		return def
	}
	return n
}

func (l *loader) boolean(key string, def bool) bool {
	raw := l.str(key, "")
	if raw == "" {
		return def
	}
	b, err := strconv.ParseBool(raw)
	if err != nil {
		l.fail("%s must be true or false, got %q", key, raw)
		return def
	}
	return b
}

func (l *loader) absURL(key string, required bool) *url.URL {
	raw := l.str(key, "")
	if raw == "" {
		if required {
			l.fail("%s is required", key)
		}
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		l.fail("%s must be an absolute http(s) URL, got %q", key, raw)
		return nil
	}
	u.Path = strings.TrimRight(u.Path, "/")
	return u
}

func (l *loader) roles(key string) map[Role]bool {
	out := make(map[Role]bool, len(AllRoles))
	raw := l.str(key, "")
	if raw == "" {
		for _, r := range AllRoles {
			out[r] = true
		}
		return out
	}
	valid := make(map[Role]bool, len(AllRoles))
	for _, r := range AllRoles {
		valid[r] = true
	}
	for _, part := range strings.Split(raw, ",") {
		r := Role(strings.ToLower(strings.TrimSpace(part)))
		if r == "" {
			continue
		}
		if !valid[r] {
			l.fail("%s: unknown role %q (valid: api, ingest, dht, seeds, debrid)", key, r)
			continue
		}
		out[r] = true
	}
	if len(out) == 0 {
		l.fail("%s must list at least one role", key)
	}
	return out
}

func (l *loader) trackers(key string) []string {
	raw := l.str(key, "")
	if raw == "" {
		return append([]string(nil), DefaultTrackers...)
	}
	var out []string
	for _, part := range strings.Split(raw, ",") {
		t := strings.TrimSpace(part)
		if t == "" {
			continue
		}
		u, err := url.Parse(t)
		if err != nil || u.Host == "" || (u.Scheme != "udp" && u.Scheme != "http" && u.Scheme != "https") {
			l.fail("%s: invalid tracker URL %q (need udp://, http:// or https://)", key, t)
			continue
		}
		out = append(out, t)
	}
	return out
}
