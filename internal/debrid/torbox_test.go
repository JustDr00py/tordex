package debrid

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/tordex/tordex/internal/store"
)

func TestTorBoxCheckCachedBatchesAndNormalizesHashes(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/api/torrents/checkcached" || r.Header.Get("Authorization") != "Bearer TB_KEY" {
			t.Errorf("request = %s %s, auth %q", r.Method, r.URL.Path, r.Header.Get("Authorization"))
		}
		if r.URL.Query().Get("format") != "object" {
			t.Errorf("format = %q", r.URL.Query().Get("format"))
		}
		hashes := strings.Split(r.URL.Query().Get("hash"), ",")
		if len(hashes) > 100 {
			t.Errorf("batch size = %d", len(hashes))
		}
		if calls.Add(1) == 1 {
			fmt.Fprintf(w, `{"success":true,"data":{%q:{"name":"cached"}}}`, strings.ToUpper(testHash(t, 0).String()))
			return
		}
		fmt.Fprint(w, `{"success":true,"data":{}}`)
	}))
	defer srv.Close()
	client, _ := New(TorBox, "TB_KEY", testOptions(srv.URL+"/v1/api"))
	hashes := make([]store.InfoHash, 101)
	for i := range hashes {
		hashes[i] = testHash(t, i)
	}
	got, err := client.CheckCached(context.Background(), hashes)
	if err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 2 || len(got) != 101 {
		t.Fatalf("calls = %d, states = %d", calls.Load(), len(got))
	}
	if got[hashes[0]] != CacheHit {
		t.Errorf("first state = %v", got[hashes[0]])
	}
	for _, h := range hashes[1:] {
		if got[h] != CacheMiss {
			t.Fatalf("miss state for %s = %v", h, got[h])
		}
	}
}

func TestTorBoxCheckCachedUnknownOnInvalidAnswers(t *testing.T) {
	responses := []string{
		`{"success":true,"data":null}`,
		`{"success":false,"error":"BAD_KEY","detail":"bad key"}`,
		`{"success":true,"data":[]}`,
		`not json`,
	}
	for _, response := range responses {
		t.Run(strconv.Itoa(len(response)), func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprint(w, response)
			}))
			defer srv.Close()
			client, _ := New(TorBox, "key", testOptions(srv.URL+"/v1/api"))
			h := testHash(t, 1)
			got, err := client.CheckCached(context.Background(), []store.InfoHash{h})
			if err == nil || got[h] != CacheUnknown {
				t.Errorf("states = %v, error = %v", got, err)
			}
		})
	}
}

func TestTorBoxResolveUsesServerSideDownloadExchange(t *testing.T) {
	var listCalls atomic.Int32
	const key = "TB_SECRET"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/api/torrents/createtorrent":
			if r.Method != http.MethodPost || r.Header.Get("Authorization") != "Bearer "+key {
				t.Errorf("create method/auth = %s %q", r.Method, r.Header.Get("Authorization"))
			}
			if err := r.ParseMultipartForm(1 << 20); err != nil {
				t.Fatal(err)
			}
			if got := r.FormValue("magnet"); got != "magnet:?xt=urn:btih:"+testHash(t, 5).String() {
				t.Errorf("magnet = %q", got)
			}
			fmt.Fprint(w, `{"success":true,"data":{"torrent_id":91}}`)
		case "/v1/api/torrents/mylist":
			if r.URL.Query().Get("id") != "91" || r.URL.Query().Get("bypass_cache") != "true" {
				t.Errorf("list query = %s", r.URL.RawQuery)
			}
			call := listCalls.Add(1)
			if call == 1 {
				fmt.Fprint(w, `{"success":true,"data":{"id":91,"download_state":"checking","download_finished":false,"download_present":false,"files":null}}`)
				return
			}
			if call == 2 {
				fmt.Fprint(w, `{"success":true,"data":{"id":91,"download_state":"completed","download_finished":false,"download_present":true,"files":[{"id":500,"name":"episode.mkv","path":"Show/Season/episode.mkv","size":300}]}}`)
				return
			}
			fmt.Fprint(w, `{"success":true,"data":{"id":91,"download_state":"uploading","download_finished":true,"download_present":true,"files":[{"id":500,"name":"episode.mkv","path":"Show/Season/episode.mkv","size":300}]}}`)
		case "/v1/api/torrents/requestdl":
			q := r.URL.Query()
			if q.Get("token") != key || q.Get("torrent_id") != "91" || q.Get("file_id") != "500" || q.Get("redirect") != "" {
				t.Errorf("download query = %s", r.URL.RawQuery)
			}
			fmt.Fprint(w, `{"success":true,"data":"https://cdn.example/episode.mkv"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	client, _ := New(TorBox, key, testOptions(srv.URL+"/v1/api"))
	got, err := client.Resolve(context.Background(), ResolveRequest{
		InfoHash: testHash(t, 5), FileIdx: 7, FilePath: "Show/Season/episode.mkv", FileSize: 300,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got != "https://cdn.example/episode.mkv" || strings.Contains(got, key) {
		t.Errorf("download = %q", got)
	}
	if listCalls.Load() != 3 {
		t.Errorf("list calls = %d; Resolve did not wait for the finished file", listCalls.Load())
	}
}

func TestTorBoxHTTPErrorRedactsKey(t *testing.T) {
	const key = "secret/key"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		fmt.Fprintf(w, `{"success":false,"detail":%q}`, "bad "+key)
	}))
	defer srv.Close()
	client, _ := New(TorBox, key, testOptions(srv.URL+"/v1/api"))
	_, err := client.CheckCached(context.Background(), []store.InfoHash{testHash(t, 1)})
	if err == nil || strings.Contains(err.Error(), key) || strings.Contains(err.Error(), "REDACTED") == false {
		t.Fatalf("error = %v", err)
	}
	var apiErr *APIError
	if !errorsAs(err, &apiErr) || apiErr.Status != http.StatusUnauthorized {
		t.Errorf("typed API error = %#v", err)
	}
}

func errorsAs(err error, target any) bool {
	return errors.As(err, target)
}
