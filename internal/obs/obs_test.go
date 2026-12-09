package obs

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type fakePinger struct{ err error }

func (f fakePinger) Ping(context.Context) error { return f.err }

func newServer(t *testing.T, db Pinger, logs io.Writer) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	Register(mux, NewRegistry("1.2.3"), db, "1.2.3", NewLogger(logs, slog.LevelDebug))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func get(t *testing.T, url string) (int, string) {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body)
}

func TestEndpoints(t *testing.T) {
	var logs bytes.Buffer
	tests := []struct {
		name     string
		db       Pinger
		path     string
		wantCode int
		wantBody string
	}{
		{"healthz ok", fakePinger{}, "/healthz", 200, `"version":"1.2.3"`},
		{"healthz ignores db", fakePinger{errors.New("down")}, "/healthz", 200, `"status":"ok"`},
		{"readyz ok", fakePinger{}, "/readyz", 200, `"status":"ready"`},
		{"readyz db down", fakePinger{errors.New("connection refused")}, "/readyz", 503, `"failed":"database"`},
		{"metrics", fakePinger{}, "/metrics", 200, `tordex_build_info{version="1.2.3"} 1`},
		{"unknown path", fakePinger{}, "/nope", 404, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := newServer(t, tt.db, &logs)
			code, body := get(t, srv.URL+tt.path)
			if code != tt.wantCode {
				t.Errorf("status = %d, want %d (body %q)", code, tt.wantCode, body)
			}
			if !strings.Contains(body, tt.wantBody) {
				t.Errorf("body %q does not contain %q", body, tt.wantBody)
			}
		})
	}
}

func TestReadyzLogsFailureWithoutLeakingToClient(t *testing.T) {
	var logs bytes.Buffer
	srv := newServer(t, fakePinger{errors.New("password authentication failed for user tordex")}, &logs)
	_, body := get(t, srv.URL+"/readyz")
	if strings.Contains(body, "password") {
		t.Errorf("response leaks DB error: %s", body)
	}
	if !strings.Contains(logs.String(), "password authentication failed") {
		t.Errorf("DB error not logged: %s", logs.String())
	}
}

func TestMetricsHiddenThroughProxy(t *testing.T) {
	var logs bytes.Buffer
	srv := newServer(t, fakePinger{}, &logs)
	for _, h := range []string{"Cf-Connecting-Ip", "X-Forwarded-For", "X-Real-Ip", "Forwarded"} {
		req, _ := http.NewRequest(http.MethodGet, srv.URL+"/metrics", nil)
		req.Header.Set(h, "203.0.113.9")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("%s: status %d", h, resp.StatusCode)
		}
	}
}
