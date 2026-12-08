// Package parse extracts structured information from torrent release names
// and file names: title, year, seasons/episodes, resolution, source quality,
// codec, HDR, audio, languages and release group.
//
// The approach follows PTT/RTN: a set of token detectors runs over the name,
// each claiming the span it matched, and the title is whatever comes before the
// earliest claimed token. Detectors for words that also occur in real titles
// ("Web", "Cam", "French", "DV") are "weak": they only count after a strong
// token (year, episode, resolution) so "Web.of.Lies.2016" keeps its title.
package parse

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

// Version is stored with every parse result. Bump it whenever a change to
// this package could change output for existing names; `tordex reparse`
// re-parses rows with an older version.
const Version = 1

// Result is the parsed form of a release or file name.
type Result struct {
	Title    string `json:"title"`
	Year     int    `json:"year,omitempty"`
	Seasons  []int  `json:"seasons,omitempty"`
	Episodes []int  `json:"episodes,omitempty"`
	Complete bool   `json:"complete,omitempty"` // "Complete Series" / full collection
	Date     string `json:"date,omitempty"`     // air date of a daily show, YYYY-MM-DD

	Resolution string   `json:"resolution,omitempty"` // 2160p, 1440p, 1080p, 720p, 576p, 480p, 360p
	Quality    string   `json:"quality,omitempty"`    // REMUX, BluRay, BDRip, WEB-DL, WEBRip, HDRip, HDTV, DVD, DVDRip, SCR, TC, TS, CAM
	Codec      string   `json:"codec,omitempty"`      // AVC, HEVC, AV1, VP9, XviD, DivX, MPEG-2
	BitDepth   int      `json:"bit_depth,omitempty"`  // 8, 10, 12
	HDR        []string `json:"hdr,omitempty"`        // DV, HDR10+, HDR10, HDR, HLG
	Audio      []string `json:"audio,omitempty"`      // Atmos, TrueHD, DTS-HD MA, DTS:X, DTS-HD, DTS, DDP, DD, AAC, FLAC, OPUS, MP3, LPCM
	Channels   string   `json:"channels,omitempty"`   // 2.0, 5.1, 7.1
	Languages  []string `json:"languages,omitempty"`  // ISO 639-1 codes, plus "multi" and "es-419" (Latino)
	Group      string   `json:"group,omitempty"`
	Flags      []string `json:"flags,omitempty"` // 3D, EXTENDED, PROPER, REMASTERED, REPACK, UNRATED, DC, IMAX, HC, SAMPLE
	Anime      bool     `json:"anime,omitempty"` // fansub-style name ("[Group] Title - 05")
	Container  string   `json:"container,omitempty"`
}

// IsCamQuality reports whether q is a theatre-recorded source (hidden by default).
func IsCamQuality(q string) bool {
	switch q {
	case "CAM", "TS", "TC", "SCR":
		return true
	}
	return false
}

type span struct{ start, end int }

// asciiLower lowercases A-Z only, so byte offsets match the original.
func asciiLower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + 'a' - 'A'
		}
	}
	return string(b)
}

type parser struct {
	s     string // name with extension and site prefix/suffix noise removed
	lower string // asciiLower(s); what findAll matches against
	words []int  // byte offsets where a word starts
	taken []span
	start int // where the title starts (after a leading [Group] or site tag)

	strong     int // start of the earliest strong token, or -1
	terminator int // start of the earliest token that ends the title, or len(s)
	upperName  bool
}

