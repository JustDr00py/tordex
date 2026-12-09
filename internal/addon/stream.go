package addon

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/tordex/tordex/internal/debrid"
	"github.com/tordex/tordex/internal/jobs"
	"github.com/tordex/tordex/internal/meta"
	"github.com/tordex/tordex/internal/rank"
	"github.com/tordex/tordex/internal/store"
)

// Cache lifetimes for stream responses.
const (
	streamTTL      = 10 * time.Minute
	emptyStreamTTL = time.Minute // a miss may be filled soon by a queued job
	candidateLimit = 200
)

// Job kinds the addon enqueues.
const (
	JobKitsu  = "kitsu"  // payload {"kitsu_id": N}: cache the Kitsu → IMDb mapping
	JobSearch = "search" // payload SearchPayload: search sources for a title
)

// SearchPayload is the payload of a JobSearch job.
type SearchPayload struct {
	IMDbID string `json:"imdb_id"`
	Season *int   `json:"season,omitempty"` // nil = movie
}

// Enqueuer is the part of jobs.Queue the addon uses.
type Enqueuer interface {
	Enqueue(ctx context.Context, j jobs.NewJob) (int64, bool, error)
	Pending(ctx context.Context, id int64) (bool, error)
}

// How long a search's results count as fresh (TDD §3.1 step 6).
const (
	SearchTTL      = 24 * time.Hour
	EmptySearchTTL = 6 * time.Hour // the last search found nothing
)

// SearchKey identifies a search: a movie, or one season of a series (a
// season search also finds the season's packs and episodes).
func SearchKey(imdbID string, season *int) string {
	if season == nil {
		return imdbID
	}
	return fmt.Sprintf("%s:%d", imdbID, *season)
}

// Stream is a Stremio stream object (TDD §3.3).
type Stream struct {
	Name          string        `json:"name"`
	Description   string        `json:"description"`
	InfoHash      string        `json:"infoHash,omitempty"`
	FileIdx       *int          `json:"fileIdx,omitempty"`
	URL           string        `json:"url,omitempty"`
	Sources       []string      `json:"sources,omitempty"`
	BehaviorHints BehaviorHints `json:"behaviorHints"`
}

// BehaviorHints are Stremio stream hints. AIOStreams reads filename and
// videoSize to parse quality and size.
type BehaviorHints struct {
	BingeGroup string `json:"bingeGroup,omitempty"`
	Filename   string `json:"filename,omitempty"`
	VideoSize  int64  `json:"videoSize,omitempty"`
}

// request is a parsed stream request id.
type request struct {
	imdbID          string
	season, episode *int
	kitsuID         int
}

// parseID reads "tt123", "tt123:1:2", "kitsu:5" and "kitsu:5:12".
// imdbRe is a valid IMDb title id.
var imdbRe = regexp.MustCompile(`^tt[0-9]{1,10}$`)

func parseID(typ, id string) (request, error) {
	var r request
	parts := strings.Split(id, ":")
	atoi := func(s string) (int, error) {
		n, err := strconv.Atoi(s)
		if err != nil || n < 0 || n > 100000 {
			return 0, fmt.Errorf("bad number %q", s)
		}
		return n, nil
	}
	if strings.HasPrefix(id, "tt") && !imdbRe.MatchString(parts[0]) {
		return r, fmt.Errorf("bad imdb id %q", parts[0])
	}
	switch {
	case strings.HasPrefix(id, "tt") && len(parts) == 1 && typ == "movie":
		r.imdbID = id
	case strings.HasPrefix(id, "tt") && len(parts) == 3 && typ == "series":
		s, err1 := atoi(parts[1])
		e, err2 := atoi(parts[2])
		if err := errors.Join(err1, err2); err != nil {
			return r, err
		}
		r.imdbID, r.season, r.episode = parts[0], &s, &e
	case parts[0] == "kitsu" && (len(parts) == 2 || len(parts) == 3):
		k, err := atoi(parts[1])
		if err != nil {
			return r, err
		}
		r.kitsuID = k
		if len(parts) == 3 {
			e, err := atoi(parts[2])
			if err != nil {
				return r, err
			}
			r.episode = &e
		}
	default:
		return r, fmt.Errorf("unsupported id %q for type %q", id, typ)
	}
	if r.imdbID != "" {
		if _, err := strconv.Atoi(strings.TrimPrefix(r.imdbID, "tt")); err != nil {
			return r, fmt.Errorf("bad IMDb id %q", r.imdbID)
		}
	}
	return r, nil
}

