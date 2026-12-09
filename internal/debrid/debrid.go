// Package debrid resolves torrent files through per-user debrid accounts.
package debrid

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/tordex/tordex/internal/store"
)

// Provider identifies a supported debrid service.
type Provider string

const (
	RealDebrid Provider = "realdebrid"
	TorBox     Provider = "torbox"
	AllDebrid  Provider = "alldebrid"
	Offcloud   Provider = "offcloud"
)

// CacheState distinguishes a definitive answer from an unsupported or failed probe.
type CacheState uint8

const (
	CacheUnknown CacheState = iota
	CacheHit
	CacheMiss
)

// ResolveRequest identifies a file within a torrent. FileIdx is Stremio's
// zero-based metainfo ordinal; -1 means unspecified. FilePath and FileSize
// disambiguate provider file lists, whose IDs and padding handling differ.
type ResolveRequest struct {
	InfoHash store.InfoHash
	FileIdx  int
	FilePath string
	FileSize int64
}

// Client is one provider account. Implementations keep credentials client-local.
type Client interface {
	CheckCached(ctx context.Context, hashes []store.InfoHash) (map[store.InfoHash]CacheState, error)
	Resolve(ctx context.Context, req ResolveRequest) (string, error)
}

// Options overrides client defaults. BaseURL includes the provider's API prefix.
type Options struct {
	BaseURL        string
	HTTP           *http.Client
	RequestTimeout time.Duration
	ResolveTimeout time.Duration
	PollInterval   time.Duration
	// AllowKeyInLink accepts download links that carry the API key (TorBox's
	// requestdl links do). Only safe when whoever opens the play URL keeps
	// the link to itself, e.g. a server like Blockbustr that proxies it.
	AllowKeyInLink bool
}

const (
	defaultRequestTimeout = 15 * time.Second
	defaultResolveTimeout = 2 * time.Minute
	defaultPollInterval   = 2 * time.Second
)

// New constructs a client for one provider and API key.
func New(provider Provider, apiKey string, opts Options) (Client, error) {
	if apiKey == "" {
		return nil, errors.New("debrid API key is required")
	}
	if opts.BaseURL == "" {
		switch provider {
		case RealDebrid:
			opts.BaseURL = "https://api.real-debrid.com/rest/1.0"
		case TorBox:
			opts.BaseURL = "https://api.torbox.app/v1/api"
		case AllDebrid:
			opts.BaseURL = "https://api.alldebrid.com/v4"
		case Offcloud:
			opts.BaseURL = "https://offcloud.com/api"
		default:
			return nil, fmt.Errorf("unknown debrid provider %q", provider)
		}
	}
	if provider != RealDebrid && provider != TorBox && provider != AllDebrid && provider != Offcloud {
		return nil, fmt.Errorf("unknown debrid provider %q", provider)
	}
	opts.BaseURL = strings.TrimRight(opts.BaseURL, "/")
	if opts.HTTP == nil {
		opts.HTTP = &http.Client{}
	}
	httpClient := *opts.HTTP
	httpClient.Jar = nil
	httpClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	opts.HTTP = &httpClient
	if opts.RequestTimeout <= 0 {
		opts.RequestTimeout = defaultRequestTimeout
	}
	if opts.ResolveTimeout <= 0 {
		opts.ResolveTimeout = defaultResolveTimeout
	}
	if opts.PollInterval <= 0 {
		opts.PollInterval = defaultPollInterval
		if provider == AllDebrid {
			opts.PollInterval = 5 * time.Second
		}
	}
	api := apiClient{provider: provider, baseURL: opts.BaseURL, apiKey: apiKey, http: opts.HTTP, timeout: opts.RequestTimeout, allowKeyLink: opts.AllowKeyInLink}
	switch provider {
	case RealDebrid:
		return &realDebrid{api: api, options: opts}, nil
	case TorBox:
		return &torBox{api: api, options: opts}, nil
	case Offcloud:
		api.keyParam = "key" // Offcloud has no header auth
		return &offcloud{api: api, options: opts}, nil
	default:
		statusAPI := api
		statusAPI.baseURL = strings.TrimSuffix(opts.BaseURL, "/v4") + "/v4.1"
		return &allDebrid{api: api, statusAPI: statusAPI, options: opts}, nil
	}
}

func unknownStates(hashes []store.InfoHash) map[store.InfoHash]CacheState {
	out := make(map[store.InfoHash]CacheState, len(hashes))
	for _, h := range hashes {
		out[h] = CacheUnknown
	}
	return out
}

func magnet(h store.InfoHash) string {
	return "magnet:?xt=urn:btih:" + h.String()
}
