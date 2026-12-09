//go:build integration

package dmm

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"testing"

	"github.com/tordex/tordex/internal/store"
	"github.com/tordex/tordex/internal/store/storetest"
)

const (
	pageA  = "00000000-0000-4000-8000-00000000000a.html"
	pageB  = "00000000-0000-4000-8000-00000000000b.html" // stored beside the page
	pageC  = "00000000-0000-4000-8000-00000000000c.html" // broken
	listID = "11111111-1111-4111-8111-111111111111"
)

type fakeGitHub struct {
	shaA    atomic.Value
	down    atomic.Bool
	fetches atomic.Int32
	inline  string
	stored  string
}

func (f *fakeGitHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if f.down.Load() && r.URL.Path != "/tree" {
		http.Error(w, "rate limited", 429)
		return
	}
	page := func(frag string) string {
		return `<!doctype html><html><body><iframe src="https://debridmediamanager.com/hashlist#` + frag + `"></iframe></body></html>`
	}
	f.fetches.Add(1)
	switch r.URL.Path {
	case "/tree":
		fmt.Fprintf(w, `{"tree":[
			{"path":"README.md","type":"blob","sha":"r"},
			{"path":"lists","type":"tree","sha":"t"},
			{"path":%q,"type":"blob","sha":%q},
			{"path":%q,"type":"blob","sha":"b1"},
			{"path":%q,"type":"blob","sha":"c1"}],"truncated":false}`, pageA, f.shaA.Load(), pageB, pageC)
	case "/raw/" + pageA:
		fmt.Fprint(w, page(f.inline))
	case "/raw/" + pageB:
		fmt.Fprint(w, page("id="+listID))
	case "/raw/lists/" + listID + ".txt":
		fmt.Fprint(w, f.stored) // bare lz-string text
	case "/raw/" + pageC:
		fmt.Fprint(w, page("NotLzString"))
	default:
		http.NotFound(w, r)
	}
}

func TestImport(t *testing.T) {
	ctx := context.Background()
	st := storetest.New(t)
	read := func(n string) string { b, _ := os.ReadFile("testdata/" + n); return string(b) }
	f := &fakeGitHub{inline: read("object.fragment.txt"), stored: read("sample.fragment.txt")}
	f.shaA.Store("a1")
	srv := httptest.NewServer(f)
	defer srv.Close()
	im := New(st, "test", slog.New(slog.DiscardHandler))
	im.TreeURL, im.RawURL, im.MinInterval = srv.URL+"/tree", srv.URL+"/raw", 0

	sample, _ := decodeList(f.stored)
	stats, err := im.Run(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	want := Stats{Lists: 3, Torrents: 3 + len(sample), New: 3 + len(sample), Bad: 1}
	if stats != want {
		t.Errorf("first run = %+v, want %+v", stats, want)
	}
	h, _ := store.ParseInfoHash("c517e6369ddb5f8d098b7537b85ea3a047566900")
	tor, err := st.GetTorrent(ctx, h)
	if err != nil || tor.Name != "Project.Hail.Mary.2026.1080p.BluRay.Remux.MULTi.TrueHD.Atmos.H264-BTM" ||
		tor.Size != 43151545408 || len(tor.Sources) != 1 || tor.Sources[0] != "dmm" {
		t.Errorf("stored torrent = %+v, %v", tor, err)
	}
	var bad int
	_ = st.Pool.QueryRow(ctx, `SELECT torrents FROM dmm_lists WHERE name = $1`, pageC).Scan(&bad)
	if bad != -1 {
		t.Errorf("broken list recorded as %d", bad)
	}

	// Nothing changed: only the tree is fetched.
	f.fetches.Store(0)
	if stats, _ := im.Run(ctx, 0); stats.Lists != 0 || f.fetches.Load() != 1 {
		t.Errorf("unchanged run: %+v, %d fetches", stats, f.fetches.Load())
	}

	// A changed page is imported again; its torrents already exist.
	f.shaA.Store("a2")
	if stats, _ := im.Run(ctx, 0); stats.Lists != 1 || stats.New != 0 || stats.Torrents != 3 {
		t.Errorf("changed page: %+v", stats)
	}

	// A failed download skips the list without marking it; the run goes on
	// (fewer than maxConsecutiveFailures in a row).
	f.shaA.Store("a3")
	f.down.Store(true)
	if stats, err := im.Run(ctx, 0); err != nil || stats.Failed != 1 || stats.Lists != 0 {
		t.Errorf("failing run: %+v, %v", stats, err)
	}
	f.down.Store(false)
	if stats, _ := im.Run(ctx, 1); stats.Lists != 1 {
		t.Errorf("retry: %+v", stats)
	}
	var healthy bool
	_ = st.Pool.QueryRow(ctx, `SELECT healthy FROM source_state WHERE source = 'dmm'`).Scan(&healthy)
	if !healthy {
		t.Error("dmm not healthy after a good run")
	}
}

func TestUpsertTorrentsBatchMergesSources(t *testing.T) {
	ctx := context.Background()
	st := storetest.New(t)
	h, _ := store.ParseInfoHash("620898e43b7b01aa9956a0ca0986c922d3b9b67e")
	if _, err := st.UpsertTorrent(ctx, store.Torrent{InfoHash: h, Name: "F1", Sources: []string{"torznab:prowlarr/x"}}); err != nil {
		t.Fatal(err)
	}
	n, err := st.UpsertTorrentsBatch(ctx, []store.Torrent{{InfoHash: h, Name: "F1 again", Size: 5}, {InfoHash: h, Name: "dup"}}, Source)
	if err != nil || n != 0 {
		t.Fatalf("created %d, %v", n, err)
	}
	tor, _ := st.GetTorrent(ctx, h)
	if tor.Name != "F1" || tor.Size != 5 || len(tor.Sources) != 2 {
		t.Errorf("merged = %+v", tor)
	}
}