// Parse parses a release or file name. It never fails; fields it can't find
// are left empty. The title is empty only when nothing title-like is left.
func Parse(name string) Result {
	var r Result
	s := strings.TrimSpace(name)
	s = strings.ReplaceAll(s, "_", " ")

	if m := extRe.FindStringSubmatchIndex(s); m != nil {
		r.Container = strings.ToLower(s[m[2]:m[3]])
		s = s[:m[0]]
	}
	s = sitePrefixRe.ReplaceAllString(s, "")
	s = siteSuffixRe.ReplaceAllString(s, "")
	s = crcRe.ReplaceAllString(s, "")
	s = strings.TrimSpace(s)

	p := &parser{s: s, lower: asciiLower(s), strong: -1, terminator: len(s), upperName: isUpper(s)}
	for i := 0; i < len(s); i++ {
		if isAlnum(s[i]) && (i == 0 || !isAlnum(s[i-1])) {
			p.words = append(p.words, i)
		}
	}

	// "[SubsPlease] Title - 05 (1080p)": fansub group prefix.
	if m := animeGroupRe.FindStringSubmatchIndex(s); m != nil && !resOnlyRe.MatchString(s[m[2]:m[3]]) {
		r.Group = strings.TrimSpace(s[m[2]:m[3]])
		r.Anime = true
		p.start = m[1]
		p.take(0, m[1])
	}
	for p.start < len(s) && strings.ContainsRune(" .-", rune(s[p.start])) {
		p.start++
	}

	p.parseDate(&r)
	p.parseEpisodes(&r)
	p.parseResolution(&r)
	p.parseYear(&r)
	p.parseRest(&r)
	p.parseAnimeEpisode(&r)
	p.parseGroup(&r)

	end := p.terminator
	if end < p.start {
		end = p.start
	}
	r.Title = cleanTitle(s[p.start:end])
	if r.Title == "" && r.Year != 0 && len(r.Seasons) == 0 {
		// "1917" alone: the only year was the title.
		r.Title, r.Year = strconv.Itoa(r.Year), 0
	}

	r.Seasons = sortedUnique(r.Seasons)
	r.Episodes = sortedUnique(r.Episodes)
	return r
}

// --- span bookkeeping -------------------------------------------------------

func (p *parser) overlaps(a, b int) bool {
	for _, t := range p.taken {
		if a < t.end && b > t.start {
			return true
		}
	}
	return false
}

func (p *parser) take(a, b int) { p.taken = append(p.taken, span{a, b}) }

// terminate marks a token that ends the title.
func (p *parser) terminate(a int, strong bool) {
	if a < p.terminator && a > p.start {
		p.terminator = a
	}
	if strong && (p.strong < 0 || a < p.strong) && a > p.start {
		p.strong = a
	}
}

func isAlnum(b byte) bool {
	return b >= '0' && b <= '9' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= 0x80
}

// findAll calls fn for each match of re (compiled with ci) that starts at a
// word start, ends at a word boundary and does not overlap an already claimed
// span. fn returns true to claim the match. Submatch indexes passed to fn are
// absolute.
func (p *parser) findAll(pat *pattern, fn func(m []int) bool) {
	next := 0
	for _, at := range p.words {
		if at < next || !pat.first[p.lower[at]] {
			continue
		}
		m := pat.re.FindStringSubmatchIndex(p.lower[at:])
		if m == nil {
			continue
		}
		for i := range m {
			if m[i] >= 0 {
				m[i] += at
			}
		}
		a, b := m[0], m[1]
		if a == b || (b < len(p.s) && isAlnum(p.s[b])) || p.overlaps(a, b) {
			continue
		}
		if fn(m) {
			p.take(a, b)
		}
		next = b
	}
}

func (p *parser) sub(m []int, i int) string {
	if 2*i+1 >= len(m) || m[2*i] < 0 {
		return ""
	}
	return p.s[m[2*i]:m[2*i+1]]
}

// --- detectors --------------------------------------------------------------