func (s *Server) stream(w http.ResponseWriter, r *http.Request, cfg Config) {
	typ, id := r.PathValue("type"), strings.TrimSuffix(r.PathValue("id"), ".json")
	if typ != "movie" && typ != "series" {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "unknown type"}, 0)
		return
	}
	req, err := parseID(typ, id)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()}, 0)
		return
	}
	key := typ + "/" + id + "/" + cfg.Encode()
	e, hit := s.cache.get(key)
	hit = hit && !s.noCache
	s.Metrics.cacheResult(hit)
	if hit {
		if e.searchKey != "" {
			s.Requests.Add(e.searchKey)
		}
		writeRaw(w, e.body, e.ttl)
		return
	}

	ctx := r.Context()
	if req.kitsuID != 0 {
		ok, err := s.resolveKitsu(ctx, &req)
		if err != nil {
			s.fail(w, "kitsu lookup", err)
			return
		}
		if !ok {
			s.respond(w, key, "", nil)
			return
		}
	}
	searchKey := SearchKey(req.imdbID, req.season)
	s.Requests.Add(searchKey)

	cands, err := s.Store.StreamCandidates(ctx, req.imdbID, req.season, req.episode, candidateLimit)
	if err != nil {
		s.fail(w, "stream query", err)
		return
	}
	// Max is applied after the debrid reorder (cached first), below.
	opts := rank.Options{Resolutions: cfg.Res, ShowCam: cfg.ShowCam, Sort: cfg.Sort, Langs: cfg.Langs}
	ranked := rank.Rank(cands, opts)
	if jobID, firstEver := s.maybeSearch(ctx, req); firstEver && len(ranked) < waitBelow && jobID > 0 && s.WaitForMiss > 0 {
		// First request ever for this title: optionally give the search a
		// moment so the user gets streams now instead of on a retry.
		if got := s.waitForResults(ctx, jobID, req); len(got) > len(cands) {
			ranked = rank.Rank(got, opts)
		}
	}
	if !cfg.UsesDebrid() || s.Debrid == nil {
		s.respond(w, key, searchKey, BuildStreams(limit(ranked, cfg.Max), s.Trackers))
		return
	}
	// Debrid: look at the best few times Max, so cached results further
	// down can move up, then put cached first (stable: rank order kept).
	ranked = limit(ranked, cfg.Max*debridLookahead)
	hashes := make([]store.InfoHash, len(ranked))
	for i, c := range ranked {
		hashes[i] = c.InfoHash
	}
	cached, checking := s.Debrid.States(ctx, cfg.Debrid, cfg.DebridKey, hashes)
	slices.SortStableFunc(ranked, func(a, b store.Candidate) int {
		return cmp.Compare(b2i(cached[b.InfoHash]), b2i(cached[a.InfoHash]))
	})
	ranked = limit(ranked, cfg.Max)
	streams := DebridStreams(BuildStreams(ranked, nil), ranked, cached, s.PublicURL+"/"+cfg.Encode()+"/play", providerCode[cfg.Debrid], probesCache[cfg.Debrid])
	if checking {
		// Answers are on their way: don't keep this response long.
		s.respondTTL(w, key, searchKey, streams, debridPendingTTL)
		return
	}
	s.respond(w, key, searchKey, streams)
}

// debridLookahead: how many times Max to consider when moving cached
// results first.
const debridLookahead = 3

