package dmm

import (
	"os"
	"strings"
	"testing"
)

func fixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// Both fixtures are real DMM lists: sample.fragment.txt from the hashlists
// repo (old bare-array form), object.fragment.txt from DMM's own test
// fixtures (old-form-urls.txt, {"title","torrents"} form).
func TestDecodeRealLists(t *testing.T) {
	arr, err := decodeList(fixture(t, "sample.fragment.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if len(arr) < 10 || arr[0].Filename != "Yu-Gi-Oh! Arc-V Amazon Web-DL" ||
		arr[0].Hash != "cbcac562c4aa0f2b3588464ffc9a088c737f024c" || arr[0].Bytes != 188826186661 {
		t.Errorf("array form: %d entries, first %+v", len(arr), arr[0])
	}
	obj, err := decodeList(fixture(t, "object.fragment.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if len(obj) != 3 || obj[1].Filename != "Project.Hail.Mary.2026.1080p.BluRay.Remux.MULTi.TrueHD.Atmos.H264-BTM" {
		t.Errorf("object form: %+v", obj)
	}
}

func TestDecompressErrors(t *testing.T) {
	if s, err := DecompressURI(""); err != nil || s != "" {
		t.Errorf("empty: %q %v", s, err)
	}
	if _, err := DecompressURI("abc!def"); err == nil {
		t.Error("bad alphabet accepted")
	}
	frag := fixture(t, "object.fragment.txt")
	if _, err := decodeList(frag[:len(frag)/2]); err == nil {
		t.Error("truncated list decoded without error")
	}
	// Fuzz-ish: every prefix must fail or succeed without panicking.
	for i := range len(frag) {
		_, _ = DecompressURI(frag[:i])
	}
}

func TestPageFragment(t *testing.T) {
	page := `<!doctype html><html><body><iframe src="https://debridmediamanager.com/hashlist#` + "N4Ig&amp;x" + `"></iframe></body></html>`
	if f, err := pageFragment(page); err != nil || f != "N4Ig&x" {
		t.Errorf("page: %q %v", f, err)
	}
	if f, _ := pageFragment("  N4IgLg \n"); f != "N4IgLg" {
		t.Errorf("text file: %q", f)
	}
	if _, err := pageFragment("<html>no iframe</html>"); err == nil {
		t.Error("page without iframe accepted")
	}
	if id, ok := storedID("id=421ab9ff-ed7f-4c0b-9f66-ee91f12d57eb"); !ok || id != "421ab9ff-ed7f-4c0b-9f66-ee91f12d57eb" {
		t.Error("stored id not recognised")
	}
	for _, bad := range []string{"id=../../etc", "id=", "N4Ig"} {
		if _, ok := storedID(bad); ok {
			t.Errorf("storedID(%q) accepted", bad)
		}
	}
	if strings.Contains(uriAlphabet, "=") {
		t.Error("'=' must not be in the alphabet (it separates the id= form)")
	}
}