var (
	extRe        = regexp.MustCompile(`(?i)\.(mkv|mp4|avi|m4v|wmv|mov|webm|flv|mpe?g|m2ts|ts|vob|iso|divx|ogm|3gp)$`)
	sitePrefixRe = regexp.MustCompile(`(?i)^(?:\[\s*)?(?:www\.)[a-z0-9-]+\.[a-z]{2,4}(?:\s*\])?\s*-?\s*|^\[[a-z0-9.-]+\.(?:com|org|net|to|cd|me|xyz|io|info|nl)\]\s*-?\s*`)
	siteSuffixRe = regexp.MustCompile(`(?i)(?:\s*\[(?:rarbg|rartv|eztv|eztvx\.to|tgx|ettv|yts(?:\.[a-z]{2,3})?|yify|1337x|glodls|torrentgalaxy\.to|PublicHD|ion10)\])+$`)
	crcRe        = regexp.MustCompile(`\s*\[[0-9A-Fa-f]{8}\]`)
	animeGroupRe = regexp.MustCompile(`^\[([^\]]{1,40})\]\s*`)
	resOnlyRe    = regexp.MustCompile(`(?i)^\s*(?:\d{3,4}[pi]|4k|uhd)\s*$`)

	// S01E01, S01E01E02, S01E01-E03, S01E01-03, S01.E01
	sxeRe = ci(`s(\d{1,3})[ .]?e(\d{1,4})((?:(?:[ .]?-[ .]?e?|[ .]?e)\d{1,4})*)`)
	// 1x01, 1x01-03
	nxnRe = ci(`(\d{1,2})x(\d{2,3})(?:[-x](\d{2,3}))?`)
	// S01-S05, S01-05, S01 - S05 (but not "S3 - 05", which is season 3 episode 5)
	seasonRangeRe = ci(`s(\d{1,2})(?:-s?|[ .]?-[ .]?s)(\d{1,2})`)
	// Season 1, Seasons 1-3, Season 1 to 4, Saison 2, Temporada 3, Staffel 1
	seasonWordRe = ci(`(?:seasons?|saison|temporada|staffel|stagione)[ .]?(\d{1,2})(?:[ .]?(?:-|to|&|and|a)[ .]?(\d{1,2}))?`)
	// S01 (season pack), S2
	seasonRe = ci(`s(\d{1,2})`)
	// E05, Ep05, Episode 5, E01-E05
	episodeRe = ci(`(?:e|ep|episode|episodio|[ée]pisode)[ .]?(\d{1,4})(?:[ .]?-[ .]?(?:e|ep)?(\d{1,4}))?`)
	// Spanish "Cap.101" = S01E01
	capRe = ci(`cap[ .]?(\d{1,2})(\d{2})`)
	// Anime absolute episode: "Title - 05", "Title - 1085v2", "Title - 01 ~ 12"
	animeEpRe = regexp.MustCompile(`\s-\s(\d{1,4})(?:v\d)?(?:\s*[-~]\s*(\d{1,4})(?:v\d)?)?(?:[^0-9a-zA-Z.]|$)`)
	// Anime batch "(01-12)"
	animeBatchRe = regexp.MustCompile(`[(\[](\d{1,3})\s*[-~]\s*(\d{1,3})[)\]]`)

	dateRe    = ci(`(19\d\d|20[0-3]\d)[ .-](0[1-9]|1[0-2])[ .-](0[1-9]|[12]\d|3[01])`)
	resRe     = ci(`(2160|1440|1080|720|576|480|360)[pi]|4k|uhd|(3840|1920|1280|720)x(2160|1080|720|576|480)`)
	yearRe    = ci(`(19\d\d|20[0-3]\d)(?:[ .]?-[ .]?(?:19\d\d|20[0-3]\d))?`)
	channelRe = ci(`([1-9])[ .]([01])(?:ch)?`)
)

// parseDate finds air dates of daily shows: "The.Daily.Show.2024.10.05".
func (p *parser) parseDate(r *Result) {
	p.findAll(dateRe, func(m []int) bool {
		if r.Date != "" || m[0] <= p.start {
			return false
		}
		r.Date = p.sub(m, 1) + "-" + p.sub(m, 2) + "-" + p.sub(m, 3)
		r.Year, _ = strconv.Atoi(p.sub(m, 1))
		p.terminate(m[0], true)
		return true
	})
}