func limit(cs []store.Candidate, n int) []store.Candidate {
	if n > 0 && len(cs) > n {
		return cs[:n]
	}
	return cs
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

// DebridStreams turns P2P streams into play links (TDD §3.2) and marks the
// ones cached on the user's debrid service with ⚡ ("[TB⚡] Tordex"); the
// others get "[TB]", Torrentio-style, so AIOStreams can parse both.
//
// Tags follow Torrentio's convention, which Blockbustr and AIOStreams read:
// "[TB⚡]" cached, "[TB download]" not cached. With a provider whose cache
// can be checked (probes), a stream not known to be cached (a miss, or a
// check still running) is marked "download": a client that treats unmarked
// links as playable would otherwise open them, adding uncached torrents to
// the user's account. Providers without a check get a plain "[RD]".
func DebridStreams(streams []Stream, cands []store.Candidate, cached map[store.InfoHash]bool, playBase, code string, probes bool) []Stream {
	for i := range streams {
		c := cands[i]
		tag := "[" + code + "]"
		switch {
		case cached[c.InfoHash]:
			tag = "[" + code + "⚡]"
		case probes:
			tag = "[" + code + " download]"
		}
		st := &streams[i]
		st.Name = tag + " " + st.Name
		st.URL = playBase + "/" + c.InfoHash.String() + "/" + strconv.Itoa(c.FileIdx)
		st.InfoHash, st.FileIdx, st.Sources = "", nil, nil
	}
	return streams
}

// resolveKitsu maps a Kitsu id to IMDb from the cached mapping only. When
// there is no mapping yet it queues one and reports false.
func (s *Server) resolveKitsu(ctx context.Context, req *request) (bool, error) {
	row, err := s.Store.GetKitsuTitle(ctx, req.kitsuID)
	if errors.Is(err, store.ErrNotFound) {
		s.enqueue(ctx, jobs.NewJob{Kind: JobKitsu, DedupeKey: strconv.Itoa(req.kitsuID), Payload: map[string]int{"kitsu_id": req.kitsuID}})
		return false, nil
	}
	if err != nil {
		return false, err
	}
	k, err := meta.KitsuFromRow(row)
	if err != nil || k.IMDbID == "" {
		return false, err
	}
	req.imdbID = k.IMDbID
	if req.episode != nil {
		season, ep, ok := k.ToIMDb(*req.episode)
		if !ok {
			return false, nil
		}
		req.season, req.episode = &season, &ep
	}
	return true, nil
}

// maybeSearch queues a search when the title was never searched or its
// last search is stale. It returns the job id (0 if none was queued now) and
// whether the title had never been searched.
func (s *Server) maybeSearch(ctx context.Context, req request) (jobID int64, firstEver bool) {
	if !s.SearchEnabled {
		return 0, false
	}
	key := SearchKey(req.imdbID, req.season)
	last, err := s.Store.GetSearch(ctx, key)
	switch {
	case errors.Is(err, store.ErrNotFound):
		firstEver = true
	case err != nil:
		s.Log.Warn("search lookup failed", "err", err)
		return 0, false
	default:
		ttl := SearchTTL
		if last.Results == 0 {
			ttl = EmptySearchTTL
		}
		if time.Since(last.SearchedAt) < ttl {
			return 0, false
		}
	}
	jobID = s.enqueue(ctx, jobs.NewJob{Kind: JobSearch, DedupeKey: key,
		Payload: SearchPayload{IMDbID: req.imdbID, Season: req.season}})
	return jobID, firstEver
}

// waitForJob polls until the job is done or WaitForMiss passes. It reports
// whether the job finished in time.
// waitForResults waits up to WaitForMiss for the title's first search.
// It returns as soon as the search's local matches are stored (the
// candidate count is non-zero and stopped growing), without waiting for
// the slower Torznab part, or when the job ends. nil = nothing in time.
func (s *Server) waitForResults(ctx context.Context, jobID int64, req request) []store.Candidate {
	ctx, cancel := context.WithTimeout(ctx, s.WaitForMiss)
	defer cancel()
	t := time.NewTicker(waitPoll)
	defer t.Stop()
	var last []store.Candidate
	for {
		select {
		case <-ctx.Done():
			return last
		case <-t.C:
		}
		pending, err := s.Jobs.Pending(ctx, jobID)
		if err != nil {
			return last
		}
		cands, err := s.Store.StreamCandidates(ctx, req.imdbID, req.season, req.episode, candidateLimit)
		if err != nil {
			return last
		}
		if !pending || (len(cands) >= waitBelow && len(cands) == len(last)) {
			return cands
		}
		last = cands
	}
}

// waitBelow: on a title's first request, wait for its search when fewer
// streams than this are stored (a few old matches aren't a real answer).
const waitBelow = 5

// waitPoll is how often waitForResults checks the job and the matches.
const waitPoll = 200 * time.Millisecond

// enqueue adds a job (deduplicated by the queue) and returns its id, or 0.
func (s *Server) enqueue(ctx context.Context, j jobs.NewJob) int64 {
	if s.Jobs == nil {
		return 0
	}
	id, inserted, err := s.Jobs.Enqueue(ctx, j)
	if err != nil {
		s.Log.Warn("enqueue failed", "kind", j.Kind, "err", err)
		return 0
	}
	if inserted && s.Wake != nil {
		s.Wake()
	}
	return id
}

// respond writes and caches the answer. searchKey is the title's search key
// ("" if unknown), kept with the cached entry so cache hits are counted too.
func (s *Server) respond(w http.ResponseWriter, key, searchKey string, streams []Stream) {
	ttl := streamTTL
	if len(streams) == 0 {
		ttl = emptyStreamTTL
	}
	s.respondTTL(w, key, searchKey, streams, ttl)
}

func (s *Server) respondTTL(w http.ResponseWriter, key, searchKey string, streams []Stream, ttl time.Duration) {
	if streams == nil {
		streams = []Stream{}
	}
	var buf bytes.Buffer
	_ = json.NewEncoder(&buf).Encode(map[string]any{"streams": streams})
	s.cache.put(key, cacheEntry{body: buf.Bytes(), ttl: ttl, searchKey: searchKey})
	writeRaw(w, buf.Bytes(), ttl)
}

func (s *Server) fail(w http.ResponseWriter, what string, err error) {
	s.Log.Error(what+" failed", "err", err)
	writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"}, 0)
}

func writeRaw(w http.ResponseWriter, body []byte, maxAge time.Duration) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age="+strconv.Itoa(int(maxAge.Seconds())))
	_, _ = w.Write(body)
}

