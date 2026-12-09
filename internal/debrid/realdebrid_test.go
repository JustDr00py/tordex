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

func TestRealDebridResolveSelectsRemoteIDAndMatchingLink(t *testing.T) {
	var infoCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer RD_KEY" {
			t.Errorf("authorization = %q", r.Header.Get("Authorization"))
		}
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/rest/1.0/torrents/addMagnet":
			if err := r.ParseForm(); err != nil {
				t.Fatal(err)
			}
			if got := r.Form.Get("magnet"); got != "magnet:?xt=urn:btih:"+testHash(t, 7).String() {
				t.Errorf("magnet = %q", got)
			}
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{"id":"rd1","uri":"/torrents/rd1"}`)
		case r.Method == http.MethodGet && r.URL.Path == "/rest/1.0/torrents/info/rd1":
			if infoCalls.Add(1) == 1 {
				fmt.Fprint(w, `{"id":"rd1","status":"waiting_files_selection","files":[{"id":81,"path":"/Show/Season/Episode1.mkv","bytes":100,"selected":0},{"id":42,"path":"/Show/Season/Episode2.mkv","bytes":200,"selected":0}],"links":[]}`)
				return
			}
			fmt.Fprint(w, `{"id":"rd1","status":"downloaded","files":[{"id":81,"path":"/Show/Season/Episode1.mkv","bytes":100,"selected":1},{"id":42,"path":"/Show/Season/Episode2.mkv","bytes":200,"selected":1}],"links":["https://rd.test/other","https://rd.test/target"]}`)
		case r.Method == http.MethodPost && r.URL.Path == "/rest/1.0/torrents/selectFiles/rd1":
			if err := r.ParseForm(); err != nil {
				t.Fatal(err)
			}
			if got := r.Form.Get("files"); got != "42" {
				t.Errorf("selected files = %q", got)
			}
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodPost && r.URL.Path == "/rest/1.0/unrestrict/link":
			if err := r.ParseForm(); err != nil {
				t.Fatal(err)
			}
			if got := r.Form.Get("link"); got != "https://rd.test/target" {
				t.Errorf("unrestrict link = %q", got)
			}
			fmt.Fprint(w, `{"download":"https://cdn.example/movie.mkv"}`)
		default:
			http.Error(w, "unexpected "+r.Method+" "+r.URL.Path, http.StatusNotFound)
		}
	}))
	defer srv.Close()
	client, err := New(RealDebrid, "RD_KEY", testOptions(srv.URL+"/rest/1.0"))
	if err != nil {
		t.Fatal(err)
	}
	got, err := client.Resolve(context.Background(), ResolveRequest{
		InfoHash: testHash(t, 7), FileIdx: 99, FilePath: "Show/Season/Episode2.mkv", FileSize: 200,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got != "https://cdn.example/movie.mkv" {
		t.Errorf("download = %q", got)
	}
	if infoCalls.Load() < 2 {
		t.Errorf("info calls = %d", infoCalls.Load())
	}
}

func TestRealDebridResolveWaitsForMetadata(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rest/1.0/torrents/addMagnet":
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{"id":"rd2"}`)
		case "/rest/1.0/torrents/info/rd2":
			if calls.Add(1) == 1 {
				fmt.Fprint(w, `{"status":"magnet_conversion","files":[],"links":[]}`)
				return
			}
			fmt.Fprint(w, `{"status":"downloaded","files":[{"id":9,"path":"/movie.mkv","bytes":100,"selected":true}],"links":["https://rd.test/movie"]}`)
		case "/rest/1.0/unrestrict/link":
			fmt.Fprint(w, `{"download":"https://cdn.example/ready.mkv"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	client, _ := New(RealDebrid, "key", testOptions(srv.URL+"/rest/1.0"))
	got, err := client.Resolve(context.Background(), ResolveRequest{InfoHash: testHash(t, 8), FileIdx: 0})
	if err != nil || got != "https://cdn.example/ready.mkv" {
		t.Fatalf("Resolve = %q, %v", got, err)
	}
}

func TestRealDebridResolveTerminalStatus(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rest/1.0/torrents/addMagnet":
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{"id":"dead"}`)
		case "/rest/1.0/torrents/info/dead":
			fmt.Fprint(w, `{"status":"dead","files":[]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	client, _ := New(RealDebrid, "key", testOptions(srv.URL+"/rest/1.0"))
	_, err := client.Resolve(context.Background(), ResolveRequest{InfoHash: testHash(t, 9), FileIdx: 0})
	if err == nil || !strings.Contains(err.Error(), "dead") {
		t.Fatalf("terminal error = %v", err)
	}
}