func (p *parser) parseEpisodes(r *Result) {
	p.findAll(sxeRe, func(m []int) bool {
		season, _ := strconv.Atoi(p.sub(m, 1))
		ep, _ := strconv.Atoi(p.sub(m, 2))
		r.Seasons = append(r.Seasons, season)
		r.Episodes = append(r.Episodes, ep)
		last := ep
		for _, it := range tailRe.FindAllStringSubmatch(p.sub(m, 3), -1) {
			n, _ := strconv.Atoi(it[2])
			if strings.Contains(it[1], "-") && n > last && n-last <= 100 {
				for e := last + 1; e <= n; e++ {
					r.Episodes = append(r.Episodes, e)
				}
			} else {
				r.Episodes = append(r.Episodes, n)
			}
			last = n
		}
		p.terminate(m[0], true)
		return true
	})
	p.findAll(nxnRe, func(m []int) bool {
		season, _ := strconv.Atoi(p.sub(m, 1))
		from, _ := strconv.Atoi(p.sub(m, 2))
		to := from
		if v := p.sub(m, 3); v != "" {
			to, _ = strconv.Atoi(v)
		}
		r.Seasons = append(r.Seasons, season)
		r.Episodes = append(r.Episodes, rangeInts(from, to)...)
		p.terminate(m[0], true)
		return true
	})
	p.findAll(seasonRangeRe, func(m []int) bool {
		a, _ := strconv.Atoi(p.sub(m, 1))
		b, _ := strconv.Atoi(p.sub(m, 2))
		if b < a {
			return false
		}
		r.Seasons = append(r.Seasons, rangeInts(a, b)...)
		p.terminate(m[0], true)
		return true
	})
	p.findAll(seasonWordRe, func(m []int) bool {
		a, _ := strconv.Atoi(p.sub(m, 1))
		b := a
		if v := p.sub(m, 2); v != "" {
			b, _ = strconv.Atoi(v)
		}
		if b < a {
			b = a
		}
		r.Seasons = append(r.Seasons, rangeInts(a, b)...)
		p.terminate(m[0], true)
		return true
	})
	p.findAll(seasonRe, func(m []int) bool {
		n, _ := strconv.Atoi(p.sub(m, 1))
		r.Seasons = append(r.Seasons, n)
		p.terminate(m[0], true)
		return true
	})
	p.findAll(capRe, func(m []int) bool {
		s, _ := strconv.Atoi(p.sub(m, 1))
		e, _ := strconv.Atoi(p.sub(m, 2))
		r.Seasons = append(r.Seasons, s)
		r.Episodes = append(r.Episodes, e)
		p.terminate(m[0], true)
		return true
	})
	if len(r.Episodes) == 0 {
		p.findAll(episodeRe, func(m []int) bool {
			a, _ := strconv.Atoi(p.sub(m, 1))
			b := a
			if v := p.sub(m, 2); v != "" {
				b, _ = strconv.Atoi(v)
			}
			r.Episodes = append(r.Episodes, rangeInts(a, b)...)
			p.terminate(m[0], true)
			return true
		})
	}
}

var tailRe = regexp.MustCompile(`(?i)([ .]?-[ .]?e?|[ .]?e)(\d{1,4})`)

func (p *parser) parseResolution(r *Result) {
	p.findAll(resRe, func(m []int) bool {
		if r.Resolution != "" {
			return true
		}
		tok := strings.ToLower(p.s[m[0]:m[1]])
		switch {
		case tok == "4k" || tok == "uhd":
			if m[0] <= p.start {
				return false
			}
			r.Resolution = "2160p"
		case p.sub(m, 3) != "":
			r.Resolution = p.sub(m, 3) + "p"
		default:
			r.Resolution = p.sub(m, 1) + "p"
		}
		p.terminate(m[0], true)
		return true
	})
}

func (p *parser) parseYear(r *Result) {
	type cand struct{ m []int }
	var cands []cand
	p.findAll(yearRe, func(m []int) bool {
		cands = append(cands, cand{slices.Clone(m)})
		return false // claimed below, once one is chosen
	})
	// Skip a year at the very start: it is part of the title ("1917.2019",
	// "2001.A.Space.Odyssey.1968"). Prefer the last candidate before the
	// first other token ("Death.Race.2000.1975.1080p" → 1975).
	limit := p.terminator
	var pick []int
	for _, c := range cands {
		if c.m[0] <= p.start {
			continue
		}
		if c.m[0] < limit || pick == nil {
			pick = c.m
		}
	}
	if pick == nil {
		return
	}
	r.Year, _ = strconv.Atoi(p.s[pick[2]:pick[3]])
	p.take(pick[0], pick[1])
	p.terminate(pick[0], true)
}

// token is one tag detector in parseRest.
type token struct {
	re    *pattern
	weak  bool // only counts after a strong token (see package doc)
	apply func(r *Result, p *parser, m []int)
}

