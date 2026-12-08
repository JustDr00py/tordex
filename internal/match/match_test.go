package match

import (
	"fmt"
	"testing"
	"time"

	"github.com/tordex/tordex/internal/meta"
	"github.com/tordex/tordex/internal/parse"
	"github.com/tordex/tordex/internal/store"
)

const gb = 1 << 30

func movie(id, name string, year int, aliases ...string) *meta.Title {
	return &meta.Title{IMDbID: id, Kind: meta.KindMovie, Name: name, Year: year, Aliases: aliases}
}

// series builds a title with the given episode count per season (index 0 = season 1).
func series(id, name string, year int, perSeason ...int) *meta.Title {
	t := &meta.Title{IMDbID: id, Kind: meta.KindSeries, Name: name, Year: year}
	day := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	for s, n := range perSeason {
		for e := 1; e <= n; e++ {
			t.Episodes = append(t.Episodes, meta.Episode{Season: s + 1, Episode: e, Released: day})
			day = day.AddDate(0, 0, 7)
		}
	}
	return t
}

func in(name string, hinted bool, files ...store.File) Input {
	return Input{Name: name, Parsed: parse.Parse(name), Files: files, Hinted: hinted}
}

// rows renders matches compactly: "idx:S1E2@0.95", "idx:S1@0.80", "idx:movie@1.00".
func rows(ms []store.Match) []string {
	var out []string
	for _, m := range ms {
		what := "movie"
		if m.Season != nil {
			what = fmt.Sprintf("S%d", *m.Season)
			if m.Episode != nil {
				what += fmt.Sprintf("E%d", *m.Episode)
			}
		}
		out = append(out, fmt.Sprintf("%d:%s@%.2f", m.FileIdx, what, m.Confidence))
	}
	return out
}

