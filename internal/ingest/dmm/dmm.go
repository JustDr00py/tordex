package dmm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/tordex/tordex/internal/store"
)

// Source is the torrents.sources / source_state name.
const Source = "dmm"

// Defaults.
const (
	DefaultTreeURL     = "https://api.github.com/repos/debridmediamanager/hashlists/git/trees/main"
	DefaultRawURL      = "https://raw.githubusercontent.com/debridmediamanager/hashlists/main"
	DefaultMinInterval = 500 * time.Millisecond // between file downloads
	maxFile            = 64 << 20               // largest list seen: 11.6 MB
)

// Store is what the importer needs from store.Store.
type Store interface {
	DMMListsSeen(ctx context.Context) (map[string]string, error)
	MarkDMMList(ctx context.Context, name, sha string, torrents int, at time.Time) error
	UpsertTorrentsBatch(ctx context.Context, ts []store.Torrent, source string) (int, error)
	RecordSource(ctx context.Context, source string, ok bool, at time.Time) error
}

// Importer downloads new hashlist pages and stores their torrents. Matching
// is left to the match backlog (torrents without a parse).
type Importer struct {
	Store       Store
	HTTP        *http.Client
	Log         *slog.Logger
	UserAgent   string
	TreeURL     string
	RawURL      string
	MinInterval time.Duration

	lastFetch time.Time
}

// New returns an Importer with defaults.
func New(st Store, version string, log *slog.Logger) *Importer {
	return &Importer{Store: st, HTTP: &http.Client{Timeout: 2 * time.Minute}, Log: log,
		UserAgent: "tordex/" + version, TreeURL: DefaultTreeURL, RawURL: DefaultRawURL,
		MinInterval: DefaultMinInterval}
}

// Stats counts one Run.
type Stats struct {
	Lists, Remaining, Torrents, New, Bad int
	Failed                               int // network/database errors; retried next run
}

// maxConsecutiveFailures stops a run that keeps failing (network down).
const maxConsecutiveFailures = 5

// Run imports up to maxLists new or changed pages (0 = all). Remaining
// reports how many are left, so a job can continue in another run. Progress
// is saved per list, so an interrupted run loses at most one list.
func (im *Importer) Run(ctx context.Context, maxLists int) (Stats, error) {
	var st Stats
	pages, err := im.listPages(ctx)
	if err != nil {
		im.health(ctx, false)
		return st, err
	}
	seen, err := im.Store.DMMListsSeen(ctx)
	if err != nil {
		return st, err
	}
	var todo []treeEntry
	for _, p := range pages {
		if seen[p.Path] != p.SHA {
			todo = append(todo, p)
		}
	}
	failures := 0
	for i, p := range todo {
		if ctx.Err() != nil || (maxLists > 0 && i >= maxLists) {
			st.Remaining = len(todo) - i
			break
		}
		n, created, err := im.importPage(ctx, p.Path)
		switch {
		case ctx.Err() != nil:
			st.Remaining = len(todo) - i
			return st, ctx.Err()
		case errors.Is(err, errUndecodable):
			im.Log.Warn("dmm list unreadable; skipping it until it changes", "list", p.Path, "err", err)
			st.Bad++
			n = -1
		case err != nil:
			// Network or database trouble: skip the list (it stays unmarked,
			// so the next run retries it); stop if it keeps happening.
			failures++
			st.Failed++
			im.Log.Warn("dmm list failed; retrying next run", "list", p.Path, "err", err)
			if failures >= maxConsecutiveFailures {
				im.health(ctx, false)
				st.Remaining = len(todo) - i
				return st, fmt.Errorf("dmm: %d lists failed in a row, last %s: %w", failures, p.Path, err)
			}
			continue
		}
		failures = 0
		if err := im.Store.MarkDMMList(ctx, p.Path, p.SHA, n, time.Now()); err != nil {
			return st, err
		}
		st.Lists++
		st.Torrents += max(n, 0)
		st.New += created
	}
	im.health(ctx, true)
	return st, nil
}