var tokens = []token{
	// Source / quality. Order matters: specific before generic.
	{re: ci(`(?:hd[ .-]?)?cam(?:[ .-]?rip)?|hqcam`), weak: true, apply: quality("CAM")},
	{re: ci(`(?:hd[ .-]?)?(?:telesync|ts(?:[ .-]?rip)?)|pdvd|predvd(?:rip)?`), weak: true, apply: quality("TS")},
	{re: ci(`(?:hd[ .-]?)?(?:telecine|tc)`), weak: true, apply: quality("TC")},
	{re: ci(`(?:dvd[ .-]?)?(?:screener|scr)`), weak: true, apply: quality("SCR")},
	{re: ci(`(?:bd|blu[ .-]?ray|uhd)?[ .-]?remux`), apply: quality("REMUX")},
	{re: ci(`b[dr][ .-]?rip`), apply: quality("BDRip")},
	{re: ci(`(?:uhd[ .-]?)?blu[ .-]?ray|bd(?:25|50|66|100)|complete[ .-]bluray|bdmv`), apply: quality("BluRay")},
	{re: ci(`web[ .-]?dl|webdl|web[ .-]?hd|amzn[ .-]?web|itunes[ .-]?hd`), apply: quality("WEB-DL")},
	{re: ci(`web[ .-]?rip|webrip`), apply: quality("WEBRip")},
	{re: ci(`web`), weak: true, apply: quality("WEB-DL")},
	{re: ci(`hd[ .-]?rip`), apply: quality("HDRip")},
	{re: ci(`hdtv(?:[ .-]?rip)?|pdtv|sdtv|dsr(?:ip)?|tvrip|satrip`), apply: quality("HDTV")},
	{re: ci(`dvd[ .-]?rip|dvd[ .-]?mux`), apply: quality("DVDRip")},
	{re: ci(`dvd(?:[ .-]?(?:5|9|r|full))?|pal[ .-]dvd|ntsc[ .-]dvd`), apply: quality("DVD")},

	// Codec and bit depth.
	{re: ci(`[xh][ .]?265|hevc`), apply: codec("HEVC")},
	{re: ci(`[xh][ .]?264|avc`), apply: codec("AVC")},
	{re: ci(`av1`), apply: codec("AV1")},
	{re: ci(`vp9`), apply: codec("VP9")},
	{re: ci(`xvid`), apply: codec("XviD")},
	{re: ci(`divx`), apply: codec("DivX")},
	{re: ci(`mpeg[ .-]?2`), apply: codec("MPEG-2")},
	{re: ci(`(8|10|12)[ .-]?bits?`), apply: func(r *Result, p *parser, m []int) {
		r.BitDepth, _ = strconv.Atoi(p.sub(m, 1))
	}},
	{re: ci(`hi10p?`), apply: func(r *Result, _ *parser, _ []int) { r.BitDepth = 10 }},

	// HDR.
	{re: ci(`dolby[ .-]?vision|dovi`), apply: hdr("DV")},
	{re: ci(`dv`), weak: true, apply: hdr("DV")},
	{re: ci(`hdr10(?:\+|[ .-]?plus)`), apply: hdr("HDR10+")},
	{re: ci(`hdr10`), apply: hdr("HDR10")},
	{re: ci(`hdr`), weak: true, apply: hdr("HDR")},
	{re: ci(`hlg`), apply: hdr("HLG")},
	{re: ci(`sdr`), apply: func(*Result, *parser, []int) {}},

	// Audio. Optional glued channels: DDP5.1, AAC2.0, DD+7.1.
	{re: ci(`atmos`), apply: audio("Atmos")},
	{re: ci(`true[ .-]?hd(?:[ .]?([1-9])[ .]([01]))?`), apply: audio("TrueHD")},
	{re: ci(`dts[ .-]?hd[ .-]?ma(?:[ .]?([1-9])[ .]([01]))?`), apply: audio("DTS-HD MA")},
	{re: ci(`dts[ .:-]?x`), apply: audio("DTS:X")},
	{re: ci(`dts[ .-]?hd(?:[ .-]?hra)?(?:[ .]?([1-9])[ .]([01]))?`), apply: audio("DTS-HD")},
	{re: ci(`dts(?:[ .-]?es)?(?:[ .]?([1-9])[ .]([01]))?`), apply: audio("DTS")},
	{re: ci(`(?:ddp|dd\+|e-?ac-?3|dolby[ .]digital[ .]plus)(?:[ .]?([1-9])[ .]([01]))?`), apply: audio("DDP")},
	{re: ci(`(?:dd|ac-?3|dolby[ .]digital)(?:[ .]?([1-9])[ .]([01]))?`), apply: audio("DD")},
	{re: ci(`(?:he-?)?aac(?:[ .-]?lc)?(?:[ .]?([1-9])[ .]([01]))?`), apply: audio("AAC")},
	{re: ci(`flac(?:[ .]?([1-9])[ .]([01]))?`), apply: audio("FLAC")},
	{re: ci(`opus(?:[ .]?([1-9])[ .]([01]))?`), apply: audio("OPUS")},
	{re: ci(`mp3`), apply: audio("MP3")},
	{re: ci(`l?pcm(?:[ .]?([1-9])[ .]([01]))?`), apply: audio("LPCM")},

	// Edition / release flags.
	{re: ci(`3d|h[ .-]?sbs|half[ .-]?sbs|h[ .-]?ou`), apply: flag("3D")},
	{re: ci(`extended(?:[ .-]?(?:cut|edition))?`), apply: flag("EXTENDED")},
	{re: ci(`uncut|unrated`), apply: flag("UNRATED")},
	{re: ci(`remastered|4k[ .-]remaster`), apply: flag("REMASTERED")},
	{re: ci(`directors?[ .'-]?s?[ .-]?cut|dc`), weak: true, apply: flag("DC")},
	{re: ci(`imax`), apply: flag("IMAX")},
	{re: ci(`proper|real[ .-]proper`), apply: flag("PROPER")},
	{re: ci(`repack|rerip`), apply: flag("REPACK")},
	{re: ci(`hc|hardsub(?:bed|s)?|kor[ .-]?sub`), weak: true, apply: flag("HC")},
	{re: ci(`sample`), weak: true, apply: flag("SAMPLE")},
	{re: ci(`complete(?:[ .-]?(?:series|collection|season))?|integrale|int[ée]grale`), apply: func(r *Result, _ *parser, _ []int) { r.Complete = true }},
	// Streaming service tags: not stored, but they end the title.
	{re: ci(`amzn|nf|dsnp|hmax|atvp|hulu|pcok|pmtp|max|stan|cr|funi|it|ip`), weak: true, apply: func(*Result, *parser, []int) {}},
	{re: ci(`internal|limited|readnfo|nfofix|subbed|dubbed|multi[ .-]?subs?|eng[ .-]?subs?|esubs?`), apply: func(*Result, *parser, []int) {}},
}

