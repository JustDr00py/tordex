package addon

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestConfigRoundTrip(t *testing.T) {
	c := Config{Debrid: DebridRealDebrid, DebridKey: "abc/+=é", Res: []string{"2160p", "1080p"}, ShowCam: true,
		Sort: SortSeeders, Max: 20, Langs: []string{"fr"}, Password: "pw"}
	got, err := DecodeConfig(c.Encode())
	if err != nil {
		t.Fatal(err)
	}
	if got.Encode() != c.Encode() {
		t.Errorf("round trip: %+v != %+v", got, c)
	}
	if strings.ContainsAny(c.Encode(), "+/=") {
		t.Errorf("not URL-safe: %s", c.Encode())
	}
	// Empty object gets defaults.
	d, err := DecodeConfig(Config{}.Encode())
	if err != nil || d.Debrid != DebridNone || d.Sort != SortQuality || d.Max != DefaultMax {
		t.Errorf("defaults: %+v %v", d, err)
	}
}

func TestDecodeConfigErrors(t *testing.T) {
	enc := b64
	for name, seg := range map[string]string{
		"not base64":       "!!!",
		"not json":         b64("nope"),
		"unknown field":    enc(`{"zz":1}`),
		"bad debrid":       enc(`{"d":"premiumize"}`),
		"key without svc":  enc(`{"k":"x"}`),
		"svc without key":  enc(`{"d":"torbox"}`),
		"bad sort":         enc(`{"s":"random"}`),
		"bad resolution":   enc(`{"r":["8k"]}`),
		"too many streams": enc(`{"n":1000}`),
		"too long":         strings.Repeat("a", MaxConfigLen+1),
	} {
		if _, err := DecodeConfig(seg); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func b64(s string) string { return base64.RawURLEncoding.EncodeToString([]byte(s)) }

func newTestServer(t *testing.T, password string) (*httptest.Server, *bytes.Buffer) {
	t.Helper()
	var logs bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&logs, nil))
	s := &Server{PublicURL: "https://tordex.example", Version: "v1.2.3-4-gabc", Password: password, Log: log}
	mux := http.NewServeMux()
	s.Register(mux)
	srv := httptest.NewServer(Middleware(mux, log, nil))
	t.Cleanup(srv.Close)
	return srv, &logs
}