func (im *Importer) health(ctx context.Context, ok bool) {
	if ctx.Err() != nil {
		return
	}
	if err := im.Store.RecordSource(ctx, Source, ok, time.Now()); err != nil {
		im.Log.Warn("record dmm health", "err", err)
	}
}

type treeEntry struct {
	Path string `json:"path"`
	SHA  string `json:"sha"`
	Type string `json:"type"`
}

// listPages lists the repo's top-level "<uuid>.html" pages with one GitHub
// API call (unauthenticated limit: 60/h).
func (im *Importer) listPages(ctx context.Context) ([]treeEntry, error) {
	body, err := im.get(ctx, im.TreeURL)
	if err != nil {
		return nil, fmt.Errorf("list hashlists: %w", err)
	}
	var tree struct {
		Tree      []treeEntry `json:"tree"`
		Truncated bool        `json:"truncated"`
	}
	if err := json.Unmarshal(body, &tree); err != nil {
		return nil, fmt.Errorf("list hashlists: %w", err)
	}
	if tree.Truncated {
		im.Log.Warn("GitHub truncated the hashlists tree; some lists are not seen")
	}
	var out []treeEntry
	for _, e := range tree.Tree {
		name, ok := strings.CutSuffix(e.Path, ".html")
		if e.Type == "blob" && ok && uuidRe.MatchString(name) {
			out = append(out, e)
		}
	}
	return out, nil
}

var errUndecodable = errors.New("undecodable")

// importPage fetches, decodes and stores one page. It returns the number of
// valid entries and how many torrents were new.
func (im *Importer) importPage(ctx context.Context, name string) (int, int, error) {
	page, err := im.get(ctx, im.RawURL+"/"+name)
	if err != nil {
		return 0, 0, err
	}
	frag, err := pageFragment(string(page))
	if err != nil {
		return 0, 0, fmt.Errorf("%w: %v", errUndecodable, err)
	}
	if id, ok := storedID(frag); ok {
		data, err := im.get(ctx, im.RawURL+"/lists/"+id+".txt")
		if err != nil {
			return 0, 0, err
		}
		if frag, err = pageFragment(string(data)); err != nil {
			return 0, 0, fmt.Errorf("%w: %v", errUndecodable, err)
		}
	}
	entries, err := decodeList(frag)
	if err != nil {
		return 0, 0, fmt.Errorf("%w: %v", errUndecodable, err)
	}
	ts := make([]store.Torrent, 0, len(entries))
	for _, e := range entries {
		h, err := store.ParseInfoHash(e.Hash)
		name := strings.TrimSpace(e.Filename)
		if err != nil || name == "" {
			continue
		}
		ts = append(ts, store.Torrent{InfoHash: h, Name: name, Size: max(e.Bytes, 0)})
	}
	created := 0
	for chunk := range chunks(ts, 5000) {
		n, err := im.Store.UpsertTorrentsBatch(ctx, chunk, Source)
		if err != nil {
			return 0, 0, err
		}
		created += n
	}
	return len(ts), created, nil
}

func chunks[T any](s []T, n int) func(func([]T) bool) {
	return func(yield func([]T) bool) {
		for len(s) > 0 {
			k := min(n, len(s))
			if !yield(s[:k]) {
				return
			}
			s = s[k:]
		}
	}
}

func (im *Importer) get(ctx context.Context, url string) ([]byte, error) {
	if wait := time.Until(im.lastFetch.Add(im.MinInterval)); wait > 0 {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(wait):
		}
	}
	im.lastFetch = time.Now()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", im.UserAgent)
	resp, err := im.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxFile+1))
	if err != nil {
		return nil, err
	}
	if len(body) > maxFile {
		return nil, fmt.Errorf("%w: larger than %d bytes", errUndecodable, maxFile)
	}
	if resp.StatusCode/100 != 2 {
		return nil, fmt.Errorf("GET %s: http %d", url, resp.StatusCode)
	}
	return body, nil
}