func quality(q string) func(*Result, *parser, []int) {
	return func(r *Result, _ *parser, _ []int) {
		if r.Quality == "" || qualityRank[q] > qualityRank[r.Quality] {
			r.Quality = q
		}
	}
}

// qualityRank resolves names with two source tags ("BluRay REMUX", "HDCAM
// ... WEB"): the more specific or the worse-for-the-viewer one wins.
var qualityRank = map[string]int{
	"DVD": 1, "HDTV": 2, "DVDRip": 2, "HDRip": 3, "WEBRip": 4, "WEB-DL": 5, "BDRip": 5, "BluRay": 6, "REMUX": 7,
	"SCR": 10, "TC": 11, "TS": 12, "CAM": 13,
}

func codec(c string) func(*Result, *parser, []int) {
	return func(r *Result, _ *parser, _ []int) {
		if r.Codec == "" {
			r.Codec = c
		}
	}
}

func hdr(h string) func(*Result, *parser, []int) {
	return func(r *Result, _ *parser, _ []int) { r.HDR = appendUnique(r.HDR, h) }
}

func flag(f string) func(*Result, *parser, []int) {
	return func(r *Result, _ *parser, _ []int) { r.Flags = appendUnique(r.Flags, f) }
}

func audio(a string) func(*Result, *parser, []int) {
	return func(r *Result, p *parser, m []int) {
		r.Audio = appendUnique(r.Audio, a)
		if ch := p.sub(m, 1); ch != "" && r.Channels == "" {
			r.Channels = ch + "." + p.sub(m, 2)
		}
	}
}

