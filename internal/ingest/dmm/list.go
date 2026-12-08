// Package dmm imports Debrid Media Manager's public hashlists
// (github.com/debridmediamanager/hashlists).
//
// Each list is a page "<uuid>.html" whose iframe URL fragment holds the list
// as lz-string (compressToEncodedURIComponent) text, or "id=<uuid>" when the
// list is too long for a URL and is stored as "lists/<uuid>.txt" (the same
// lz-string text, or a whole old page). Decoded, a list is
// {"title": …, "torrents": [{"filename", "hash", "bytes"}]}, or in older
// lists just the torrents array. Entries carry no IMDb id: they are matched
// by name like DHT torrents. Format checked against DMM's
// src/utils/hashlistSource.ts and src/pages/hashlist.tsx (2026-12-08).
package dmm

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// Entry is one torrent in a hashlist.
type Entry struct {
	Filename string `json:"filename"`
	Hash     string `json:"hash"`
	Bytes    int64  `json:"bytes"`
}

var (
	iframeRe = regexp.MustCompile(`<iframe src="[^"#]*#([^"]+)"`)
	uuidRe   = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
)

// errNoList means a page has no list fragment.
var errNoList = errors.New("no hashlist fragment")

// pageFragment returns the iframe fragment of a hashlist page, or the text
// itself when it isn't HTML (a lists/<id>.txt file holding lz-string text).
func pageFragment(page string) (string, error) {
	text := strings.TrimSpace(page)
	if !strings.HasPrefix(text, "<") {
		return text, nil
	}
	m := iframeRe.FindStringSubmatch(text)
	if m == nil {
		return "", errNoList
	}
	return strings.ReplaceAll(m[1], "&amp;", "&"), nil
}

// storedID returns the list id when a fragment is "id=<uuid>".
func storedID(fragment string) (string, bool) {
	id, ok := strings.CutPrefix(fragment, "id=")
	return id, ok && uuidRe.MatchString(id)
}

// decodeList decodes lz-string list text into its entries.
func decodeList(lz string) ([]Entry, error) {
	js, err := DecompressURI(lz)
	if err != nil {
		return nil, err
	}
	js = strings.TrimSpace(js)
	if js == "" {
		return nil, errors.New("empty list")
	}
	if strings.HasPrefix(js, "[") {
		var es []Entry
		if err := json.Unmarshal([]byte(js), &es); err != nil {
			return nil, fmt.Errorf("list json: %w", err)
		}
		return es, nil
	}
	var l struct {
		Torrents []Entry `json:"torrents"`
	}
	if err := json.Unmarshal([]byte(js), &l); err != nil {
		return nil, fmt.Errorf("list json: %w", err)
	}
	return l.Torrents, nil
}
