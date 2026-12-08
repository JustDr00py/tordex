// Package match links torrents, and the files inside them, to titles: an
// IMDb id and, for series, season and episode, each with a confidence score.
//
// Score works on one candidate title and is pure (no I/O); Service picks the
// candidate and stores the result.
package match

import (
	"path"
	"strings"
	"time"
	"unicode"

	"golang.org/x/text/unicode/norm"

	"github.com/tordex/tordex/internal/meta"
	"github.com/tordex/tordex/internal/parse"
	"github.com/tordex/tordex/internal/store"
)

// Version is stored with every match row. Bump it when scoring changes;
// `tordex reparse` re-matches rows with an older version.
const Version = 1

// Thresholds.
const (
	// MinTitleScore is the title similarity needed without an IMDb hint.
	MinTitleScore = 0.85
	// MinConfidence drops rows below this confidence entirely.
	MinConfidence = 0.3
	// minVideoSize skips samples and extras in multi-file torrents.
	minVideoSize = 30 << 20
)

// Input is what Score needs about a torrent.
type Input struct {
	Name   string
	Parsed parse.Result
	Files  []store.File // nil when the file list is unknown
	// Hinted is true when a source said which title this is (Torznab search
	// by IMDb id, DMM hashlist). The title check is then softer.
	Hinted bool
}

// Score returns the match rows for in against title t; none if it doesn't fit.
func Score(in Input, t *meta.Title) []store.Match {
	var out []store.Match
	if t.Kind == meta.KindMovie {
		out = scoreMovie(in, t)
	} else {
		out = scoreSeries(in, t, confidence(in.Parsed, t, in.Hinted))
	}
	kept := out[:0]
	for _, m := range out {
		if m.Confidence >= MinConfidence {
			m.IMDbID, m.MatcherVersion = t.IMDbID, Version
			kept = append(kept, m)
		}
	}
	return kept
}

// confidence combines title similarity, the hint and the year into the base
// confidence of a name. Below MinConfidence means "not this title".
func confidence(p parse.Result, t *meta.Title, hinted bool) float32 {
	ts := titleScore(p, t)
	if !hinted && ts < MinTitleScore {
		return 0
	}
	base := ts
	if hinted {
		// A hint is strong evidence, but indexers do return junk: a title
		// that doesn't resemble the hint still loses most of its confidence.
		base = 0.6 + 0.4*ts
		if ts < 0.5 {
			base = 0.4 * ts
		}
	}
	return base * yearFactor(p, t)
}

// --- movies -------------------------------------------------------------------

func scoreMovie(in Input, t *meta.Title) []store.Match {
	p := in.Parsed
	if len(p.Episodes) > 0 || (len(p.Seasons) > 0 && !p.Complete) {
		return nil // an episode or season is not a movie
	}
	base := confidence(p, t, in.Hinted)
	vids := videoFiles(in.Files)
	switch {
	case in.Files == nil:
		return []store.Match{{FileIdx: -1, Confidence: base}}
	case len(vids) == 0:
		return nil
	case len(vids) == 1:
		return []store.Match{{FileIdx: vids[0].Idx, Confidence: base}}
	}
	// Several videos: a collection, or a movie with extras. A file whose own
	// name is this movie wins, judged on that name (a collection's torrent
	// name doesn't name the movie). Else the largest file, which is the
	// feature when the rest are extras.
	best, bestConf := -1, float32(0)
	for _, f := range vids {
		if c := confidence(parse.Parse(path.Base(f.Path)), t, in.Hinted); c > bestConf {
			best, bestConf = f.Idx, c
		}
	}
	if bestConf >= MinTitleScore {
		return []store.Match{{FileIdx: best, Confidence: max(bestConf, base)}}
	}
	largest := vids[0]
	for _, f := range vids[1:] {
		if f.Size > largest.Size {
			largest = f
		}
	}
	var total int64
	for _, f := range vids {
		total += f.Size
	}
	if float64(largest.Size) >= 0.6*float64(total) {
		return []store.Match{{FileIdx: largest.Idx, Confidence: base * 0.9}}
	}
	return nil // a collection without a file named for this movie
}