// languages: pattern → codes. Release-only tags (MULTi, VOSTFR, TRUEFRENCH)
// are never title words, so they're strong.
var languages = []struct {
	re     *pattern
	codes  []string
	strong bool
}{
	{ci(`multi(?:[ .-]?(?:lang(?:uage)?s?|audio))?|multi[ .-]?vf2?`), []string{"multi"}, true},
	{ci(`dual[ .-]?audio`), []string{"multi"}, true},
	{ci(`dual`), []string{"multi"}, false},
	{ci(`truefrench|vff|vfq|vfi|vf2|vf|vostfr|subfrench|french|fran[cç]ais|fre|fra`), []string{"fr"}, false},
	{ci(`german|deutsch|ger|deu`), []string{"de"}, false},
	{ci(`ita(?:lian)?|italiano`), []string{"it"}, false},
	{ci(`latino|lat|spanish[ .-]latin(?:o|oamerica)?`), []string{"es-419"}, false},
	{ci(`spanish|espa[nñ]ol|castellano|esp|spa`), []string{"es"}, false},
	{ci(`portuguese|portugu[eê]s|pt[ .-]?br|dublado|por`), []string{"pt"}, false},
	{ci(`rus(?:sian)?`), []string{"ru"}, false},
	{ci(`ukr(?:ainian)?`), []string{"uk"}, false},
	{ci(`pol(?:ish)?|pl(?:[ .-]?dub)?|lektor[ .-]?pl`), []string{"pl"}, false},
	{ci(`dutch|nl|flemish`), []string{"nl"}, false},
	{ci(`hindi|hin`), []string{"hi"}, false},
	{ci(`tamil|tam`), []string{"ta"}, false},
	{ci(`telugu|tel`), []string{"te"}, false},
	{ci(`malayalam|mal`), []string{"ml"}, false},
	{ci(`kannada|kan`), []string{"kn"}, false},
	{ci(`japanese|jap|jpn`), []string{"ja"}, false},
	{ci(`korean|kor`), []string{"ko"}, false},
	{ci(`chinese|mandarin|cantonese|chi|chs|cht`), []string{"zh"}, false},
	{ci(`swedish|swe`), []string{"sv"}, false},
	{ci(`danish|dan`), []string{"da"}, false},
	{ci(`norwegian|nor`), []string{"no"}, false},
	{ci(`finnish|fin`), []string{"fi"}, false},
	{ci(`nordic`), []string{"sv", "da", "no", "fi"}, false},
	{ci(`czech|cz|cze`), []string{"cs"}, false},
	{ci(`hungarian|hun`), []string{"hu"}, false},
	{ci(`turkish|tur`), []string{"tr"}, false},
	{ci(`greek|gre`), []string{"el"}, false},
	{ci(`arabic|ara`), []string{"ar"}, false},
	{ci(`hebrew|heb`), []string{"he"}, false},
	{ci(`thai`), []string{"th"}, false},
	{ci(`vietnamese|vie`), []string{"vi"}, false},
	{ci(`english|eng`), []string{"en"}, false},
}

func (p *parser) parseRest(r *Result) {
	// A weak token counts after the first strong token, or anywhere after the
	// title start when there is no strong token at all.
	weakOK := func(a int, upper bool) bool {
		if a <= p.start {
			return false
		}
		if p.strong >= 0 {
			return a >= p.strong || (upper && !p.upperName)
		}
		return true
	}
	for _, t := range tokens {
		p.findAll(t.re, func(m []int) bool {
			if t.weak && !weakOK(m[0], isUpper(p.s[m[0]:m[1]])) {
				return false
			}
			if m[0] <= p.start {
				return false
			}
			t.apply(r, p, m)
			p.terminate(m[0], false)
			return true
		})
	}
	for _, l := range languages {
		p.findAll(l.re, func(m []int) bool {
			tok := p.s[m[0]:m[1]]
			// Short codes ("ITA", "GER") only when written in capitals,
			// otherwise "Tel" or "Mal" in a title would count.
			if len(tok) <= 3 && !isUpper(tok) {
				return false
			}
			upper := isUpper(tok) && len(tok) > 1
			if !(l.strong && m[0] > p.start) && !weakOK(m[0], upper) {
				return false
			}
			for _, c := range l.codes {
				r.Languages = appendUnique(r.Languages, c)
			}
			p.terminate(m[0], false)
			return true
		})
	}
	// Channels written on their own: "5.1", "[7.1]", "2.0ch".
	if r.Channels == "" {
		p.findAll(channelRe, func(m []int) bool {
			if p.strong < 0 || m[0] < p.strong {
				return false
			}
			r.Channels = p.sub(m, 1) + "." + p.sub(m, 2)
			p.terminate(m[0], false)
			return true
		})
	}
}

func (p *parser) parseAnimeEpisode(r *Result) {
	if len(r.Episodes) > 0 {
		return
	}
	if m := animeEpRe.FindStringSubmatchIndex(p.s); m != nil && m[0] >= p.start && !p.overlaps(m[2], m[3]) {
		a, _ := strconv.Atoi(p.s[m[2]:m[3]])
		b := a
		if m[4] >= 0 {
			b, _ = strconv.Atoi(p.s[m[4]:m[5]])
		}
		yearLike := a >= 1900 && a <= 2039 && m[4] < 0
		if r.Anime || !yearLike {
			if yearLike && r.Year == 0 {
				// "[Group] Title - 2023" is far more likely a year than episode 2023.
				r.Year = a
			} else {
				r.Episodes = append(r.Episodes, rangeInts(a, b)...)
			}
			p.take(m[0], m[1])
			p.terminate(m[0], true)
			r.Anime = r.Anime || len(r.Seasons) == 0
			return
		}
	}
	if r.Anime {
		if m := animeBatchRe.FindStringSubmatchIndex(p.s); m != nil && !p.overlaps(m[0], m[1]) {
			a, _ := strconv.Atoi(p.s[m[2]:m[3]])
			b, _ := strconv.Atoi(p.s[m[4]:m[5]])
			if b > a {
				r.Episodes = append(r.Episodes, rangeInts(a, b)...)
				p.take(m[0], m[1])
				p.terminate(m[0], true)
			}
		}
	}
}