func do(t *testing.T, method, url string) (*http.Response, string) {
	t.Helper()
	req, _ := http.NewRequest(method, url, nil)
	c := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

func TestManifestRoutes(t *testing.T) {
	srv, logs := newTestServer(t, "")
	cfg := Config{Debrid: DebridTorBox, DebridKey: "SECRETKEY123"}.Encode()

	for _, path := range []string{"/manifest.json", "/" + cfg + "/manifest.json"} {
		resp, body := do(t, "GET", srv.URL+path)
		if resp.StatusCode != 200 || resp.Header.Get("Access-Control-Allow-Origin") != "*" {
			t.Fatalf("%s: %d cors=%q", path, resp.StatusCode, resp.Header.Get("Access-Control-Allow-Origin"))
		}
		var m Manifest
		if err := json.Unmarshal([]byte(body), &m); err != nil {
			t.Fatal(err)
		}
		if m.Version != "1.2.3" || m.IDPrefixes[0] != "tt" || m.IDPrefixes[1] != "kitsu" || m.BehaviorHints["configurable"] != true ||
			m.BehaviorHints["configurationRequired"] != false || m.Resources[0] != "stream" {
			t.Errorf("%s: manifest %+v", path, m)
		}
	}
	if resp, _ := do(t, "GET", srv.URL+"/garbage!/manifest.json"); resp.StatusCode != 400 {
		t.Errorf("bad config: %d", resp.StatusCode)
	}
	if resp, _ := do(t, "OPTIONS", srv.URL+"/"+cfg+"/manifest.json"); resp.StatusCode != 204 || resp.Header.Get("Access-Control-Allow-Methods") == "" {
		t.Errorf("preflight: %d", resp.StatusCode)
	}
	if resp, _ := do(t, "GET", srv.URL+"/"); resp.StatusCode != 302 || resp.Header.Get("Location") != "/configure" {
		t.Errorf("root: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	if strings.Contains(logs.String(), cfg) || strings.Contains(logs.String(), "SECRETKEY123") {
		t.Errorf("config leaked into access log:\n%s", logs.String())
	}
	if !strings.Contains(logs.String(), `"path":"/{cfg}/manifest.json"`) {
		t.Errorf("redacted path missing from log:\n%s", logs.String())
	}
}

func TestPassword(t *testing.T) {
	srv, _ := newTestServer(t, "hunter2")
	_, body := do(t, "GET", srv.URL+"/manifest.json")
	if !strings.Contains(body, `"configurationRequired":true`) {
		t.Errorf("bare manifest should require configuration: %s", body)
	}
	for pw, want := range map[string]int{"": 401, "wrong": 401, "hunter2": 200} {
		resp, _ := do(t, "GET", srv.URL+"/"+Config{Password: pw}.Encode()+"/manifest.json")
		if resp.StatusCode != want {
			t.Errorf("password %q: %d, want %d", pw, resp.StatusCode, want)
		}
	}
}

func TestConfigurePage(t *testing.T) {
	srv, _ := newTestServer(t, "hunter2")
	cfg := Config{Debrid: DebridTorBox, DebridKey: "MYKEY", Langs: []string{"fr"}, Password: "hunter2"}.Encode()
	for _, path := range []string{"/configure", "/" + cfg + "/configure"} {
		resp, body := do(t, "GET", srv.URL+path)
		if resp.StatusCode != 200 || !strings.Contains(resp.Header.Get("Content-Type"), "text/html") {
			t.Fatalf("%s: %d", path, resp.StatusCode)
		}
		if !strings.Contains(body, `"https://tordex.example"`) || !strings.Contains(body, `id="p"`) {
			t.Errorf("%s: base URL or password field missing", path)
		}
		if strings.Contains(body, "hunter2") {
			t.Errorf("%s: password echoed into page", path)
		}
	}
	_, body := do(t, "GET", srv.URL+"/"+cfg+"/configure")
	if !strings.Contains(body, `"k":"MYKEY"`) || !strings.Contains(body, `"l":["fr"]`) {
		t.Errorf("prefill missing")
	}
}

func TestRedactPath(t *testing.T) {
	for in, want := range map[string]string{
		"/":                                   "/",
		"/manifest.json":                      "/manifest.json",
		"/configure":                          "/configure",
		"/healthz":                            "/healthz",
		"/eyJkIjoidCJ9/manifest.json":         "/{cfg}/manifest.json",
		"/eyJkIjoidCJ9/stream/movie/tt1.json": "/{cfg}/stream/movie/tt1.json",
		"/eyJkIjoidCJ9":                       "/{cfg}",
	} {
		if got := RedactPath(in); got != want {
			t.Errorf("RedactPath(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSemver(t *testing.T) {
	for in, want := range map[string]string{"dev": "0.0.0", "v1.2.3": "1.2.3", "1.2.3-rc1": "1.2.3", "v0.1.0-4-gabc": "0.1.0"} {
		if got := semver(in); got != want {
			t.Errorf("semver(%q) = %q", in, got)
		}
	}
}

func TestOffcloudConfig(t *testing.T) {
	c := Config{Debrid: DebridOffcloud, DebridKey: "k"}
	c.Normalize()
	if err := c.Validate(); err != nil || !c.UsesDebrid() || providerCode[c.Debrid] != "OC" || !probesCache[c.Debrid] {
		t.Errorf("offcloud config: %v", err)
	}
	if err := (&Config{Debrid: DebridOffcloud}).Validate(); err == nil {
		t.Error("offcloud without key accepted")
	}
}
