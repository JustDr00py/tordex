package dht

import (
	"path"
	"strings"

	"github.com/tordex/tordex/internal/parse"
	"github.com/tordex/tordex/internal/store"
)

// Junk filter limits (TDD §7).
const (
	MaxFiles         = 2000
	MinMovieVideo    = 100 << 20
	MinEpisodeVideo  = 50 << 20
	maxJunkByteShare = 0.5
)

var videoExt = map[string]bool{
	".mkv": true, ".mp4": true, ".avi": true, ".m4v": true, ".ts": true, ".m2ts": true,
	".wmv": true, ".mov": true, ".webm": true, ".mpg": true, ".mpeg": true, ".flv": true,
}

// junkExt are software, archives and disk images: rarely streamable video.
var junkExt = map[string]bool{
	".exe": true, ".msi": true, ".zip": true, ".rar": true, ".7z": true, ".iso": true,
	".dmg": true, ".apk": true, ".bin": true, ".img": true, ".pkg": true, ".deb": true,
}

// Keep decides whether a DHT torrent is worth storing. Expect most of the
// DHT (software, music, books, games, ...) to be dropped. reason names the
// rule that rejected it ("" when kept).
func Keep(name string, files []store.File) (ok bool, reason string) {
	if len(files) > MaxFiles {
		return false, "too_many_files"
	}
	var total, junk, largestVideo int64
	for _, f := range files {
		ext := strings.ToLower(path.Ext(f.Path))
		total += f.Size
		if junkExt[ext] {
			junk += f.Size
		}
		if videoExt[ext] && !isSample(f.Path) {
			largestVideo = max(largestVideo, f.Size)
		}
	}
	if total > 0 && float64(junk)/float64(total) > maxJunkByteShare {
		return false, "software_or_archive"
	}
	if largestVideo == 0 {
		return false, "no_video"
	}
	p := parse.Parse(name)
	if !hasTitle(p.Title) {
		return false, "no_title"
	}
	minVideo := int64(MinMovieVideo)
	if len(p.Seasons) > 0 || len(p.Episodes) > 0 || p.Date != "" {
		minVideo = MinEpisodeVideo
	}
	if largestVideo < minVideo {
		return false, "small_video"
	}
	return true, ""
}

func isSample(p string) bool {
	b := strings.ToLower(path.Base(p))
	return strings.Contains(b, "sample") || strings.Contains(strings.ToLower(p), "/sample/")
}

// hasTitle rejects empty titles and the parser's fallback when a name is
// only tags ("1080p", "S01E02", "x264"): a title that parses as a tag.
// Number titles ("1917", "2012") are kept.
func hasTitle(title string) bool {
	if title == "" {
		return false
	}
	t := parse.Parse(title)
	return t.Resolution == "" && t.Codec == "" && t.Quality == "" && len(t.Seasons) == 0 && len(t.Episodes) == 0
}
