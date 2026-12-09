// Package addon implements the Stremio addon HTTP API: manifest, config
// page and stream endpoints. Handlers read only from the database and
// in-process caches; anything that needs upstream sources is queued.
package addon

import (
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// Debrid modes. DebridNone returns plain infoHash streams, the right choice
// behind AIOStreams, which does its own debrid lookups (TDD §3.3).
const (
	DebridNone       = "none"
	DebridRealDebrid = "realdebrid"
	DebridTorBox     = "torbox"
	DebridAllDebrid  = "alldebrid"
	DebridOffcloud   = "offcloud"
)

// Sort orders.
const (
	SortQuality = "quality" // resolution, then source quality, then seeders (default)
	SortSeeders = "seeders"
	SortSize    = "size"
)

// MaxConfigLen bounds the encoded config segment.
const MaxConfigLen = 2048

// Resolutions a user can filter on, best first. "SD" covers 576p and below.
var Resolutions = []string{"2160p", "1440p", "1080p", "720p", "SD"}

// Config is the per-user configuration carried in the addon URL. Field names
// are short because the JSON ends up in the URL.
type Config struct {
	Debrid    string   `json:"d,omitempty"`   // none (default) | realdebrid | torbox | alldebrid | offcloud
	DebridKey string   `json:"k,omitempty"`   // the user's debrid API key
	Res       []string `json:"r,omitempty"`   // allowed resolutions; empty = all
	ShowCam   bool     `json:"cam,omitempty"` // include CAM/TS/TC/SCR
	Sort      string   `json:"s,omitempty"`   // quality (default) | seeders | size
	Max       int      `json:"n,omitempty"`   // max streams; 0 = default
	Langs     []string `json:"l,omitempty"`   // preferred languages (ISO 639-1), ranked first
	Password  string   `json:"p,omitempty"`   // must equal TORDEX_ADDON_PASSWORD when that is set
}

// Limits for Config.Max.
const (
	DefaultMax = 50
	LimitMax   = 200
)

// Normalize fills defaults in place. Call after decoding.
func (c *Config) Normalize() {
	if c.Debrid == "" {
		c.Debrid = DebridNone
	}
	if c.Sort == "" {
		c.Sort = SortQuality
	}
	if c.Max <= 0 {
		c.Max = DefaultMax
	}
}

// Validate reports the first problem with c.
func (c *Config) Validate() error {
	switch c.Debrid {
	case DebridNone:
		if c.DebridKey != "" {
			return errors.New("debrid key given without a debrid service")
		}
	case DebridRealDebrid, DebridTorBox, DebridAllDebrid, DebridOffcloud:
		if c.DebridKey == "" {
			return fmt.Errorf("debrid service %s needs an API key", c.Debrid)
		}
	default:
		return fmt.Errorf("unknown debrid service %q", c.Debrid)
	}
	switch c.Sort {
	case SortQuality, SortSeeders, SortSize:
	default:
		return fmt.Errorf("unknown sort %q", c.Sort)
	}
	for _, r := range c.Res {
		if !slices.Contains(Resolutions, r) {
			return fmt.Errorf("unknown resolution %q", r)
		}
	}
	if c.Max > LimitMax {
		return fmt.Errorf("max streams must be at most %d", LimitMax)
	}
	for _, l := range c.Langs {
		if len(l) < 2 || len(l) > 6 {
			return fmt.Errorf("bad language code %q", l)
		}
	}
	return nil
}

// UsesDebrid reports whether streams should go through a debrid service.
func (c Config) UsesDebrid() bool { return c.Debrid != "" && c.Debrid != DebridNone }

// Encode returns the URL path segment for c.
func (c Config) Encode() string {
	b, _ := json.Marshal(c) // a struct of strings, ints and bools can't fail
	return base64.RawURLEncoding.EncodeToString(b)
}

// DecodeConfig parses and checks a URL config segment.
func DecodeConfig(seg string) (Config, error) {
	var c Config
	if len(seg) > MaxConfigLen {
		return c, errors.New("config too long")
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(seg, "="))
	if err != nil {
		return c, errors.New("config is not base64url")
	}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return c, fmt.Errorf("config is not valid JSON: %w", err)
	}
	c.Normalize()
	if err := c.Validate(); err != nil {
		return c, err
	}
	return c, nil
}

// passwordOK compares in constant time. An empty server password allows all.
func passwordOK(server, given string) bool {
	if server == "" {
		return true
	}
	return subtle.ConstantTimeCompare([]byte(server), []byte(given)) == 1
}
