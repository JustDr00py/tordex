//go:build integration

package store_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/tordex/tordex/internal/store"
	"github.com/tordex/tordex/internal/store/storetest"
)

func mustHash(t *testing.T, s string) store.InfoHash {
	t.Helper()
	h, err := store.ParseInfoHash(s)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func ptr[T any](v T) *T { return &v }

func TestMigrateIsIdempotentAndReady(t *testing.T) {
	s := storetest.New(t)
	ctx := context.Background()

	applied, err := s.Migrate(ctx)
	if err != nil {
		t.Fatalf("second migrate: %v", err)
	}
	if len(applied) != 0 {
		t.Errorf("second migrate applied %d migrations, want 0", len(applied))
	}
	cur, latest, err := s.SchemaVersion(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if cur != latest || latest < 1 {
		t.Errorf("schema version %d/%d", cur, latest)
	}
	if err := s.Ping(ctx); err != nil {
		t.Errorf("Ping after migrate: %v", err)
	}
}

func TestUpsertTorrentMergesSourcesAndFiles(t *testing.T) {
	s := storetest.New(t)
	ctx := context.Background()
	h := mustHash(t, "08ada5a7a6183aae1e09d831df6748d566095a10")

	created, err := s.UpsertTorrent(ctx, store.Torrent{InfoHash: h, Name: "Show.S01.1080p.WEB-DL-GRP", Sources: []string{"dmm"}})
	if err != nil || !created {
		t.Fatalf("first upsert: created=%v err=%v", created, err)
	}
	got, err := s.GetTorrent(ctx, h)
	if err != nil {
		t.Fatal(err)
	}
	if got.Files != nil {
		t.Errorf("files should be unknown, got %v", got.Files)
	}

	files := []store.File{
		{Idx: 0, Path: "Show.S01E01.mkv", Size: 1 << 30},
		{Idx: 1, Path: "Show.S01E02.mkv", Size: 1 << 30},
	}
	created, err = s.UpsertTorrent(ctx, store.Torrent{InfoHash: h, Name: "other name", Sources: []string{"dht", "dmm"}, Files: files})
	if err != nil || created {
		t.Fatalf("second upsert: created=%v err=%v", created, err)
	}
	// A later, different file list must not replace the first one.
	if _, err := s.UpsertTorrent(ctx, store.Torrent{InfoHash: h, Name: "x", Files: []store.File{{Idx: 0, Path: "junk", Size: 1}}}); err != nil {
		t.Fatal(err)
	}

	got, err = s.GetTorrent(ctx, h)
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != "Show.S01.1080p.WEB-DL-GRP" {
		t.Errorf("name = %q, first name should be kept", got.Name)
	}
	if !slices.Equal(got.Sources, []string{"dht", "dmm"}) {
		t.Errorf("sources = %v", got.Sources)
	}
	if !slices.Equal(got.Files, files) {
		t.Errorf("files = %v", got.Files)
	}
	if got.Size != 2<<30 {
		t.Errorf("size = %d, want sum of files", got.Size)
	}

	if err := s.UpdateSeeds(ctx, h, 42, 7, time.Now()); err != nil {
		t.Fatal(err)
	}
	got, _ = s.GetTorrent(ctx, h)
	if got.Seeders == nil || *got.Seeders != 42 || got.SeedsAt == nil {
		t.Errorf("seeds not updated: %+v", got)
	}

	_, err = s.GetTorrent(ctx, mustHash(t, "0000000000000000000000000000000000000000"))
	if !errors.Is(err, store.ErrNotFound) {
		t.Errorf("missing torrent err = %v, want ErrNotFound", err)
	}
}

func TestParsedRoundTrip(t *testing.T) {
	s := storetest.New(t)
	ctx := context.Background()
	h := mustHash(t, "1111111111111111111111111111111111111111")
	if _, err := s.UpsertTorrent(ctx, store.Torrent{InfoHash: h, Name: "Movie.2023.2160p"}); err != nil {
		t.Fatal(err)
	}
	want := store.Parsed{Title: "Movie", Year: 2023, Seasons: []int{}, Episodes: []int{}, Resolution: "2160p",
		HDR: []string{"DV", "HDR10"}, Audio: []string{}, Languages: []string{"en"}, ParserVersion: 1}
	if err := s.SaveParsed(ctx, h, want); err != nil {
		t.Fatal(err)
	}
	want.Resolution = "1080p"
	if err := s.SaveParsed(ctx, h, want); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetParsed(ctx, h)
	if err != nil {
		t.Fatal(err)
	}
	if got.Resolution != "1080p" || got.Year != 2023 || !slices.Equal(got.HDR, want.HDR) || got.Codec != "" {
		t.Errorf("got %+v", got)
	}
}

func TestReplaceMatchesAndLookup(t *testing.T) {
	s := storetest.New(t)
	ctx := context.Background()
	movie := mustHash(t, "2222222222222222222222222222222222222222")
	pack := mustHash(t, "3333333333333333333333333333333333333333")
	for _, h := range []store.InfoHash{movie, pack} {
		if _, err := s.UpsertTorrent(ctx, store.Torrent{InfoHash: h, Name: h.String()}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.ReplaceMatches(ctx, movie, []store.Match{{FileIdx: -1, IMDbID: "tt0111161", Confidence: 0.9, MatcherVersion: 1}}); err != nil {
		t.Fatal(err)
	}
	ms := []store.Match{
		{FileIdx: 0, IMDbID: "tt0903747", Season: ptr(1), Episode: ptr(1), Confidence: 0.8, MatcherVersion: 1},
		{FileIdx: 1, IMDbID: "tt0903747", Season: ptr(1), Episode: ptr(2), Confidence: 0.8, MatcherVersion: 1},
	}
	if err := s.ReplaceMatches(ctx, pack, ms); err != nil {
		t.Fatal(err)
	}
	// Duplicate NULL season/episode rows for the same key must be rejected.
	dup := []store.Match{{FileIdx: -1, IMDbID: "tt1", Confidence: 1}, {FileIdx: -1, IMDbID: "tt1", Confidence: 1}}
	if err := s.ReplaceMatches(ctx, movie, dup); err == nil {
		t.Error("duplicate movie match accepted; NULLS NOT DISTINCT not in effect")
	}

	got, err := s.MatchesFor(ctx, "tt0111161", nil, nil, 10)
	if err != nil || len(got) != 1 || got[0].InfoHash != movie || got[0].FileIdx != -1 {
		t.Errorf("movie lookup = %+v, %v (failed replace must keep the old rows)", got, err)
	}
	got, err = s.MatchesFor(ctx, "tt0903747", ptr(1), ptr(2), 10)
	if err != nil || len(got) != 1 || got[0].FileIdx != 1 {
		t.Errorf("episode lookup = %+v, %v", got, err)
	}

	if err := s.ReplaceMatches(ctx, pack, nil); err != nil {
		t.Fatal(err)
	}
	got, _ = s.MatchesFor(ctx, "tt0903747", ptr(1), ptr(1), 10)
	if len(got) != 0 {
		t.Errorf("matches not cleared: %+v", got)
	}
}
