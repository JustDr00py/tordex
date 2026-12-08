package meta

import (
	"errors"
	"slices"
	"testing"
	"time"
)

func TestParseYears(t *testing.T) {
	tests := []struct {
		in         string
		start, end int
	}{
		{"2010", 2010, 0},
		{"2008–2013", 2008, 2013},
		{"1998-1999", 1998, 1999},
		{"2019-", 2019, 0},
		{"", 0, 0},
		{"12345", 0, 0},
	}
	for _, tt := range tests {
		s, e := parseYears(tt.in)
		if s != tt.start || e != tt.end {
			t.Errorf("parseYears(%q) = %d, %d; want %d, %d", tt.in, s, e, tt.start, tt.end)
		}
	}
}

func TestTitleHelpers(t *testing.T) {
	day := func(s string) time.Time { ts, _ := time.Parse("2006-01-02", s); return ts }
	ti := &Title{Name: "Show", Aliases: []string{"Serie"}, Episodes: []Episode{
		{1, 1, day("2020-01-01")}, {1, 2, day("2020-01-08")}, {2, 1, day("2021-01-01")}, {2, 2, time.Time{}},
	}}
	if got := ti.Names(); !slices.Equal(got, []string{"Show", "Serie"}) {
		t.Errorf("Names = %v", got)
	}
	if got := ti.Seasons(); !slices.Equal(got, []int{1, 2}) {
		t.Errorf("Seasons = %v", got)
	}
	if got := ti.EpisodeOn(day("2020-01-08")); len(got) != 1 || got[0].Episode != 2 {
		t.Errorf("EpisodeOn = %v", got)
	}
	k := &KitsuTitle{Episodes: []KitsuEpisode{{Episode: 13, IMDbSeason: 2, IMDbEpisode: 1}, {Episode: 14}}}
	if s, e, ok := k.ToIMDb(13); !ok || s != 2 || e != 1 {
		t.Errorf("ToIMDb(13) = %d %d %v", s, e, ok)
	}
	if _, _, ok := k.ToIMDb(14); ok {
		t.Error("unmapped episode reported as mapped")
	}
}

func TestAddAliasAndRedact(t *testing.T) {
	a := addAlias(nil, "Dark", "dark")
	a = addAlias(a, "Dark", " Dunkel ")
	a = addAlias(a, "Dark", "DUNKEL")
	if !slices.Equal(a, []string{"Dunkel"}) {
		t.Errorf("aliases = %v", a)
	}
	err := redact(errors.New(`Get "https://x/3/find/tt1?api_key=sekrit": timeout`), "sekrit")
	if err.Error() != `Get "https://x/3/find/tt1?api_key=REDACTED": timeout` {
		t.Errorf("redact = %v", err)
	}
}
