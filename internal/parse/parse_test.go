package parse

import (
	"bufio"
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
)

// corpusCase is one line of testdata/names.jsonl. Only the fields present in
// "want" are checked; an explicit empty value ("" or []) checks for absence.
type corpusCase struct {
	Name string                     `json:"name"`
	Want map[string]json.RawMessage `json:"want"`
}

func TestCorpus(t *testing.T) {
	f, err := os.Open("testdata/names.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	sc := bufio.NewScanner(f)
	line, n := 0, 0
	for sc.Scan() {
		line++
		raw := strings.TrimSpace(sc.Text())
		if raw == "" || strings.HasPrefix(raw, "//") {
			continue
		}
		var c corpusCase
		if err := json.Unmarshal([]byte(raw), &c); err != nil {
			t.Fatalf("names.jsonl:%d: %v", line, err)
		}
		if len(c.Want) == 0 {
			t.Fatalf("names.jsonl:%d: no expectations", line)
		}
		n++
		got := Parse(c.Name)
		gotJSON, _ := json.Marshal(got)
		var gotMap map[string]json.RawMessage
		_ = json.Unmarshal(gotJSON, &gotMap)

		for field, wantRaw := range c.Want {
			var want, have any
			if err := json.Unmarshal(wantRaw, &want); err != nil {
				t.Fatalf("names.jsonl:%d: field %s: %v", line, field, err)
			}
			if v, ok := gotMap[field]; ok {
				_ = json.Unmarshal(v, &have)
			}
			if isEmpty(want) && isEmpty(have) {
				continue
			}
			if !reflect.DeepEqual(want, have) {
				t.Errorf("names.jsonl:%d %q\n    %s = %v, want %v", line, c.Name, field, show(have), show(want))
			}
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	t.Logf("%d corpus names checked", n)
}

func isEmpty(v any) bool {
	switch x := v.(type) {
	case nil:
		return true
	case string:
		return x == ""
	case float64:
		return x == 0
	case bool:
		return !x
	case []any:
		return len(x) == 0
	}
	return false
}

func show(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func TestParseNeverPanics(t *testing.T) {
	for _, s := range []string{"", " ", ".", "-", "[", "[]", "[x]", "S", "S01", "2019", "-GRP", "....mkv", "[Group]", "Title - ", "\x00\xff"} {
		_ = Parse(s)
	}
}

func TestIsCamQuality(t *testing.T) {
	for q, want := range map[string]bool{"CAM": true, "TS": true, "TC": true, "SCR": true, "WEB-DL": false, "": false} {
		if IsCamQuality(q) != want {
			t.Errorf("IsCamQuality(%q) != %v", q, want)
		}
	}
}

func BenchmarkParse(b *testing.B) {
	names := []string{
		"The.Last.of.Us.S01E03.Long.Long.Time.2160p.MAX.WEB-DL.DDP5.1.Atmos.DV.HDR.H.265-FLUX",
		"Oppenheimer.2023.1080p.BluRay.REMUX.AVC.DTS-HD.MA.5.1-FGT",
		"[SubsPlease] Jujutsu Kaisen - 24 (1080p) [A1B2C3D4].mkv",
	}
	for i := 0; b.Loop(); i++ {
		Parse(names[i%len(names)])
	}
}

func TestPatternFirstBytes(t *testing.T) {
	tests := []struct {
		pat     string
		yes, no string
	}{
		{`s(\d{1,2})`, "s", "e1"},
		{`(?:hd[ .-]?)?cam`, "hc", "ab"},
		{`[xh][ .]?265|hevc`, "xhh", "a2"},
		{`(8|10|12)[ .-]?bits?`, "81", "29b"},
		{`espa[nñ]ol|dvd(?:5)?`, "ed", "n"},
		{`a?`, "az0", ""}, // nullable: everything
	}
	for _, tt := range tests {
		p := ci(tt.pat)
		for _, c := range []byte(tt.yes) {
			if !p.first[c] {
				t.Errorf("%s: %q should be a first byte", tt.pat, c)
			}
		}
		for _, c := range []byte(tt.no) {
			if p.first[c] {
				t.Errorf("%s: %q should not be a first byte", tt.pat, c)
			}
		}
	}
}
