package debrid

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/tordex/tordex/internal/store"
)

type torBox struct {
	api     apiClient
	options Options
}

type tbEnvelope struct {
	Success bool            `json:"success"`
	Error   string          `json:"error"`
	Detail  string          `json:"detail"`
	Data    json.RawMessage `json:"data"`
}

func (t *torBox) call(ctx context.Context, r request, out any) error {
	var envelope tbEnvelope
	if err := t.api.do(ctx, r, &envelope); err != nil {
		// Errors often come with a 4xx status and the envelope as the body:
		// keep its error code (e.g. DIFF_ISSUE) and detail.
		var apiErr *APIError
		if errors.As(err, &apiErr) && apiErr.Code == "" && json.Unmarshal([]byte(apiErr.Message), &envelope) == nil && envelope.Error != "" {
			apiErr.Code, apiErr.Message = envelope.Error, envelope.Detail
		}
		return err
	}
	if !envelope.Success {
		return &APIError{Provider: TorBox, Operation: r.operation, Code: envelope.Error,
			Message: redactString(envelope.Detail, t.api.apiKey)}
	}
	if out != nil {
		if len(envelope.Data) == 0 {
			return fmt.Errorf("torbox %s: missing data", r.operation)
		}
		if err := json.Unmarshal(envelope.Data, out); err != nil {
			return fmt.Errorf("torbox %s data: %w", r.operation, err)
		}
	}
	return nil
}

func (t *torBox) CheckCached(ctx context.Context, hashes []store.InfoHash) (map[store.InfoHash]CacheState, error) {
	states := unknownStates(hashes)
	unique := make([]store.InfoHash, 0, len(hashes))
	seen := make(map[store.InfoHash]bool, len(hashes))
	for _, h := range hashes {
		if !seen[h] {
			seen[h] = true
			unique = append(unique, h)
		}
	}
	var errs []error
	for start := 0; start < len(unique); start += 100 {
		end := min(start+100, len(unique))
		batch := unique[start:end]
		hexes := make([]string, len(batch))
		for i, h := range batch {
			hexes[i] = h.String()
		}
		var raw json.RawMessage
		err := t.call(ctx, request{operation: "check cache", path: "/torrents/checkcached",
			query: url.Values{"hash": {strings.Join(hexes, ",")}, "format": {"object"}}}, &raw)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if len(raw) == 0 || strings.TrimSpace(string(raw))[0] != '{' {
			errs = append(errs, fmt.Errorf("torbox check cache: unrecognized data shape"))
			continue
		}
		var entries map[string]json.RawMessage
		if err := json.Unmarshal(raw, &entries); err != nil {
			errs = append(errs, fmt.Errorf("torbox check cache data: %w", err))
			continue
		}
		byHash := make(map[string]json.RawMessage, len(entries))
		for h, value := range entries {
			byHash[strings.ToLower(h)] = value
		}
		batchStates := make(map[store.InfoHash]CacheState, len(batch))
		valid := true
		for _, h := range batch {
			value, ok := byHash[h.String()]
			if !ok {
				batchStates[h] = CacheMiss
				continue
			}
			trimmed := strings.TrimSpace(string(value))
			if trimmed == "" || trimmed[0] != '{' {
				valid = false
				break
			}
			batchStates[h] = CacheHit
		}
		if !valid {
			errs = append(errs, fmt.Errorf("torbox check cache: malformed cache entry"))
			continue
		}
		for h, state := range batchStates {
			states[h] = state
		}
	}
	return states, errors.Join(errs...)
}

