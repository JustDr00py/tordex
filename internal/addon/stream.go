package addon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"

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
	IMDbID  string `json:"imdb_id"`
	Season  *int   `json:"season,omitempty"`
	Episode *int   `json:"episode,omitempty"`
}

// Enqueuer is the part of jobs.Queue the addon uses.
type Enqueuer interface {
	Enqueue(ctx context.Context, j jobs.NewJob) (int64, bool, error)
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
	if body, ttl, ok := s.cache.get(key); ok && !s.noCache {
		writeRaw(w, body, ttl)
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
			s.respond(w, key, nil)
			return
		}
	}

	cands, err := s.Store.StreamCandidates(ctx, req.imdbID, req.season, req.episode, candidateLimit)
	if err != nil {
		s.fail(w, "stream query", err)
		return
	}
	ranked := rank.Rank(cands, rank.Options{Resolutions: cfg.Res, ShowCam: cfg.ShowCam, Sort: cfg.Sort, Langs: cfg.Langs, Max: cfg.Max})
	if len(ranked) == 0 {
		s.enqueueSearch(ctx, req)
	}
	s.respond(w, key, BuildStreams(ranked, s.Trackers))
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

func (s *Server) enqueueSearch(ctx context.Context, req request) {
	if !s.SearchEnabled {
		return
	}
	key := req.imdbID
	if req.season != nil {
		key += fmt.Sprintf(":%d:%d", *req.season, *req.episode)
	}
	s.enqueue(ctx, jobs.NewJob{Kind: JobSearch, DedupeKey: key,
		Payload: SearchPayload{IMDbID: req.imdbID, Season: req.season, Episode: req.episode}})
}

func (s *Server) enqueue(ctx context.Context, j jobs.NewJob) {
	if s.Jobs == nil {
		return
	}
	if _, inserted, err := s.Jobs.Enqueue(ctx, j); err != nil {
		s.Log.Warn("enqueue failed", "kind", j.Kind, "err", err)
	} else if inserted && s.Wake != nil {
		s.Wake()
	}
}

func (s *Server) respond(w http.ResponseWriter, key string, streams []Stream) {
	if streams == nil {
		streams = []Stream{}
	}
	var buf bytes.Buffer
	_ = json.NewEncoder(&buf).Encode(map[string]any{"streams": streams})
	ttl := streamTTL
	if len(streams) == 0 {
		ttl = emptyStreamTTL
	}
	s.cache.put(key, buf.Bytes(), ttl)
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
