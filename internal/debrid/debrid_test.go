package debrid

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tordex/tordex/internal/store"
)

func testHash(t *testing.T, n int) store.InfoHash {
	t.Helper()
	h, err := store.ParseInfoHash(fmt.Sprintf("%040x", n))
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func testOptions(baseURL string) Options {
	return Options{
		BaseURL:        baseURL,
		HTTP:           &http.Client{},
		RequestTimeout: time.Second,
		ResolveTimeout: time.Second,
		PollInterval:   time.Millisecond,
	}
}

func TestNewValidation(t *testing.T) {
	for _, provider := range []Provider{RealDebrid, TorBox, AllDebrid} {
		client, err := New(provider, "key", Options{BaseURL: "https://example.test"})
		if err != nil || client == nil {
			t.Errorf("New(%q) = %v, %v", provider, client, err)
		}
	}
	for _, test := range []struct {
		provider Provider
		key      string
	}{
		{provider: "unknown", key: "key"},
		{provider: RealDebrid},
	} {
		if _, err := New(test.provider, test.key, Options{}); err == nil {
			t.Errorf("New(%q, %q) accepted invalid input", test.provider, test.key)
		}
	}
}

func TestUnsupportedCacheChecksAreUnknown(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		http.Error(w, "unexpected call", http.StatusInternalServerError)
	}))
	defer srv.Close()
	hashes := []store.InfoHash{testHash(t, 1), testHash(t, 2), testHash(t, 1)}
	for _, provider := range []Provider{RealDebrid, AllDebrid} {
		client, err := New(provider, "key", testOptions(srv.URL))
		if err != nil {
			t.Fatal(err)
		}
		got, err := client.CheckCached(context.Background(), hashes)
		if err != nil {
			t.Fatalf("%s CheckCached: %v", provider, err)
		}
		if len(got) != 2 || got[hashes[0]] != CacheUnknown || got[hashes[1]] != CacheUnknown {
			t.Errorf("%s cache states = %v", provider, got)
		}
	}
	if calls.Load() != 0 {
		t.Errorf("unsupported probes made %d requests", calls.Load())
	}
}

func TestSelectFile(t *testing.T) {
	files := []remoteFile{
		{ID: "81", Path: "/Show/Season/Episode1.mkv", Size: 100},
		{ID: "42", Path: "/Show/Season/Episode2.mkv", Size: 200},
		{ID: "99", Path: "/Other/Episode2.mkv", Size: 200},
	}
	tests := []struct {
		name    string
		req     ResolveRequest
		wantID  string
		wantErr bool
	}{
		{name: "path and size", req: ResolveRequest{FileIdx: 99, FilePath: "Show/Season/Episode2.mkv", FileSize: 200}, wantID: "42"},
		{name: "multi-file positional is unsafe", req: ResolveRequest{FileIdx: 1}, wantErr: true},
		{name: "missing path never falls back", req: ResolveRequest{FileIdx: 0, FilePath: "missing.mkv"}, wantErr: true},
		{name: "ambiguous basename", req: ResolveRequest{FilePath: "Episode2.mkv", FileSize: 200}, wantErr: true},
		{name: "unspecified multiple: largest video", req: ResolveRequest{FileIdx: -1}, wantID: "42"},
		{name: "out of range", req: ResolveRequest{FileIdx: 3}, wantErr: true},
		{name: "below range", req: ResolveRequest{FileIdx: -2}, wantErr: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := selectFile(files, test.req)
			if (err != nil) != test.wantErr {
				t.Fatalf("error = %v, wantErr %v", err, test.wantErr)
			}
			if err == nil && got.ID != test.wantID {
				t.Errorf("selected ID = %q, want %q", got.ID, test.wantID)
			}
		})
	}
	// Unspecified file without sizes: only a lone video file is certain.
	noSizes := []remoteFile{{ID: "n", Path: "M/info.nfo"}, {ID: "v", Path: "M/movie.mkv"}}
	if got, err := selectFile(noSizes, ResolveRequest{FileIdx: -1}); err != nil || got.ID != "v" {
		t.Errorf("lone video = %+v, %v", got, err)
	}
	twoVideos := []remoteFile{{ID: "a", Path: "M/sample.mkv"}, {ID: "b", Path: "M/movie.mkv"}}
	if _, err := selectFile(twoVideos, ResolveRequest{FileIdx: -1}); err == nil {
		t.Error("two videos without sizes picked one")
	}
	withSample := []remoteFile{{ID: "s", Path: "M/Sample/sample.mkv", Size: 50}, {ID: "m", Path: "M/movie.mkv", Size: 5000}, {ID: "x", Path: "M/extras.zip", Size: 9000}}
	if got, err := selectFile(withSample, ResolveRequest{FileIdx: -1}); err != nil || got.ID != "m" {
		t.Errorf("largest video = %+v, %v", got, err)
	}
	got, err := selectFile(files[:1], ResolveRequest{FileIdx: -1})
	if err != nil || got.ID != "81" {
		t.Errorf("single unspecified file = %+v, %v", got, err)
	}
}

func TestPollCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	called := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- poll(ctx, time.Hour, func(context.Context) (bool, error) {
			close(called)
			return false, nil
		})
	}()
	<-called
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("poll error = %v", err)
	}
}

func TestRedactError(t *testing.T) {
	key := "s3cr/et?&"
	cause := errors.New("GET https://example.test/?token=" + url.QueryEscape(key) + " and " + key)
	got := redactError(cause, key)
	if strings.Contains(got.Error(), key) || strings.Contains(got.Error(), url.QueryEscape(key)) || !strings.Contains(got.Error(), "REDACTED") {
		t.Fatalf("redacted error = %q", got)
	}
	if !errors.Is(got, cause) {
		t.Fatal("redaction discarded the error cause")
	}
}

func TestValidDownloadURL(t *testing.T) {
	const raw = "https://cdn.example/file"
	if got, err := validDownloadURL(raw); err != nil || got != raw {
		t.Errorf("validDownloadURL(%q) = %q, %v", raw, got, err)
	}
	for _, raw := range []string{"", "http://cdn.example/file", "file:///tmp/a", "/relative", "javascript:alert(1)", "https://", "https://user@cdn.example/file"} {
		if _, err := validDownloadURL(raw); err == nil {
			t.Errorf("validDownloadURL(%q) succeeded", raw)
		}
	}
	for _, raw := range []string{"https://cdn.example/file?token=secret", "https://cdn.example/secret/file"} {
		if _, err := validDownloadURL(raw, "secret"); err == nil {
			t.Errorf("validDownloadURL(%q) reflected a key", raw)
		}
	}
}
