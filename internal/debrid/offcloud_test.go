package debrid

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/tordex/tordex/internal/store"
)

func TestOffcloudCheckCached(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/cache" || r.URL.Query().Get("key") != "OC_KEY" || r.Header.Get("Authorization") != "" {
			t.Errorf("request = %s %s key=%q auth=%q", r.Method, r.URL.Path, r.URL.Query().Get("key"), r.Header.Get("Authorization"))
		}
		_ = r.ParseForm()
		hs := r.PostForm["hashes[]"]
		if len(hs) > offcloudCacheBatch {
			t.Errorf("batch = %d", len(hs))
		}
		calls.Add(1)
		// The first hash is cached (answered upper-case).
		cached := []string{}
		for _, h := range hs {
			if h == testHash(t, 0).String() {
				cached = append(cached, strings.ToUpper(h))
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"cachedItems": cached})
	}))
	defer srv.Close()
	c, _ := New(Offcloud, "OC_KEY", testOptions(srv.URL+"/api"))
	hashes := make([]store.InfoHash, 101)
	for i := range hashes {
		hashes[i] = testHash(t, i)
	}
	got, err := c.CheckCached(context.Background(), append(hashes, hashes[0])) // duplicate
	if err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 2 || got[hashes[0]] != CacheHit || got[hashes[1]] != CacheMiss || got[hashes[100]] != CacheMiss {
		t.Errorf("calls %d, states %v %v %v", calls.Load(), got[hashes[0]], got[hashes[1]], got[hashes[100]])
	}
}

func TestOffcloudCheckCachedErrorsStayUnknown(t *testing.T) {
	for _, body := range []string{`{"error":"bad key OC_KEY"}`, `{"not_available":"premium"}`, `{"something":"else"}`} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, body) }))
		c, _ := New(Offcloud, "OC_KEY", testOptions(srv.URL+"/api"))
		h := testHash(t, 1)
		got, err := c.CheckCached(context.Background(), []store.InfoHash{h})
		if err == nil || got[h] != CacheUnknown {
			t.Errorf("%s: state %v err %v", body, got[h], err)
		}
		if err != nil && strings.Contains(err.Error(), "OC_KEY") {
			t.Errorf("key leaked: %v", err)
		}
		srv.Close()
	}
}

// fakeOffcloud serves add → status (downloading, then downloaded) → explore.
func fakeOffcloud(t *testing.T, explore func(w http.ResponseWriter), single string) *httptest.Server {
	var polls atomic.Int32
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("key") != "OC_KEY" {
			t.Errorf("missing key on %s", r.URL.Path)
		}
		_ = r.ParseForm()
		switch {
		case r.URL.Path == "/api/cloud":
			if !strings.HasPrefix(r.PostForm.Get("url"), "magnet:?xt=urn:btih:") {
				t.Errorf("add url = %q", r.PostForm.Get("url"))
			}
			fmt.Fprintf(w, `{"requestId":"req1","status":"created","url":%q}`, single)
		case r.URL.Path == "/api/cloud/status":
			status := "downloading"
			if polls.Add(1) > 1 {
				status = "downloaded"
			}
			fmt.Fprintf(w, `{"status":{"requestId":"req1","status":%q,"url":%q,"isDirectory":%v}}`, status, single, single == "")
		case r.URL.Path == "/api/cloud/explore/req1":
			explore(w)
		default:
			http.NotFound(w, r)
		}
	}))
}

func TestOffcloudResolveMultiFile(t *testing.T) {
	srv := fakeOffcloud(t, func(w http.ResponseWriter) {
		_ = json.NewEncoder(w).Encode([]string{
			"https://s1.offcloud.com/cloud/download/req1/Pack/Sample/sample.mkv",
			"https://s1.offcloud.com/cloud/download/req1/Pack/Show.S01E02.mkv",
			"https://s1.offcloud.com/cloud/download/req1/Pack/Show%20S01E03.mkv",
		})
	}, "")
	defer srv.Close()
	c, _ := New(Offcloud, "OC_KEY", testOptions(srv.URL+"/api"))
	link, err := c.Resolve(context.Background(), ResolveRequest{InfoHash: testHash(t, 2), FileIdx: 3,
		FilePath: "Pack/Show S01E03.mkv", FileSize: 1 << 30})
	if err != nil {
		t.Fatal(err)
	}
	if link != "https://s1.offcloud.com/cloud/download/req1/Pack/Show%20S01E03.mkv" {
		t.Errorf("link = %s", link)
	}
}

func TestOffcloudResolveSingleFile(t *testing.T) {
	srv := fakeOffcloud(t, func(w http.ResponseWriter) {
		fmt.Fprint(w, `{"error":"Bad archive"}`) // single-file requests can't be explored
	}, "https://s2.offcloud.com/cloud/download/req1/Movie.2020.mkv")
	defer srv.Close()
	c, _ := New(Offcloud, "OC_KEY", testOptions(srv.URL+"/api"))
	link, err := c.Resolve(context.Background(), ResolveRequest{InfoHash: testHash(t, 3), FileIdx: -1})
	if err != nil || link != "https://s2.offcloud.com/cloud/download/req1/Movie.2020.mkv" {
		t.Errorf("link = %q, err %v", link, err)
	}
}

func TestOffcloudResolveErrorsAndKeyInLink(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/cloud":
			fmt.Fprint(w, `{"requestId":"req1","status":"error"}`)
		}
	}))
	defer srv.Close()
	c, _ := New(Offcloud, "OC_KEY", testOptions(srv.URL+"/api"))
	if _, err := c.Resolve(context.Background(), ResolveRequest{InfoHash: testHash(t, 4), FileIdx: -1}); err == nil || !strings.Contains(err.Error(), "status error") {
		t.Errorf("error status: %v", err)
	}
	// A link that reflects the key is refused.
	leaky := fakeOffcloud(t, func(w http.ResponseWriter) { fmt.Fprint(w, `{"error":"x"}`) }, "https://s.offcloud.com/f.mkv?key=OC_KEY")
	defer leaky.Close()
	c2, _ := New(Offcloud, "OC_KEY", testOptions(leaky.URL+"/api"))
	if _, err := c2.Resolve(context.Background(), ResolveRequest{InfoHash: testHash(t, 5), FileIdx: -1}); err == nil {
		t.Error("key-bearing link accepted")
	}
}
