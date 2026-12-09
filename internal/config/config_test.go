package config

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
	"time"
)

func env(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func base() map[string]string {
	return map[string]string{
		"TORDEX_PUBLIC_URL":   "https://tordex.example.com/",
		"TORDEX_DATABASE_URL": "postgres://tordex:secretpw@postgres:5432/tordex?sslmode=disable",
	}
}

func with(kv ...string) map[string]string {
	m := base()
	for i := 0; i+1 < len(kv); i += 2 {
		m[kv[i]] = kv[i+1]
	}
	return m
}

func TestLoadDefaults(t *testing.T) {
	c, err := Load(env(base()))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if c.HTTPAddr != ":7000" {
		t.Errorf("HTTPAddr = %q", c.HTTPAddr)
	}
	if got := c.PublicURL.String(); got != "https://tordex.example.com" {
		t.Errorf("PublicURL = %q, want trailing slash trimmed", got)
	}
	for _, r := range AllRoles {
		if !c.Has(r) {
			t.Errorf("role %s should be on by default", r)
		}
	}
	if !c.DMMEnabled || c.DHTPort != 6881 || c.DHTQueryRate != 20 || c.DHTMetadataConcurrency != 64 {
		t.Errorf("unexpected defaults: %+v", c)
	}
	if len(c.Trackers) != len(DefaultTrackers) {
		t.Errorf("Trackers = %d, want defaults", len(c.Trackers))
	}
	if c.WaitForMiss != 0 || c.LogLevel != slog.LevelInfo {
		t.Errorf("WaitForMiss=%v LogLevel=%v", c.WaitForMiss, c.LogLevel)
	}
}

func TestLoadOverrides(t *testing.T) {
	c, err := Load(env(with(
		"TORDEX_HTTP_ADDR", "0.0.0.0:8080",
		"TORDEX_ROLES", " api , DHT ",
		"TORDEX_PROWLARR_URL", "http://prowlarr:9696/",
		"TORDEX_PROWLARR_API_KEY", "abc",
		"TORDEX_DMM_ENABLED", "false",
		"TORDEX_DHT_PORT", "51413",
		"TORDEX_TRACKERS", "udp://a.example:1337/announce, https://b.example/announce",
		"TORDEX_WAIT_FOR_MISS_MS", "1500",
		"TORDEX_LOG_LEVEL", "debug",
	)))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got := strings.Join(c.RoleList(), ","); got != "api,dht" {
		t.Errorf("roles = %q", got)
	}
	if c.ProwlarrURL != "http://prowlarr:9696" {
		t.Errorf("ProwlarrURL = %q", c.ProwlarrURL)
	}
	if c.DMMEnabled || c.DHTPort != 51413 || len(c.Trackers) != 2 {
		t.Errorf("unexpected: %+v", c)
	}
	if c.WaitForMiss != 1500*time.Millisecond || c.LogLevel != slog.LevelDebug {
		t.Errorf("WaitForMiss=%v LogLevel=%v", c.WaitForMiss, c.LogLevel)
	}
}

func TestLoadErrors(t *testing.T) {
	tests := []struct {
		name    string
		env     map[string]string
		wantErr string
	}{
		{"missing public url", map[string]string{"TORDEX_DATABASE_URL": "postgres://x@y/z"}, "TORDEX_PUBLIC_URL is required"},
		{"missing database url", map[string]string{"TORDEX_PUBLIC_URL": "http://x"}, "TORDEX_DATABASE_URL is required"},
		{"relative public url", with("TORDEX_PUBLIC_URL", "tordex.local"), "absolute http(s) URL"},
		{"non-postgres db", with("TORDEX_DATABASE_URL", "mysql://x@y/z"), "postgres:// URL"},
		{"bad http addr", with("TORDEX_HTTP_ADDR", "7000"), "TORDEX_HTTP_ADDR"},
		{"unknown role", with("TORDEX_ROLES", "api,scraper"), `unknown role "scraper"`},
		{"empty roles", with("TORDEX_ROLES", " , "), "at least one role"},
		{"prowlarr url without key", with("TORDEX_PROWLARR_URL", "http://p:9696"), "must be set together"},
		{"dht port out of range", with("TORDEX_DHT_PORT", "70000"), "TORDEX_DHT_PORT"},
		{"wait too long", with("TORDEX_WAIT_FOR_MISS_MS", "5001"), "TORDEX_WAIT_FOR_MISS_MS"},
		{"bad bool", with("TORDEX_DMM_ENABLED", "maybe"), "TORDEX_DMM_ENABLED"},
		{"bad tracker", with("TORDEX_TRACKERS", "ftp://x/announce"), "invalid tracker URL"},
		{"bad log level", with("TORDEX_LOG_LEVEL", "loud"), "TORDEX_LOG_LEVEL"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, err := Load(env(tt.env))
			if err == nil {
				t.Fatalf("expected error, got config %+v", c)
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("error %q does not contain %q", err, tt.wantErr)
			}
		})
	}
}

func TestLoadReportsAllErrors(t *testing.T) {
	_, err := Load(env(map[string]string{"TORDEX_DHT_PORT": "x"}))
	if err == nil {
		t.Fatal("expected error")
	}
	for _, want := range []string{"TORDEX_PUBLIC_URL", "TORDEX_DATABASE_URL", "TORDEX_DHT_PORT"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q missing %s", err, want)
		}
	}
}

func TestLogValueRedactsSecrets(t *testing.T) {
	c, err := Load(env(with(
		"TORDEX_PROWLARR_URL", "http://p:9696",
		"TORDEX_PROWLARR_API_KEY", "prowlarr-key-123",
		"TORDEX_TMDB_API_KEY", "tmdb-key-456",
		"TORDEX_ADDON_PASSWORD", "hunter2",
	)))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	var buf bytes.Buffer
	slog.New(slog.NewJSONHandler(&buf, nil)).Info("cfg", "config", c)
	out := buf.String()
	for _, secret := range []string{"secretpw", "prowlarr-key-123", "tmdb-key-456", "hunter2"} {
		if strings.Contains(out, secret) {
			t.Errorf("log output leaks %q: %s", secret, out)
		}
	}
	if !strings.Contains(out, `"public_url":"https://tordex.example.com"`) {
		t.Errorf("log output missing public_url: %s", out)
	}
}
