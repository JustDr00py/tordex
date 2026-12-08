// Package rank filters and orders stream candidates (TDD §6). It is pure:
// no I/O, deterministic for equal inputs.
package rank

import (
	"cmp"
	"math"
	"slices"

	"github.com/tordex/tordex/internal/parse"
	"github.com/tordex/tordex/internal/store"
)

// Options are the user's preferences (from the addon config).
type Options struct {
	Resolutions []string // allowed resolution buckets; empty = all
	ShowCam     bool
	Sort        string   // "quality" (default), "seeders", "size"
	Langs       []string // preferred languages, ranked first
	Max         int      // 0 = no limit
}

// MinConfidence hides weak matches from users; they stay in the DB for
// reparse to reconsider.
const MinConfidence = 0.5

// Bucket maps a resolution to its filter bucket: 2160p, 1440p, 1080p, 720p
// or SD (576p and below, and unknown).
func Bucket(res string) string {
	switch res {
	case "2160p", "1440p", "1080p", "720p":
		return res
	}
	return "SD"
}

var bucketRank = map[string]int{"2160p": 5, "1440p": 4, "1080p": 3, "720p": 2, "SD": 1}

// qualityRank orders sources; CAM-like sources rank lowest.
var qualityRank = map[string]int{
	"REMUX": 9, "BluRay": 8, "WEB-DL": 7, "BDRip": 6, "WEBRip": 5, "HDRip": 4,
	"HDTV": 3, "DVDRip": 3, "DVD": 2, "": 1, "SCR": 0, "TC": 0, "TS": 0, "CAM": 0,
}

// Rank filters, de-duplicates and sorts candidates, returning at most
// o.Max. The input slice is not modified.
func Rank(cands []store.Candidate, o Options) []store.Candidate {
	type key struct {
		h   store.InfoHash
		idx int
	}
	seen := map[key]bool{}
	out := make([]store.Candidate, 0, len(cands))
	for _, c := range cands {
		k := key{c.InfoHash, c.FileIdx}
		if seen[k] || c.Confidence < MinConfidence {
			continue
		}
		if !o.ShowCam && parse.IsCamQuality(c.Parsed.Quality) {
			continue
		}
		if len(o.Resolutions) > 0 && !slices.Contains(o.Resolutions, Bucket(c.Parsed.Resolution)) {
			continue
		}
		seen[k] = true
		out = append(out, c)
	}
	slices.SortStableFunc(out, func(a, b store.Candidate) int {
		if len(o.Langs) > 0 {
			if c := cmp.Compare(langMatch(b, o.Langs), langMatch(a, o.Langs)); c != 0 {
				return c
			}
		}
		var c int
		switch o.Sort {
		case "seeders":
			c = cmp.Or(cmp.Compare(seeders(b), seeders(a)), byQuality(a, b))
		case "size":
			c = cmp.Or(cmp.Compare(VideoSize(b), VideoSize(a)), byQuality(a, b))
		default:
			c = byQuality(a, b)
		}
		return cmp.Or(c, cmp.Compare(a.InfoHash.String(), b.InfoHash.String()), cmp.Compare(a.FileIdx, b.FileIdx))
	})
	if o.Max > 0 && len(out) > o.Max {
		out = out[:o.Max]
	}
	return out
}

// byQuality: resolution, then source quality, then seeders on a log scale
// (so 900 vs 1000 seeders is a tie broken by size), then size.
func byQuality(a, b store.Candidate) int {
	return cmp.Or(
		cmp.Compare(bucketRank[Bucket(b.Parsed.Resolution)], bucketRank[Bucket(a.Parsed.Resolution)]),
		cmp.Compare(qualityRank[b.Parsed.Quality], qualityRank[a.Parsed.Quality]),
		cmp.Compare(logSeeders(b), logSeeders(a)),
		cmp.Compare(VideoSize(b), VideoSize(a)),
	)
}

func seeders(c store.Candidate) int {
	if c.Seeders == nil {
		return -1
	}
	return *c.Seeders
}

func logSeeders(c store.Candidate) int {
	s := seeders(c)
	if s <= 0 {
		return s
	}
	return int(math.Log2(float64(s)))
}

// VideoSize is the file size for a file match, else the torrent size.
func VideoSize(c store.Candidate) int64 {
	if c.FileSize > 0 {
		return c.FileSize
	}
	return c.Size
}

// langMatch is 2 for a preferred language, 1 for a multi-audio release,
// 0 otherwise.
func langMatch(c store.Candidate, prefs []string) int {
	best := 0
	for _, l := range c.Parsed.Languages {
		if slices.Contains(prefs, l) {
			return 2
		}
		if l == "multi" {
			best = 1
		}
	}
	return best
}
