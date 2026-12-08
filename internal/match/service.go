package match

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"

	"github.com/tordex/tordex/internal/meta"
	"github.com/tordex/tordex/internal/parse"
	"github.com/tordex/tordex/internal/store"
)

// Titles is the part of meta.Service the matcher uses.
type Titles interface {
	Get(ctx context.Context, imdbID, kind string) (*meta.Title, error)
	Search(ctx context.Context, query, kind string) ([]meta.Hit, error)
}

// maxCandidates bounds metadata fetches per unhinted torrent.
const maxCandidates = 3

// Service parses a stored torrent, finds its title and stores the matches.
type Service struct {
	Store  *store.Store
	Titles Titles
	Log    *slog.Logger
}

// Result summarises one MatchTorrent call.
type Result struct {
	IMDbID  string // "" when nothing matched
	Matches int
}

// MatchTorrent (re)parses and (re)matches one torrent. hint is an IMDb id a
// source vouched for, or "". Existing matches are replaced, so running it
// again after a parser or matcher change is safe.
func (s *Service) MatchTorrent(ctx context.Context, h store.InfoHash, hint string) (Result, error) {
	t, err := s.Store.GetTorrent(ctx, h)
	if err != nil {
		return Result{}, err
	}
	pr := parse.Parse(t.Name)
	if err := s.Store.SaveParsed(ctx, h, ToStore(pr)); err != nil {
		return Result{}, err
	}
	in := Input{Name: t.Name, Parsed: pr, Files: t.Files, Hinted: hint != ""}

	cands, err := s.candidates(ctx, pr, hint)
	if err != nil {
		return Result{}, err
	}
	var best []store.Match
	var bestID string
	var bestConf float32
	for _, c := range cands {
		ms := Score(in, c)
		for _, m := range ms {
			if m.Confidence > bestConf {
				best, bestID, bestConf = ms, c.IMDbID, m.Confidence
			}
		}
	}
	if err := s.Store.ReplaceMatches(ctx, h, best); err != nil {
		return Result{}, err
	}
	if err := s.Store.MarkMatched(ctx, h, Version); err != nil {
		return Result{}, err
	}
	s.Log.Debug("matched torrent", "infohash", h.String(), "imdb", bestID, "matches", len(best), "hint", hint)
	return Result{IMDbID: bestID, Matches: len(best)}, nil
}

// candidates returns the titles worth scoring: the hinted one, or the best
// few search hits for the parsed title.
func (s *Service) candidates(ctx context.Context, pr parse.Result, hint string) ([]*meta.Title, error) {
	if hint != "" {
		t, err := s.Titles.Get(ctx, hint, "")
		if errors.Is(err, meta.ErrNotFound) {
			return nil, nil
		}
		if err != nil {
			return nil, fmt.Errorf("match: title %s: %w", hint, err)
		}
		return []*meta.Title{t}, nil
	}
	if pr.Title == "" {
		return nil, nil
	}
	kind := meta.KindMovie
	if len(pr.Seasons) > 0 || len(pr.Episodes) > 0 || pr.Date != "" || pr.Anime {
		kind = meta.KindSeries
	}
	hits, err := s.Titles.Search(ctx, pr.Title, kind)
	if err != nil {
		return nil, fmt.Errorf("match: search %q: %w", pr.Title, err)
	}
	// Rank hits cheaply by name and year before fetching full metadata;
	// the stable sort keeps Cinemeta's popularity order for ties.
	type ranked struct {
		hit   meta.Hit
		score float32
	}
	var rs []ranked
	for _, h := range hits {
		stub := &meta.Title{Kind: h.Kind, Name: h.Name, Year: h.Year}
		if sc := titleScore(pr, stub) * yearFactor(pr, stub); sc >= MinTitleScore*0.9 {
			rs = append(rs, ranked{h, sc})
		}
	}
	slices.SortStableFunc(rs, func(a, b ranked) int {
		switch {
		case a.score > b.score:
			return -1
		case a.score < b.score:
			return 1
		}
		return 0
	})
	var out []*meta.Title
	for _, r := range rs[:min(len(rs), maxCandidates)] {
		t, err := s.Titles.Get(ctx, r.hit.IMDbID, r.hit.Kind)
		if err != nil {
			s.Log.Warn("candidate metadata failed", "imdb", r.hit.IMDbID, "err", err)
			continue
		}
		out = append(out, t)
	}
	return out, nil
}

// ToStore converts a parse result to its database row.
func ToStore(p parse.Result) store.Parsed {
	return store.Parsed{
		Title: p.Title, Year: p.Year, Seasons: p.Seasons, Episodes: p.Episodes,
		Resolution: p.Resolution, Quality: p.Quality, Codec: p.Codec,
		HDR: p.HDR, Audio: p.Audio, Languages: p.Languages, Group: p.Group,
		ParserVersion: parse.Version, TitleNorm: Normalize(p.Title),
	}
}