// --- stream objects ---------------------------------------------------------

// BuildStreams turns ranked candidates into Stremio streams in the
// Torrentio-style format AIOStreams parses (TDD §3.3).
func BuildStreams(cands []store.Candidate, trackers []string) []Stream {
	out := make([]Stream, 0, len(cands))
	for _, c := range cands {
		p := c.Parsed
		res := p.Resolution
		if res == "" {
			res = "Unknown"
		}
		filename := c.Name
		if c.FilePath != "" {
			filename = path.Base(c.FilePath)
		}

		desc := c.Name
		if c.FilePath != "" && filename != c.Name && !strings.HasPrefix(filename, c.Name) {
			desc += "\n" + filename
		}
		var stats []string
		if c.Seeders != nil {
			stats = append(stats, "👤 "+strconv.Itoa(*c.Seeders))
		}
		if size := rank.VideoSize(c); size > 0 {
			stats = append(stats, "💾 "+humanSize(size))
		}
		stats = append(stats, "⚙️ "+sourceLabel(c.Sources))
		desc += "\n" + strings.Join(stats, " ")
		if langs := langLabel(p.Languages); langs != "" {
			desc += "\n🌐 " + langs
		}

		hash := c.InfoHash.String()
		srcs := make([]string, 0, len(trackers)+1)
		for _, t := range trackers {
			srcs = append(srcs, "tracker:"+t)
		}
		srcs = append(srcs, "dht:"+hash)

		st := Stream{
			Name:        "Tordex\n" + res,
			Description: desc,
			InfoHash:    hash,
			Sources:     srcs,
			BehaviorHints: BehaviorHints{
				BingeGroup: bingeGroup(p),
				Filename:   filename,
				VideoSize:  rank.VideoSize(c),
			},
		}
		if c.FileIdx >= 0 {
			idx := c.FileIdx
			st.FileIdx = &idx
		}
		out = append(out, st)
	}
	return out
}

