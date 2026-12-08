package metafetch

import (
	"context"
	"log/slog"
	"net"
	"os"
	"testing"
	"time"

	"github.com/anacrolix/torrent"
	"github.com/anacrolix/torrent/bencode"
	"github.com/anacrolix/torrent/metainfo"

	"github.com/tordex/tordex/internal/store"
)

func multiInfo() metainfo.Info {
	info := metainfo.Info{
		Name:        "Show.S02.1080p.WEB-DL-GRP",
		PieceLength: 1 << 18,
		Files: []metainfo.FileInfo{
			{Path: []string{"Show.S02E01.mkv"}, Length: 300000},
			{Path: []string{".pad", "1"}, Length: 100, ExtendedFileAttrs: metainfo.ExtendedFileAttrs{Attr: "p"}},
			{Path: []string{"Extras", "..", "Show.S02E02.mkv"}, Length: 400000},
			{Path: []string{"a/b", "Sample.mkv"}, Length: 10},
		},
	}
	pieces := (info.TotalLength() + info.PieceLength - 1) / info.PieceLength
	info.Pieces = make([]byte, 20*pieces)
	return info
}

func TestFiles(t *testing.T) {
	info := multiInfo()
	got, err := Files(&info)
	if err != nil {
		t.Fatal(err)
	}
	want := []store.File{
		{Idx: 0, Path: "Show.S02.1080p.WEB-DL-GRP/Show.S02E01.mkv", Size: 300000},
		// idx 1 is a padding file: skipped, but it still counts.
		{Idx: 2, Path: "Show.S02.1080p.WEB-DL-GRP/Extras/_/Show.S02E02.mkv", Size: 400000},
		{Idx: 3, Path: "Show.S02.1080p.WEB-DL-GRP/a_b/Sample.mkv", Size: 10},
	}
	if len(got) != len(want) {
		t.Fatalf("files = %+v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("file %d = %+v, want %+v", i, got[i], want[i])
		}
	}
	single := metainfo.Info{Name: "Movie.2020.mkv", Length: 12345, PieceLength: 1 << 18, Pieces: make([]byte, 20)}
	if got, _ := Files(&single); len(got) != 1 || got[0] != (store.File{Idx: 0, Path: "Movie.2020.mkv", Size: 12345}) {
		t.Errorf("single = %+v", got)
	}
}

// TestFetchFromPeer serves a torrent's metadata from a local client that
// has only the info (no data) and fetches it over BEP 9 on loopback.
func TestFetchFromPeer(t *testing.T) {
	log := slog.New(slog.DiscardHandler)
	info := multiInfo()
	infoBytes, err := bencode.Marshal(info)
	if err != nil {
		t.Fatal(err)
	}
	h := metainfo.HashBytes(infoBytes)

	cfg := torrent.NewDefaultClientConfig()
	cfg.ListenPort = 0
	cfg.NoDHT = true
	cfg.DataDir = t.TempDir()
	cfg.Seed = true
	cfg.DisableWebtorrent = true
	cfg.NoDefaultPortForwarding = true
	cfg.Slogger = log
	seeder, err := torrent.NewClient(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer seeder.Close()
	st, _ := seeder.AddTorrentOpt(torrent.AddTorrentOpts{InfoHash: h, Storage: noStorage{}})
	if err := st.SetInfoBytes(infoBytes); err != nil {
		t.Fatal(err)
	}
	// A peer with the info but no pieces only accepts connections while it
	// wants data itself (real seeders have pieces).
	st.DownloadAll()

	f, err := newFetcher(0, nil, log, true)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	f.Timeout = 10 * time.Second
	port := seeder.LocalPort()
	peer := torrent.PeerInfo{Addr: &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port}, Trusted: true}
	md, err := f.fetch(context.Background(), store.InfoHash(h), []torrent.PeerInfo{peer})
	if err != nil {
		t.Fatal(err)
	}
	if md.Name != "Show.S02.1080p.WEB-DL-GRP" || len(md.Files) != 3 || md.Files[1].Idx != 2 {
		t.Errorf("fetched = %+v", md)
	}
	if f.DHT() != nil {
		t.Error("DHT server present with NoDHT")
	}
	// Nothing may be written: metadata only.
	if ents, _ := os.ReadDir(f.tmp); len(ents) != 0 {
		t.Errorf("fetcher wrote data: %v", ents)
	}

	// An unknown torrent with no peers times out.
	f.Timeout = 300 * time.Millisecond
	if _, err := f.Fetch(context.Background(), store.InfoHash{1}); err != ErrTimeout {
		t.Errorf("no peers: %v", err)
	}
}