var (
	groupRe       = regexp.MustCompile(`-\s?([A-Za-z0-9][A-Za-z0-9_@&]*(?:\.[A-Za-z]{2,})?)\s*(?:\[[^\]]*\]\s*)*$`)
	bracketTailRe = regexp.MustCompile(`\[([^\]\s]{2,30})\]\s*$`)
	groupBlock    = map[string]bool{"dl": true, "hd": true, "ma": true, "x": true, "rip": true, "sub": true, "subs": true, "dub": true, "audio": true}
)

func (p *parser) parseGroup(r *Result) {
	if r.Group != "" {
		return
	}
	if m := groupRe.FindStringSubmatchIndex(p.s); m != nil {
		g := p.s[m[2]:m[3]]
		_, numErr := strconv.Atoi(g)
		if !p.overlaps(m[2], m[3]) && !groupBlock[strings.ToLower(g)] && numErr != nil && m[0] > p.start {
			r.Group = g
			p.terminate(m[0], false)
			return
		}
	}
	if m := bracketTailRe.FindStringSubmatchIndex(p.s); m != nil && !p.overlaps(m[2], m[3]) && p.strong >= 0 && m[0] > p.strong {
		r.Group = p.s[m[2]:m[3]]
	}
}

// --- helpers ----------------------------------------------------------------

var (
	titleTrimRe = regexp.MustCompile(`[\s\-\[\(\{:.,+~]+$`)
	emptyBrRe   = regexp.MustCompile(`[\[\(\{]\s*[\]\)\}]`)
	acronymRe   = regexp.MustCompile(`^(?:[A-Za-z]\.){2,}[A-Za-z]?$`)
)

// cleanTitle turns the raw title region into words: dots and underscores
// become spaces (when used as separators) and dotted acronyms are joined
// ("S.W.A.T" → "SWAT", "Agents.of.S.H.I.E.L.D" → "Agents of SHIELD").
func cleanTitle(t string) string {
	t = emptyBrRe.ReplaceAllString(t, "")
	var words []string
	if strings.Count(t, ".") > strings.Count(t, " ") {
		// Dot-separated: merge runs of single letters.
		var run strings.Builder
		flush := func() {
			if run.Len() > 0 {
				words = append(words, run.String())
				run.Reset()
			}
		}
		parts := strings.FieldsFunc(t, func(c rune) bool { return c == '.' || c == ' ' })
		for i, w := range parts {
			single := len(w) == 1 && isAlnum(w[0]) && !(w[0] >= '0' && w[0] <= '9')
			nextSingle := i+1 < len(parts) && len(parts[i+1]) == 1
			if single && (run.Len() > 0 || nextSingle) {
				run.WriteString(w)
				continue
			}
			flush()
			words = append(words, w)
		}
		flush()
	} else {
		for _, w := range strings.Fields(t) {
			if acronymRe.MatchString(strings.TrimSuffix(w, ".") + ".") {
				w = strings.ReplaceAll(w, ".", "")
			}
			words = append(words, w)
		}
	}
	t = strings.Join(words, " ")
	t = titleTrimRe.ReplaceAllString(t, "")
	t = strings.TrimLeft(t, " -[({.")
	return strings.TrimSpace(t)
}

func isUpper(s string) bool {
	has := false
	for _, c := range s {
		if unicode.IsLower(c) {
			return false
		}
		if unicode.IsUpper(c) {
			has = true
		}
	}
	return has
}

func appendUnique(s []string, v string) []string {
	if slices.Contains(s, v) {
		return s
	}
	return append(s, v)
}

func rangeInts(a, b int) []int {
	if b < a || b-a > 2000 {
		return []int{a}
	}
	out := make([]int, 0, b-a+1)
	for i := a; i <= b; i++ {
		out = append(out, i)
	}
	return out
}

func sortedUnique(s []int) []int {
	if len(s) == 0 {
		return nil
	}
	slices.Sort(s)
	return slices.Compact(s)
}
