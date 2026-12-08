// Package metafetch fetches torrent metadata (the info dictionary, which
// holds the file list) from peers using BEP 9 (ut_metadata), via
// anacrolix/torrent. Peers are found through the trackers given and the
// mainline DHT.
//
// Metadata only: torrents are added with data download and upload
// disallowed and storage never opened, the storage backend refuses every
// read and write, and the client never announces itself to the DHT as a
// peer, never seeds and never uploads. Each torrent is dropped as soon as
// its info arrives or the timeout passes.
package metafetch

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path"
	"strings"
	"time"

	"github.com/anacrolix/dht/v2"
	"github.com/anacrolix/torrent"
	"github.com/anacrolix/torrent/metainfo"
	"github.com/anacrolix/torrent/storage"

	"github.com/tordex/tordex/internal/store"
)

// DefaultTimeout is how long one fetch waits for peers to send the info.
// Unpopular torrents can take a while to find peers through the DHT.
const DefaultTimeout = 45 * time.Second

// Fetcher fetches file lists. Safe for concurrent use.
type Fetcher struct {
	cl       *torrent.Client
	trackers [][]string
	tmp      string
	Timeout  time.Duration
}

// ErrTimeout means no peer delivered the metadata in time.
var ErrTimeout = errors.New("metadata fetch timed out")

// New starts a metadata-only client listening on port (TCP and UDP; 0 =
// any free port).
func New(port int, trackers []string, log *slog.Logger) (*Fetcher, error) {
	return newFetcher(port, trackers, log, false)
}

// newFetcher is New; tests pass noDHT to stay off the network.
func newFetcher(port int, trackers []string, log *slog.Logger, noDHT bool) (*Fetcher, error) {
	tmp, err := os.MkdirTemp("", "tordex-metafetch-")
	if err != nil {
		return nil, err
	}
	cfg := torrent.NewDefaultClientConfig()
	cfg.ListenPort = port
	cfg.DataDir = tmp // never written: storage refuses data
	cfg.DefaultStorage = noStorage{}
	cfg.NoUpload = true
	cfg.Seed = false
	cfg.DisableWebtorrent = true
	cfg.DisableWebseeds = true
	cfg.NoDefaultPortForwarding = true            // no UPnP on the user's router
	cfg.PeriodicallyAnnounceTorrentsToDht = false // never claim to have these torrents
	cfg.Slogger = log.With("component", "metafetch")
	cfg.NoDHT = noDHT
	cl, err := torrent.NewClient(cfg)
	if err != nil {
		os.RemoveAll(tmp)
		return nil, fmt.Errorf("start torrent client: %w", err)
	}
	f := &Fetcher{cl: cl, tmp: tmp, Timeout: DefaultTimeout}
	if len(trackers) > 0 {
		f.trackers = [][]string{trackers}
	}
	return f, nil
}

// Close stops the client.
func (f *Fetcher) Close() {
	f.cl.Close()
	os.RemoveAll(f.tmp)
}

// Metadata is what a fetch returns.
type Metadata struct {
	Name  string
	Files []store.File
}

// DHT returns the client's IPv4 DHT server (nil if DHT is off), for the
// crawler to share: one node, one UDP port. The client also runs an IPv6
// server, which is useless where there is no IPv6 route (most containers).
func (f *Fetcher) DHT() *dht.Server {
	var any *dht.Server
	for _, s := range f.cl.DhtServers() {
		w, ok := s.(torrent.AnacrolixDhtServerWrapper)
		if !ok {
			continue
		}
		if a, ok := w.Server.Addr().(*net.UDPAddr); ok && a.IP.To4() != nil {
			return w.Server
		}
		if any == nil {
			any = w.Server
		}
	}
	return any
}

// Fetch returns the torrent's name and file list. It gives up after
// Timeout, or earlier if ctx ends.
func (f *Fetcher) Fetch(ctx context.Context, h store.InfoHash) (Metadata, error) {
	return f.fetch(ctx, h, nil)
}

func (f *Fetcher) fetch(ctx context.Context, h store.InfoHash, peers []torrent.PeerInfo) (Metadata, error) {
	t, _ := f.cl.AddTorrentOpt(torrent.AddTorrentOpts{
		InfoHash:             metainfo.Hash(h),
		Storage:              noStorage{},
		DisallowDataDownload: true,
		DisallowDataUpload:   true,
		DeferStorageOpen:     true,
	})
	defer t.Drop()
	if f.trackers != nil {
		t.AddTrackers(f.trackers)
	}
	if len(peers) > 0 {
		t.AddPeers(peers)
	}
	timer := time.NewTimer(f.Timeout)
	defer timer.Stop()
	select {
	case <-t.GotInfo():
	case <-timer.C:
		return Metadata{}, ErrTimeout
	case <-ctx.Done():
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return Metadata{}, ErrTimeout
		}
		return Metadata{}, ctx.Err()
	}
	info := t.Info()
	files, err := Files(info)
	if err != nil {
		return Metadata{}, err
	}
	return Metadata{Name: info.BestName(), Files: files}, nil
}

// Files converts an info dictionary to stored file rows. Indexes count
// every file in info order (padding files included), as Stremio's fileIdx
// does; padding files themselves are not stored. Multi-file paths start
// with the torrent's name, like the folder a client would create.
func Files(info *metainfo.Info) ([]store.File, error) {
	if info == nil {
		return nil, errors.New("no info")
	}
	if !info.IsDir() {
		return []store.File{{Idx: 0, Path: cleanPart(info.BestName()), Size: info.TotalLength()}}, nil
	}
	var out []store.File
	for i, fi := range info.UpvertedFiles() {
		if strings.Contains(fi.Attr, "p") { // BEP 47 padding file
			continue
		}
		parts := []string{cleanPart(info.BestName())}
		for _, p := range fi.BestPath() {
			parts = append(parts, cleanPart(p))
		}
		out = append(out, store.File{Idx: i, Path: path.Join(parts...), Size: fi.Length})
	}
	if len(out) == 0 {
		return nil, errors.New("info has no files")
	}
	return out, nil
}

// cleanPart keeps a path component from escaping or nesting ("../", "a/b").
func cleanPart(s string) string {
	s = strings.NewReplacer("/", "_", "\\", "_", "\x00", "").Replace(s)
	if s == "." || s == ".." || s == "" {
		return "_"
	}
	return s
}

// noStorage refuses all piece data: metadata fetching must never download
// or serve content, even if the client were to try.
type noStorage struct{}

var errNoData = errors.New("metadata-only client: no piece storage")

func (noStorage) OpenTorrent(context.Context, *metainfo.Info, metainfo.Hash) (storage.TorrentImpl, error) {
	return storage.TorrentImpl{
		Piece: func(metainfo.Piece) storage.PieceImpl { return noPiece{} },
		Close: func() error { return nil },
	}, nil
}

type noPiece struct{}

func (noPiece) ReadAt([]byte, int64) (int, error)  { return 0, errNoData }
func (noPiece) WriteAt([]byte, int64) (int, error) { return 0, errNoData }
func (noPiece) MarkComplete() error                { return errNoData }
func (noPiece) MarkNotComplete() error             { return nil }
func (noPiece) Completion() storage.Completion     { return storage.Completion{Ok: true, Complete: false} }