func (t *torBox) Resolve(ctx context.Context, req ResolveRequest) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, t.options.ResolveTimeout)
	defer cancel()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	if err := mw.WriteField("magnet", magnet(req.InfoHash)); err != nil {
		return "", err
	}
	if err := mw.WriteField("seed", "3"); err != nil {
		return "", err
	}
	if err := mw.WriteField("allow_zip", "false"); err != nil {
		return "", err
	}
	if err := mw.Close(); err != nil {
		return "", err
	}
	var created struct {
		ID       int64           `json:"torrent_id"`
		QueuedID json.RawMessage `json:"queued_id"`
	}
	err := t.call(ctx, request{method: http.MethodPost, operation: "create torrent", path: "/torrents/createtorrent",
		body: &body, contentType: mw.FormDataContentType()}, &created)
	var apiErr *APIError
	if errors.As(err, &apiErr) && apiErr.Code == "DIFF_ISSUE" && strings.Contains(strings.ToLower(apiErr.Message), "already") {
		// "Download already queued": it is in the account from an earlier
		// play or probe. Use that torrent.
		created.ID, err = t.findTorrent(ctx, req.InfoHash)
	}
	if err != nil {
		return "", err
	}
	if created.ID == 0 {
		if q := strings.TrimSpace(string(created.QueuedID)); q != "" && q != "null" {
			return "", ErrQueued
		}
		return "", fmt.Errorf("torbox create torrent: missing torrent id")
	}
	var fileID string
	err = poll(ctx, t.options.PollInterval, func(ctx context.Context) (bool, error) {
		var info struct {
			DownloadState    string `json:"download_state"`
			DownloadFinished bool   `json:"download_finished"`
			DownloadPresent  bool   `json:"download_present"`
			Files            []struct {
				ID   int64  `json:"id"`
				Name string `json:"name"`
				Path string `json:"path"`
				Size int64  `json:"size"`
			} `json:"files"`
		}
		if err := t.call(ctx, request{operation: "torrent info", path: "/torrents/mylist",
			query: url.Values{"id": {strconv.FormatInt(created.ID, 10)}, "bypass_cache": {"true"}}}, &info); err != nil {
			return false, err
		}
		switch strings.ToLower(info.DownloadState) {
		case "expired", "reported missing", "failed", "error", "missingfiles":
			return false, fmt.Errorf("torbox torrent status %s", info.DownloadState)
		}
		if !info.DownloadFinished || !info.DownloadPresent || len(info.Files) == 0 {
			return false, nil
		}
		files := make([]remoteFile, len(info.Files))
		for i, f := range info.Files {
			p := f.Path
			if p == "" {
				p = f.Name
			}
			files[i] = remoteFile{ID: strconv.FormatInt(f.ID, 10), Path: p, Size: f.Size}
		}
		target, err := selectFile(files, req)
		if err != nil {
			return false, fmt.Errorf("torbox select file: %w", err)
		}
		fileID = target.ID
		return true, nil
	})
	if err != nil {
		return "", fmt.Errorf("torbox resolve: %w", err)
	}
	var download string
	if err := t.call(ctx, request{operation: "request download", path: "/torrents/requestdl", query: url.Values{
		"token": {t.api.apiKey}, "torrent_id": {strconv.FormatInt(created.ID, 10)}, "file_id": {fileID},
	}}, &download); err != nil {
		return "", err
	}
	return t.api.downloadURL(download)
}

// ErrQueued means the provider accepted the torrent but only queued it:
// the account is at its active-download limit (or in a cooldown), so it
// won't start until another download finishes.
var ErrQueued = errors.New("torrent queued by the debrid service: the account's active-download limit is reached")

// findTorrent looks for a torrent already in the account by infohash. A
// torrent still waiting in TorBox's queue isn't listed there, which is
// reported as ErrQueued.
func (t *torBox) findTorrent(ctx context.Context, h store.InfoHash) (int64, error) {
	var list []struct {
		ID   int64  `json:"id"`
		Hash string `json:"hash"`
	}
	if err := t.call(ctx, request{operation: "list torrents", path: "/torrents/mylist",
		query: url.Values{"bypass_cache": {"true"}}}, &list); err != nil {
		return 0, err
	}
	for _, e := range list {
		if strings.EqualFold(e.Hash, h.String()) && e.ID != 0 {
			return e.ID, nil
		}
	}
	return 0, ErrQueued
}
