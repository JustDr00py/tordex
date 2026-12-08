package store

import (
	"io/fs"
	"strings"
	"testing"
)

func TestParseInfoHash(t *testing.T) {
	tests := []struct {
		in      string
		want    string
		wantErr bool
	}{
		{"08ADA5A7A6183AAE1E09D831DF6748D566095A10", "08ada5a7a6183aae1e09d831df6748d566095a10", false},
		{"08ada5a7a6183aae1e09d831df6748d566095a10", "08ada5a7a6183aae1e09d831df6748d566095a10", false},
		{"08ada5a7a6183aae1e09d831df6748d566095a1", "", true},  // 39 chars
		{"zzada5a7a6183aae1e09d831df6748d566095a10", "", true}, // not hex
		{"", "", true},
	}
	for _, tt := range tests {
		h, err := ParseInfoHash(tt.in)
		if (err != nil) != tt.wantErr {
			t.Errorf("ParseInfoHash(%q) err = %v, wantErr %v", tt.in, err, tt.wantErr)
			continue
		}
		if err == nil && h.String() != tt.want {
			t.Errorf("ParseInfoHash(%q) = %s, want %s", tt.in, h, tt.want)
		}
	}
}

func TestMigrationsEmbedded(t *testing.T) {
	entries, err := fs.ReadDir(migrationFS, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) == 0 {
		t.Fatal("no migrations embedded")
	}
	for _, e := range entries {
		b, err := fs.ReadFile(migrationFS, "migrations/"+e.Name())
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(b), "-- +goose Up") || !strings.Contains(string(b), "-- +goose Down") {
			t.Errorf("%s: missing goose Up/Down markers", e.Name())
		}
	}
}
