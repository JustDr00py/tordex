package match

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/tordex/tordex/internal/meta"
	"github.com/tordex/tordex/internal/parse"
	"github.com/tordex/tordex/internal/store"
)

// ParsePending parses torrents that have no parse yet, offline (no network),
// so MatchTitle can find them by title. It returns how many it parsed.
func (s *Service) ParsePending(ctx context.Context, batch int) (int, error) {
	var cursor store.InfoHash
	n := 0
	for ctx.Err() == nil {
		todo, err := s.Store.UnparsedTorrents(ctx, cursor, batch)
		if err != nil || len(todo) == 0 {
			return n, err
		}
		cursor = todo[len(todo)-1].InfoHash
		hs := make([]store.InfoHash, len(todo))
		ps := make([]store.Parsed, len(todo))
		for i, u := range todo {
			hs[i], ps[i] = u.InfoHash, ToStore(parse.Parse(u.Name))
		}
		if err := s.Store.SaveParsedBatch(ctx, hs, ps); err != nil {
			return n, err
		}
		n += len(todo)
	}
	return n, ctx.Err()
}

// Local matching limits.
const (
	localMinSimilarity = 0.45 // trigram prefilter; titleScore decides
	localMaxCandidates = 5000
)

// TitleStats counts one MatchTitle call.
type TitleStats struct {
	Candidates, Matched int
}

// MatchTitle finds stored torrents whose parsed title resembles one of the
// title's names and scores them against that title alone. Torrents already
// matched by this matcher version are left alone (a hinted or searched match
// is better informed); those that match are marked matched, the rest stay
// in the backlog for the background matcher.
func (s *Service) MatchTitle(ctx context.Context, imdbID string) (TitleStats, error) {
	var st TitleStats
	t, err := s.Titles.Get(ctx, imdbID, "")
	if errors.Is(err, meta.ErrNotFound) {
		return st, nil
	}
	if err != nil {
		return st, fmt.Errorf("match title %s: %w", imdbID, err)
	}
	seen := map[string]bool{}
	var names []string
	for _, n := range t.Names() {
		k := Normalize(n)
		if k != "" && !seen[k] {
			seen[k] = true
			names = append(names, k)
		}
		// "Marvel's Agents of S.H.I.E.L.D." → "marvels agents of s h i e l d"; also try it without spaces.
		if nk := strings.ReplaceAll(k, " ", ""); nk != k && nk != "" && !seen[nk] {
			seen[nk] = true
			names = append(names, nk)
		}
	}
	cands, err := s.Store.TitleCandidates(ctx, names, Version, localMinSimilarity, localMaxCandidates)
	if err != nil {
		return st, err
	}
	st.Candidates = len(cands)
	for _, h := range cands {
		if ctx.Err() != nil {
			return st, ctx.Err()
		}
		tor, err := s.Store.GetTorrent(ctx, h)
		if err != nil {
			s.Log.Warn("local match: load torrent", "infohash", h.String(), "err", err)
			continue
		}
		ms := Score(Input{Name: tor.Name, Parsed: parse.Parse(tor.Name), Files: tor.Files}, t)
		if len(ms) == 0 {
			continue // maybe another title's; the background matcher decides
		}
		if err := s.Store.ReplaceMatches(ctx, h, ms); err != nil {
			return st, err
		}
		if err := s.Store.MarkMatched(ctx, h, Version); err != nil {
			return st, err
		}
		st.Matched++
	}
	return st, nil
}
