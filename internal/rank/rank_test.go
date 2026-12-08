package rank

import (
	"testing"

	"github.com/tordex/tordex/internal/store"
)

func cand(id byte, res, q string, seeders int, size int64, langs ...string) store.Candidate {
	c := store.Candidate{FileIdx: -1, Confidence: 0.9, Size: size, Parsed: store.Parsed{Resolution: res, Quality: q, Languages: langs}}
	c.InfoHash[0] = id
	if seeders >= 0 {
		c.Seeders = &seeders
	}
	return c
}

func ids(cs []store.Candidate) string {
	var s []byte
	for _, c := range cs {
		s = append(s, '0'+c.InfoHash[0])
	}
	return string(s)
}

func TestRank(t *testing.T) {
	const gb = 1 << 30
	base := []store.Candidate{
		cand(1, "1080p", "WEB-DL", 500, 4*gb),
		cand(2, "2160p", "WEB-DL", 50, 20*gb),
		cand(3, "1080p", "REMUX", 20, 30*gb),
		cand(4, "720p", "HDTV", 900, 1*gb, "fr"),
		cand(5, "1080p", "CAM", 3000, 2*gb),
		cand(6, "1080p", "WEB-DL", 510, 5*gb), // same log2 seeders as 1 → bigger wins
		cand(7, "", "", -1, 0, "multi"),
	}
	weak := cand(8, "2160p", "REMUX", 99, 60*gb)
	weak.Confidence = 0.4
	dup := base[0]

	tests := []struct {
		name string
		o    Options
		want string
	}{
		{"quality (default)", Options{}, "236147"},
		{"seeders", Options{Sort: "seeders"}, "461237"},
		{"size", Options{Sort: "size"}, "326147"},
		{"resolution filter", Options{Resolutions: []string{"1080p", "SD"}}, "3617"},
		{"show cam", Options{ShowCam: true}, "2361547"},
		{"preferred language, multi next", Options{Langs: []string{"fr"}}, "472361"},
		{"max", Options{Max: 2}, "23"},
	}
	for _, tt := range tests {
		got := ids(Rank(append(append([]store.Candidate{}, base...), weak, dup), tt.o))
		if got != tt.want {
			t.Errorf("%s: got %s, want %s", tt.name, got, tt.want)
		}
	}
}

func TestBucket(t *testing.T) {
	for in, want := range map[string]string{"2160p": "2160p", "1080p": "1080p", "576p": "SD", "480p": "SD", "": "SD"} {
		if Bucket(in) != want {
			t.Errorf("Bucket(%q) = %q", in, Bucket(in))
		}
	}
}
