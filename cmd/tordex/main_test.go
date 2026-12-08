package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestHealthURL(t *testing.T) {
	tests := []struct {
		addr, want string
		wantErr    bool
	}{
		{"", "http://127.0.0.1:7000/healthz", false},
		{":7000", "http://127.0.0.1:7000/healthz", false},
		{"0.0.0.0:8080", "http://127.0.0.1:8080/healthz", false},
		{"[::]:9000", "http://127.0.0.1:9000/healthz", false},
		{"10.0.0.5:7000", "http://10.0.0.5:7000/healthz", false},
		{"7000", "", true},
	}
	for _, tt := range tests {
		got, err := healthURL(tt.addr)
		if (err != nil) != tt.wantErr {
			t.Errorf("healthURL(%q) err = %v, wantErr %v", tt.addr, err, tt.wantErr)
			continue
		}
		if got != tt.want {
			t.Errorf("healthURL(%q) = %q, want %q", tt.addr, got, tt.want)
		}
	}
}

func TestHealthcheckCommand(t *testing.T) {
	ok := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" {
			http.NotFound(w, r)
		}
	}))
	defer ok.Close()
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer bad.Close()

	for name, tc := range map[string]struct {
		addr string
		want int
	}{
		"healthy":   {strings.TrimPrefix(ok.URL, "http://"), 0},
		"unhealthy": {strings.TrimPrefix(bad.URL, "http://"), 1},
		"no server": {"127.0.0.1:1", 1},
	} {
		t.Run(name, func(t *testing.T) {
			getenv := func(k string) string {
				if k == "TORDEX_HTTP_ADDR" {
					return tc.addr
				}
				return ""
			}
			var out, errOut bytes.Buffer
			if got := run([]string{"healthcheck"}, getenv, &out, &errOut); got != tc.want {
				t.Errorf("exit = %d, want %d (stderr %q)", got, tc.want, errOut.String())
			}
		})
	}
}

func TestRunCommands(t *testing.T) {
	noenv := func(string) string { return "" }
	tests := []struct {
		args       []string
		wantCode   int
		wantStdout string
		wantStderr string
	}{
		{[]string{"version"}, 0, "dev", ""},
		{[]string{"help"}, 0, "Usage: tordex", ""},
		{[]string{"migrate"}, 1, "", "TORDEX_DATABASE_URL is required"},
		{[]string{"reparse"}, 1, "", "TORDEX_DATABASE_URL is required"},
		{[]string{"reparse", "-bogus"}, 2, "", "flag provided but not defined"},
		{[]string{"bogus"}, 2, "", `unknown command "bogus"`},
		{[]string{"serve"}, 1, "", "TORDEX_PUBLIC_URL is required"},
	}
	for _, tt := range tests {
		t.Run(strings.Join(tt.args, " "), func(t *testing.T) {
			var out, errOut bytes.Buffer
			code := run(tt.args, noenv, &out, &errOut)
			if code != tt.wantCode {
				t.Errorf("exit = %d, want %d", code, tt.wantCode)
			}
			if !strings.Contains(out.String(), tt.wantStdout) {
				t.Errorf("stdout %q missing %q", out.String(), tt.wantStdout)
			}
			if !strings.Contains(errOut.String(), tt.wantStderr) {
				t.Errorf("stderr %q missing %q", errOut.String(), tt.wantStderr)
			}
		})
	}
}