// --- series -------------------------------------------------------------------

type ep struct{ season, episode int }

func scoreSeries(in Input, t *meta.Title, base float32) []store.Match {
	p := in.Parsed
	known := map[ep]bool{}
	for _, e := range t.Episodes {
		known[ep{e.Season, e.Episode}] = true
	}
	conf := func(e ep) float32 {
		if len(known) > 0 && !known[e] {
			return base * 0.7 // not (yet) in Cinemeta: keep, with less trust
		}
		return base
	}
	var out []store.Match
	add := func(idx int, e ep, c float32) {
		s, n := e.season, e.episode
		out = append(out, store.Match{FileIdx: idx, Season: &s, Episode: &n, Confidence: c})
	}

	vids := videoFiles(in.Files)
	if in.Files != nil && len(vids) == 0 {
		return nil
	}
	if in.Files == nil || len(vids) == 1 {
		idx := -1
		if len(vids) == 1 {
			idx = vids[0].Idx
		}
		eps := episodesOf(p, p, t)
		for _, e := range eps {
			add(idx, e, conf(e))
		}
		if len(eps) == 0 && in.Files == nil {
			// Season pack with no file list yet: whole-season rows, filled in
			// per episode once the file list arrives.
			for _, s := range packSeasons(p, t) {
				season := s
				out = append(out, store.Match{FileIdx: -1, Season: &season, Confidence: base * 0.8})
			}
		}
		return out
	}

	// Multi-file: match each video file on its own name, using the
	// torrent name for context (season of a pack, anime flag).
	for _, f := range vids {
		fp := parse.Parse(path.Base(f.Path))
		if len(fp.Seasons) == 0 {
			// "Season 2/05.mkv": the folder may carry the season.
			if dp := parse.Parse(path.Dir(f.Path)); len(dp.Seasons) == 1 {
				fp.Seasons = dp.Seasons
			}
		}
		for _, e := range episodesOf(fp, p, t) {
			add(f.Idx, e, conf(e))
		}
	}
	return dedupe(out)
}

// episodesOf resolves the episodes a name refers to. ctx is the torrent-level
// parse, used when the file name lacks a season.
func episodesOf(p, ctx parse.Result, t *meta.Title) []ep {
	if p.Date != "" {
		if day, err := time.Parse("2006-01-02", p.Date); err == nil {
			var out []ep
			for _, e := range t.EpisodeOn(day) {
				out = append(out, ep{e.Season, e.Episode})
			}
			return out
		}
	}
	if len(p.Episodes) == 0 {
		return nil
	}
	season := 0
	switch {
	case len(p.Seasons) == 1:
		season = p.Seasons[0]
	case len(p.Seasons) > 1:
		return nil // "S01E01" can't carry two seasons; ambiguous
	case len(ctx.Seasons) == 1:
		season = ctx.Seasons[0]
	}
	var out []ep
	for _, n := range p.Episodes {
		if season == 0 {
			if e, ok := absolute(t, n); ok {
				out = append(out, e)
			}
			continue
		}
		out = append(out, ep{season, n})
	}
	return out
}

// absolute maps an episode number without a season. Up to the length of
// season 1 it is S1En; beyond, it counts through the following seasons
// (anime absolute numbering: One Piece 1085).
func absolute(t *meta.Title, n int) (ep, bool) {
	if n <= 0 {
		return ep{}, false
	}
	var regular []meta.Episode
	for _, e := range t.Episodes {
		if e.Season > 0 {
			regular = append(regular, e)
		}
	}
	if len(regular) == 0 {
		return ep{1, n}, true // no episode list: best guess
	}
	if n <= len(regular) {
		e := regular[n-1]
		return ep{e.Season, e.Episode}, true
	}
	return ep{}, false
}

// packSeasons lists the seasons a pack holds: its parsed seasons, or for a
// "Complete" pack without any, every regular season of the title.
func packSeasons(p parse.Result, t *meta.Title) []int {
	if len(p.Seasons) > 0 {
		return p.Seasons
	}
	if !p.Complete {
		return nil
	}
	var out []int
	for _, s := range t.Seasons() {
		if s > 0 {
			out = append(out, s)
		}
	}
	return out
}

