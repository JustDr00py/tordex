package debrid

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestAllDebridResolveReadyNestedFile(t *testing.T) {
	var statusCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer AD_KEY" {
			t.Errorf("authorization = %q", r.Header.Get("Authorization"))
		}
		switch r.URL.Path {
		case "/v4/magnet/upload":
			if err := r.ParseForm(); err != nil {
				t.Fatal(err)
			}
			if got := r.Form.Get("magnets[]"); got != "magnet:?xt=urn:btih:"+testHash(t, 3).String() {
				t.Errorf("magnet = %q", got)
			}
			fmt.Fprintf(w, `{"status":"success","data":{"magnets":[{"id":12,"hash":%q,"ready":true}]}}`, testHash(t, 3).String())
		case "/v4.1/magnet/status":
			statusCalls.Add(1)
			http.Error(w, "ready upload must not poll", http.StatusInternalServerError)
		case "/v4/magnet/files":
			if err := r.ParseForm(); err != nil {
				t.Fatal(err)
			}
			if got := r.Form.Get("id[]"); got != "12" {
				t.Errorf("file id = %q", got)
			}
			fmt.Fprint(w, `{"status":"success","data":{"magnets":[{"id":"12","files":[{"n":"Season","e":[{"n":"episode.mkv","s":300,"l":"https://ad.test/restricted"}]}]}]}}`)
		case "/v4/link/unlock":
			if err := r.ParseForm(); err != nil {
				t.Fatal(err)
			}
			if got := r.Form.Get("link"); got != "https://ad.test/restricted" {
				t.Errorf("unlock link = %q", got)
			}
			fmt.Fprint(w, `{"status":"success","data":{"link":"https://cdn.example/ad.mkv"}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	client, _ := New(AllDebrid, "AD_KEY", testOptions(srv.URL+"/v4"))
	got, err := client.Resolve(context.Background(), ResolveRequest{
		InfoHash: testHash(t, 3), FileIdx: 4, FilePath: "Show/Season/episode.mkv", FileSize: 300,
	})
	if err != nil || got != "https://cdn.example/ad.mkv" {
		t.Fatalf("Resolve = %q, %v", got, err)
	}
	if statusCalls.Load() != 0 {
		t.Errorf("status calls = %d", statusCalls.Load())
	}
}

func TestAllDebridResolvePollsStatusAndDelayedLink(t *testing.T) {
	var statusCalls, delayedCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v4/magnet/upload":
			fmt.Fprintf(w, `{"status":"success","data":{"magnets":[{"id":"12","hash":%q,"ready":false}]}}`, testHash(t, 4).String())
		case "/v4.1/magnet/status":
			if err := r.ParseForm(); err != nil {
				t.Fatal(err)
			}
			if r.Form.Get("id") != "12" {
				t.Errorf("status id = %q", r.Form.Get("id"))
			}
			code := 1
			if statusCalls.Add(1) > 1 {
				code = 4
			}
			fmt.Fprintf(w, `{"status":"success","data":{"magnets":{"id":12,"statusCode":%d}}}`, code)
		case "/v4/magnet/files":
			fmt.Fprint(w, `{"status":"success","data":{"magnets":[{"id":12,"files":[{"n":"movie.mkv","s":100,"l":"https://ad.test/movie"}]}]}}`)
		case "/v4/link/unlock":
			fmt.Fprint(w, `{"status":"success","data":{"delayed":99}}`)
		case "/v4/link/delayed":
			if err := r.ParseForm(); err != nil {
				t.Fatal(err)
			}
			if r.Form.Get("id") != "99" {
				t.Errorf("delayed id = %q", r.Form.Get("id"))
			}
			if delayedCalls.Add(1) == 1 {
				fmt.Fprint(w, `{"status":"success","data":{"status":1,"time_left":1}}`)
				return
			}
			fmt.Fprint(w, `{"status":"success","data":{"status":2,"link":"https://cdn.example/delayed.mkv"}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	client, _ := New(AllDebrid, "key", testOptions(srv.URL+"/v4"))
	got, err := client.Resolve(context.Background(), ResolveRequest{InfoHash: testHash(t, 4), FileIdx: 0})
	if err != nil || got != "https://cdn.example/delayed.mkv" {
		t.Fatalf("Resolve = %q, %v", got, err)
	}
	if statusCalls.Load() != 2 || delayedCalls.Load() != 2 {
		t.Errorf("status/delayed calls = %d/%d", statusCalls.Load(), delayedCalls.Load())
	}
}

func TestAllDebridErrors(t *testing.T) {
	t.Run("terminal magnet", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/v4/magnet/upload":
				fmt.Fprint(w, `{"status":"success","data":{"magnets":[{"id":12,"ready":false}]}}`)
			case "/v4.1/magnet/status":
				fmt.Fprint(w, `{"status":"success","data":{"magnets":{"id":12,"statusCode":9,"status":"MAGNET_TOO_MANY_ACTIVE"}}}`)
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()
		client, _ := New(AllDebrid, "key", testOptions(srv.URL+"/v4"))
		_, err := client.Resolve(context.Background(), ResolveRequest{InfoHash: testHash(t, 4), FileIdx: 0})
		if err == nil || !strings.Contains(err.Error(), "MAGNET_TOO_MANY_ACTIVE") {
			t.Fatalf("terminal error = %v", err)
		}
	})
	t.Run("delayed failure", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprint(w, `{"status":"success","data":{"status":3}}`)
		}))
		defer srv.Close()
		client, _ := New(AllDebrid, "key", testOptions(srv.URL+"/v4"))
		if _, err := client.(*allDebrid).waitDelayed(context.Background(), "99"); err == nil {
			t.Fatal("delayed status 3 returned no error")
		}
	})
}