func TestScore(t *testing.T) {
	dune2 := movie("tt15239678", "Dune: Part Two", 2024)
	dune := movie("tt1160419", "Dune", 2021)
	amelie := movie("tt0211915", "Amélie", 2001, "Le Fabuleux Destin d'Amélie Poulain")
	office := series("tt0386676", "The Office", 2005, 6, 22)
	bb := series("tt0903747", "Breaking Bad", 2008, 7, 13, 13, 13, 16)
	anime := series("tt9", "Some Anime", 2019, 3, 3)
	daily := series("tt8", "The Daily Show", 1996, 10)
	daily.Episodes[2].Released = time.Date(2024, 10, 5, 0, 0, 0, 0, time.UTC)

	tests := []struct {
		name  string
		in    Input
		title *meta.Title
		want  []string
	}{
		{"movie, files unknown", in("Dune.Part.Two.2024.2160p.WEB-DL.DDP5.1.Atmos.DV.HDR.H.265-FLUX", false), dune2,
			[]string{"-1:movie@1.00"}},
		{"movie via alias, accents", in("Le.Fabuleux.Destin.d.Amelie.Poulain.2001.1080p.BluRay.x264", false), amelie,
			[]string{"-1:movie@1.00"}},
		{"remake year mismatch", in("Dune.1984.1080p.BluRay.x264-GRP", false), dune, nil},
		{"remake year mismatch, even hinted", in("Dune.1984.1080p.BluRay.x264-GRP", true), dune, nil},
		{"no year: small penalty", in("Dune.1080p.BluRay.x264-GRP", false), dune, []string{"-1:movie@0.95"}},
		{"different title", in("Dunkirk.2017.1080p.BluRay.x264", false), dune, nil},
		{"hinted junk", in("Totally.Unrelated.Film.2021.1080p", true), dune, nil},
		{"episode is not a movie", in("Dune.Prophecy.S01E01.2024.1080p", false), dune, nil},
		{"movie with extras: largest file",
			in("Dune.2021.1080p.BluRay.x264-GRP", false,
				store.File{Idx: 0, Path: "Dune/Featurettes/Making.Of.mkv", Size: gb / 2},
				store.File{Idx: 1, Path: "Dune/Main.Feature.mkv", Size: 8 * gb},
				store.File{Idx: 2, Path: "Dune/Sample/dune-sample.mkv", Size: 50 << 20},
				store.File{Idx: 3, Path: "Dune/Dune.nfo", Size: 1000}),
			dune, []string{"1:movie@0.90"}},
		{"collection: file named for the movie",
			in("Dune.Collection.1080p.BluRay.x264", true,
				store.File{Idx: 0, Path: "Dune.2021.1080p.BluRay.x264.mkv", Size: 9 * gb},
				store.File{Idx: 1, Path: "Dune.Part.Two.2024.1080p.BluRay.x264.mkv", Size: 10 * gb}),
			dune2, []string{"1:movie@1.00"}},
		{"collection: no file for the movie",
			in("Dune.Collection.1080p", true,
				store.File{Idx: 0, Path: "Arrival.2016.mkv", Size: 8 * gb},
				store.File{Idx: 1, Path: "Sicario.2015.mkv", Size: 8 * gb}),
			dune, nil},
		{"episode, files unknown", in("Breaking.Bad.S05E14.Ozymandias.1080p.BluRay.x264-ROVERS", false), bb,
			[]string{"-1:S5E14@0.95"}},
		{"episode not in Cinemeta yet", in("Breaking.Bad.S06E01.1080p.WEB.x264", false), bb, []string{"-1:S6E1@0.66"}},
		{"multi-episode single file", in("The.Office.US.S02E01E02.720p.WEB-DL", false,
			store.File{Idx: 0, Path: "The.Office.US.S02E01E02.720p.WEB-DL.mkv", Size: gb}), office,
			[]string{"0:S2E1@0.85", "0:S2E2@0.85"}},
		{"season pack with files", in("Breaking.Bad.S01.1080p.BluRay.x264-ROVERS", false,
			store.File{Idx: 0, Path: "Breaking.Bad.S01.1080p/Breaking.Bad.S01E01.1080p.mkv", Size: 2 * gb},
			store.File{Idx: 1, Path: "Breaking.Bad.S01.1080p/Breaking.Bad.S01E02.1080p.mkv", Size: 2 * gb},
			store.File{Idx: 2, Path: "Breaking.Bad.S01.1080p/Sample/sample.mkv", Size: 40 << 20},
			store.File{Idx: 3, Path: "Breaking.Bad.S01.1080p/Subs/E01.srt", Size: 50000}), bb,
			[]string{"0:S1E1@0.95", "1:S1E2@0.95"}},
		{"pack: season from folder, episode from file", in("Breaking.Bad.Complete.1080p", false,
			store.File{Idx: 0, Path: "Breaking Bad/Season 2/Episode 05.mkv", Size: gb},
			store.File{Idx: 1, Path: "Breaking Bad/Season 3/Episode 01.mkv", Size: gb}), bb,
			[]string{"0:S2E5@0.95", "1:S3E1@0.95"}},
		{"pack: file has episode only, season from torrent", in("Breaking.Bad.S02.1080p", false,
			store.File{Idx: 0, Path: "E03.mkv", Size: gb}, store.File{Idx: 1, Path: "E04.mkv", Size: gb}), bb,
			[]string{"0:S2E3@0.95", "1:S2E4@0.95"}},
		{"season pack, files unknown", in("Breaking.Bad.S01-S02.1080p.BluRay", false), bb,
			[]string{"-1:S1@0.76", "-1:S2@0.76"}},
		{"complete pack, files unknown", in("Breaking.Bad.Complete.Series.1080p", false), bb,
			[]string{"-1:S1@0.76", "-1:S2@0.76", "-1:S3@0.76", "-1:S4@0.76", "-1:S5@0.76"}},
		{"anime absolute number", in("[SubsPlease] Some Anime - 05 (1080p) [ABCD1234].mkv", false), anime,
			[]string{"-1:S2E2@0.95"}},
		{"anime absolute beyond the list", in("[SubsPlease] Some Anime - 99 (1080p).mkv", false), anime, nil},
		{"daily show by air date", in("The.Daily.Show.2024.10.05.720p.WEB.h264-EDITH", false), daily,
			[]string{"-1:S1E3@1.00"}},
		{"country suffix", in("The.Office.US.S01E01.720p", false), office, []string{"-1:S1E1@0.85"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := rows(Score(tt.in, tt.title))
			if fmt.Sprint(got) != fmt.Sprint(tt.want) {
				t.Errorf("got  %v\nwant %v", got, tt.want)
			}
		})
	}
}

func TestNormalize(t *testing.T) {
	for in, want := range map[string]string{
		"Amélie":                          "amelie",
		"Marvel's Agents of S.H.I.E.L.D.": "marvels agents of s h i e l d",
		"Fast & Furious":                  "fast and furious",
		"Spider-Man: No Way Home":         "spider man no way home",
		"  Pokémon  ":                     "pokemon",
		"進撃の巨人":                           "進撃の巨人",
	} {
		if got := Normalize(in); got != want {
			t.Errorf("Normalize(%q) = %q, want %q", in, got, want)
		}
	}
}