func dedupe(ms []store.Match) []store.Match {
	type key struct{ idx, s, e int }
	seen := map[key]bool{}
	out := ms[:0]
	for _, m := range ms {
		k := key{m.FileIdx, *m.Season, *m.Episode}
		if !seen[k] {
			seen[k] = true
			out = append(out, m)
		}
	}
	return out
}

// --- title and year -------------------------------------------------------------

// titleScore is the best similarity between the parsed title and any of the
// title's names, from 0 to 1.
func titleScore(p parse.Result, t *meta.Title) float32 {
	a := Normalize(p.Title)
	if a == "" {
		return 0
	}
	var best float32
	for _, n := range t.Names() {
		b := Normalize(n)
		if b == "" {
			continue
		}
		// Also compare without spaces: "d.Amelie" vs "d'Amélie" → "damelie".
		s := max(similarity(a, b), similarity(strings.ReplaceAll(a, " ", ""), strings.ReplaceAll(b, " ", "")))
		// "The Office US" vs "The Office": a release adding a country or
		// year to the title still matches when the official name is a prefix.
		if s < 1 && (strings.HasPrefix(a, b+" ") || strings.HasPrefix(b, a+" ")) {
			s = max(s, 0.9)
		}
		best = max(best, s)
	}
	return best
}

// yearFactor checks the parsed year against the title's years.
func yearFactor(p parse.Result, t *meta.Title) float32 {
	if p.Year == 0 || t.Year == 0 {
		return 0.95
	}
	diff := p.Year - t.Year
	if diff < 0 {
		diff = -diff
	}
	switch {
	case diff <= 1:
		return 1
	case t.Kind == meta.KindSeries && p.Year > t.Year && (t.EndYear == 0 || p.Year <= t.EndYear+1):
		return 1 // a later season of a long-running series
	default:
		return 0.25 // a remake or another title: below MinConfidence even with a hint
	}
}

// Normalize lowercases, strips accents and punctuation, spells "&" as
// "and" and collapses spaces: "Amélie" → "amelie", "Marvel's" → "marvels".
func Normalize(s string) string {
	var b strings.Builder
	space := false
	for _, r := range norm.NFD.String(strings.ToLower(s)) {
		switch {
		case unicode.Is(unicode.Mn, r), r == '\'', r == '’':
			// drop accents and apostrophes
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			if space && b.Len() > 0 {
				b.WriteByte(' ')
			}
			b.WriteRune(r)
			space = false
		case r == '&':
			if b.Len() > 0 {
				b.WriteByte(' ')
			}
			b.WriteString("and")
			space = true
		default:
			space = true
		}
	}
	return b.String()
}

// similarity is 1 - Levenshtein distance / longer length, on runes.
func similarity(a, b string) float32 {
	if a == b {
		return 1
	}
	ra, rb := []rune(a), []rune(b)
	if len(ra) == 0 || len(rb) == 0 {
		return 0
	}
	prev := make([]int, len(rb)+1)
	cur := make([]int, len(rb)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(ra); i++ {
		cur[0] = i
		for j := 1; j <= len(rb); j++ {
			cost := 1
			if ra[i-1] == rb[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev, cur = cur, prev
	}
	return 1 - float32(prev[len(rb)])/float32(max(len(ra), len(rb)))
}

var videoExt = map[string]bool{".mkv": true, ".mp4": true, ".avi": true, ".m4v": true, ".wmv": true, ".mov": true,
	".webm": true, ".ts": true, ".m2ts": true, ".mpg": true, ".mpeg": true, ".vob": true, ".flv": true, ".divx": true, ".ogm": true}

// videoFiles keeps playable video files, dropping samples and tiny extras.
func videoFiles(files []store.File) []store.File {
	var out []store.File
	for _, f := range files {
		if !videoExt[strings.ToLower(path.Ext(f.Path))] {
			continue
		}
		lp := strings.ToLower(f.Path)
		if strings.Contains(lp, "sample") || (len(files) > 1 && f.Size < minVideoSize) {
			continue
		}
		out = append(out, f)
	}
	return out
}
