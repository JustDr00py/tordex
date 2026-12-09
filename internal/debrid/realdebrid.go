package debrid

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"

	"github.com/tordex/tordex/internal/store"
)

type realDebrid struct {
	api     apiClient
	options Options
}

func (r *realDebrid) CheckCached(_ context.Context, hashes []store.InfoHash) (map[store.InfoHash]CacheState, error) {
	return unknownStates(hashes), nil
}

type rdBool bool

func (b *rdBool) UnmarshalJSON(data []byte) error {
	var value bool
	if err := json.Unmarshal(data, &value); err == nil {
		*b = rdBool(value)
		return nil
	}
	var number int
	if err := json.Unmarshal(data, &number); err != nil || (number != 0 && number != 1) {
		return fmt.Errorf("invalid selected flag %s", data)
	}
	*b = rdBool(number == 1)
	return nil
}

type rdFile struct {
	ID       int    `json:"id"`
	Path     string `json:"path"`
	Bytes    int64  `json:"bytes"`
	Selected rdBool `json:"selected"`
}

type rdInfo struct {
	Status string   `json:"status"`
	Files  []rdFile `json:"files"`
	Links  []string `json:"links"`
}

func (r *realDebrid) Resolve(ctx context.Context, req ResolveRequest) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, r.options.ResolveTimeout)
	defer cancel()
	var added struct {
		ID string `json:"id"`
	}
	err := r.api.do(ctx, request{method: http.MethodPost, operation: "add magnet", path: "/torrents/addMagnet",
		form: url.Values{"magnet": {magnet(req.InfoHash)}}}, &added)
	if err != nil {
		return "", err
	}
	if added.ID == "" {
		return "", fmt.Errorf("realdebrid add magnet: missing torrent id")
	}
	var download string
	err = poll(ctx, r.options.PollInterval, func(ctx context.Context) (bool, error) {
		var info rdInfo
		if err := r.api.do(ctx, request{operation: "torrent info", path: "/torrents/info/" + added.ID}, &info); err != nil {
			return false, err
		}
		switch info.Status {
		case "magnet_error", "error", "dead", "virus":
			return false, fmt.Errorf("realdebrid torrent status %s", info.Status)
		}
		if len(info.Files) == 0 {
			return false, nil
		}
		files := make([]remoteFile, len(info.Files))
		for i, f := range info.Files {
			files[i] = remoteFile{ID: strconv.Itoa(f.ID), Path: f.Path, Size: f.Bytes, Selected: bool(f.Selected)}
		}
		target, err := selectFile(files, req)
		if err != nil {
			return false, fmt.Errorf("realdebrid select file: %w", err)
		}
		if !target.Selected {
			if err := r.api.do(ctx, request{method: http.MethodPost, operation: "select files", path: "/torrents/selectFiles/" + added.ID,
				form: url.Values{"files": {target.ID}}}, nil); err != nil {
				return false, err
			}
			return false, nil
		}
		if info.Status != "downloaded" {
			return false, nil
		}
		var selectedIDs []string
		for _, f := range files {
			if f.Selected {
				selectedIDs = append(selectedIDs, f.ID)
			}
		}
		if len(selectedIDs) != len(info.Links) {
			return false, fmt.Errorf("realdebrid torrent has %d selected files but %d links", len(selectedIDs), len(info.Links))
		}
		for i, id := range selectedIDs {
			if id == target.ID {
				var unlocked struct {
					Download string `json:"download"`
				}
				if err := r.api.do(ctx, request{method: http.MethodPost, operation: "unrestrict link", path: "/unrestrict/link",
					form: url.Values{"link": {info.Links[i]}}}, &unlocked); err != nil {
					return false, err
				}
				download, err = validDownloadURL(unlocked.Download, r.api.apiKey)
				return err == nil, err
			}
		}
		return false, fmt.Errorf("realdebrid target file is not selected")
	})
	if err != nil {
		return "", fmt.Errorf("realdebrid resolve: %w", err)
	}
	return download, nil
}