// bingeGroup keeps Stremio's autoplay on the same kind of release.
func bingeGroup(p store.Parsed) string {
	parts := []string{"tordex", rank.Bucket(p.Resolution)}
	if p.Quality != "" {
		parts = append(parts, p.Quality)
	}
	if len(p.HDR) > 0 {
		parts = append(parts, strings.Join(p.HDR, "+"))
	}
	if p.Group != "" {
		parts = append(parts, p.Group)
	}
	return strings.Join(parts, "|")
}

// sourceLabel names where a torrent came from: "torznab:prowlarr/1337x" →
// "1337x", "dmm" → "DMM".
func sourceLabel(sources []string) string {
	if len(sources) == 0 {
		return "Tordex"
	}
	var labels []string
	for _, s := range sources {
		switch {
		case s == "dmm" || s == "dht":
			labels = append(labels, strings.ToUpper(s))
		case strings.HasPrefix(s, "torznab:"):
			labels = append(labels, path.Base(strings.TrimPrefix(s, "torznab:")))
		default:
			labels = append(labels, s)
		}
	}
	return strings.Join(labels, ", ")
}

var langFlags = map[string]string{"multi": "Multi", "es-419": "Latino"}

func langLabel(langs []string) string {
	out := make([]string, 0, len(langs))
	for _, l := range langs {
		if f, ok := langFlags[l]; ok {
			out = append(out, f)
		} else {
			out = append(out, strings.ToUpper(l))
		}
	}
	return strings.Join(out, " / ")
}

// humanSize formats bytes with binary units, the way Torrentio does.
func humanSize(n int64) string {
	const gb, mb = 1 << 30, 1 << 20
	if n >= gb {
		return strconv.FormatFloat(float64(n)/gb, 'f', 2, 64) + " GB"
	}
	return strconv.FormatFloat(float64(n)/mb, 'f', 0, 64) + " MB"
}

// play resolves one file through the user's debrid service and redirects
// to the link (TDD §3.2). Unlike the stream route it calls the provider:
// that is what a play click is for.
func (s *Server) play(w http.ResponseWriter, r *http.Request, cfg Config) {
	if !cfg.UsesDebrid() || s.Debrid == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no debrid service configured"}, 0)
		return
	}
	h, err := store.ParseInfoHash(r.PathValue("hash"))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad infohash"}, 0)
		return
	}
	idx, err := strconv.Atoi(r.PathValue("idx"))
	if err != nil || idx < -1 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad file index"}, 0)
		return
	}
	t, err := s.Store.GetTorrent(r.Context(), h)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		s.fail(w, "play lookup", err)
		return
	}
	link, err := s.Debrid.Resolve(r.Context(), cfg.Debrid, cfg.DebridKey, resolveRequest(t, h, idx))
	if err != nil {
		if r.Context().Err() == nil {
			// Debrid errors are already redacted (internal/debrid).
			s.Log.Warn("debrid resolve failed", "provider", cfg.Debrid, "infohash", h.String(), "err", err)
		}
		w.Header().Set("Cache-Control", "no-store")
		var limited *RateLimitedError
		switch {
		case errors.As(err, &limited):
			w.Header().Set("Retry-After", strconv.Itoa(max(1, int(time.Until(limited.Until).Seconds()+0.5))))
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "debrid service rate limit reached; try again later"}, 0)
		case errors.Is(err, debrid.ErrQueued):
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "queued by the debrid service: active-download limit reached"}, 0)
		default:
			writeJSON(w, http.StatusBadGateway, map[string]string{"error": "debrid could not resolve this file"}, 0)
		}
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, link, http.StatusFound)
}
