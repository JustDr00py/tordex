package debrid

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"strings"

	"github.com/tordex/tordex/internal/store"
)

type allDebrid struct {
	api       apiClient
	statusAPI apiClient
	options   Options
}

type adError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type adEnvelope struct {
	Status string          `json:"status"`
	Data   json.RawMessage `json:"data"`
	Error  *adError        `json:"error"`
}

type stringID string

func (id *stringID) UnmarshalJSON(data []byte) error {
	if len(data) > 0 && data[0] == '"' {
		var s string
		if err := json.Unmarshal(data, &s); err != nil {
			return err
		}
		*id = stringID(s)
		return nil
	}
	var n json.Number
	if err := json.Unmarshal(data, &n); err != nil {
		return err
	}
	*id = stringID(n.String())
	return nil
}

func (a *allDebrid) call(ctx context.Context, api apiClient, r request, out any) error {
	var envelope adEnvelope
	if err := api.do(ctx, r, &envelope); err != nil {
		return err
	}
	if envelope.Status != "success" {
		err := &APIError{Provider: AllDebrid, Operation: r.operation, Message: "upstream returned " + envelope.Status}
		if envelope.Error != nil {
			err.Code = envelope.Error.Code
			err.Message = redactString(envelope.Error.Message, a.api.apiKey)
		}
		return err
	}
	if out != nil {
		if len(envelope.Data) == 0 {
			return fmt.Errorf("alldebrid %s: missing data", r.operation)
		}
		if err := json.Unmarshal(envelope.Data, out); err != nil {
			return fmt.Errorf("alldebrid %s data: %w", r.operation, err)
		}
	}
	return nil
}

func (a *allDebrid) CheckCached(_ context.Context, hashes []store.InfoHash) (map[store.InfoHash]CacheState, error) {
	return unknownStates(hashes), nil
}

type adMagnet struct {
	ID    stringID `json:"id"`
	Hash  string   `json:"hash"`
	Ready bool     `json:"ready"`
	Error *adError `json:"error"`
}

type adNode struct {
	Name  string   `json:"n"`
	Size  int64    `json:"s"`
	Link  string   `json:"l"`
	Files []adNode `json:"e"`
}

func (a *allDebrid) Resolve(ctx context.Context, req ResolveRequest) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, a.options.ResolveTimeout)
	defer cancel()
	var uploaded struct {
		Magnets []adMagnet `json:"magnets"`
	}
	if err := a.call(ctx, a.api, request{method: http.MethodPost, operation: "upload magnet", path: "/magnet/upload",
		form: url.Values{"magnets[]": {magnet(req.InfoHash)}}}, &uploaded); err != nil {
		return "", err
	}
	if len(uploaded.Magnets) != 1 {
		return "", fmt.Errorf("alldebrid upload returned %d magnets", len(uploaded.Magnets))
	}
	m := uploaded.Magnets[0]
	if m.Error != nil {
		return "", &APIError{Provider: AllDebrid, Operation: "upload magnet", Code: m.Error.Code,
			Message: redactString(m.Error.Message, a.api.apiKey)}
	}
	if m.ID == "" || (m.Hash != "" && !strings.EqualFold(string(m.Hash), req.InfoHash.String())) {
		return "", fmt.Errorf("alldebrid upload returned a mismatched magnet")
	}
	if !m.Ready {
		err := poll(ctx, a.options.PollInterval, func(ctx context.Context) (bool, error) {
			var data struct {
				Magnets json.RawMessage `json:"magnets"`
			}
			if err := a.call(ctx, a.statusAPI, request{method: http.MethodPost, operation: "magnet status", path: "/magnet/status",
				form: url.Values{"id": {string(m.ID)}}}, &data); err != nil {
				return false, err
			}
			var status struct {
				StatusCode int    `json:"statusCode"`
				Status     string `json:"status"`
			}
			if err := json.Unmarshal(data.Magnets, &status); err != nil {
				var list []struct {
					StatusCode int    `json:"statusCode"`
					Status     string `json:"status"`
				}
				if listErr := json.Unmarshal(data.Magnets, &list); listErr != nil || len(list) != 1 {
					return false, fmt.Errorf("alldebrid magnet status: unrecognized data")
				}
				status.StatusCode, status.Status = list[0].StatusCode, list[0].Status
			}
			switch {
			case status.StatusCode >= 0 && status.StatusCode <= 3:
				return false, nil
			case status.StatusCode == 4:
				return true, nil
			case status.StatusCode >= 5:
				return false, fmt.Errorf("alldebrid magnet status %d: %s", status.StatusCode, status.Status)
			default:
				return false, fmt.Errorf("alldebrid magnet status: unknown code %d", status.StatusCode)
			}
		})
		if err != nil {
			return "", fmt.Errorf("alldebrid resolve: %w", err)
		}
	}
	var data struct {
		Magnets []struct {
			ID    stringID `json:"id"`
			Files []adNode `json:"files"`
			Error *adError `json:"error"`
		} `json:"magnets"`
	}
	if err := a.call(ctx, a.api, request{method: http.MethodPost, operation: "magnet files", path: "/magnet/files",
		form: url.Values{"id[]": {string(m.ID)}}}, &data); err != nil {
		return "", err
	}
	if len(data.Magnets) != 1 || data.Magnets[0].Error != nil {
		return "", fmt.Errorf("alldebrid magnet files: invalid response")
	}
	var files []remoteFile
	for _, node := range data.Magnets[0].Files {
		flattenADFiles(node, "", &files)
	}
	target, err := selectFile(files, req)
	if err != nil {
		return "", fmt.Errorf("alldebrid select file: %w", err)
	}
	if target.Link == "" {
		return "", fmt.Errorf("alldebrid selected file has no link")
	}
	var unlocked struct {
		Link    string `json:"link"`
		Delayed int64  `json:"delayed"`
	}
	if err := a.call(ctx, a.api, request{method: http.MethodPost, operation: "unlock link", path: "/link/unlock",
		form: url.Values{"link": {target.Link}}}, &unlocked); err != nil {
		return "", err
	}
	if unlocked.Link != "" {
		return validDownloadURL(unlocked.Link, a.api.apiKey)
	}
	if unlocked.Delayed == 0 {
		return "", fmt.Errorf("alldebrid unlock returned neither link nor delayed id")
	}
	return a.waitDelayed(ctx, fmt.Sprintf("%d", unlocked.Delayed))
}

func flattenADFiles(node adNode, prefix string, out *[]remoteFile) {
	name := path.Join(prefix, strings.ReplaceAll(node.Name, "\\", "_"))
	if len(node.Files) > 0 {
		for _, child := range node.Files {
			flattenADFiles(child, name, out)
		}
		return
	}
	*out = append(*out, remoteFile{ID: node.Link, Path: name, Size: node.Size, Link: node.Link})
}

func (a *allDebrid) waitDelayed(ctx context.Context, id string) (string, error) {
	var download string
	err := poll(ctx, a.options.PollInterval, func(ctx context.Context) (bool, error) {
		var data struct {
			Status int    `json:"status"`
			Link   string `json:"link"`
		}
		if err := a.call(ctx, a.api, request{method: http.MethodPost, operation: "delayed link", path: "/link/delayed",
			form: url.Values{"id": {id}}}, &data); err != nil {
			return false, err
		}
		switch data.Status {
		case 1:
			return false, nil
		case 2:
			var err error
			download, err = validDownloadURL(data.Link, a.api.apiKey)
			return err == nil, err
		case 3:
			return false, fmt.Errorf("alldebrid delayed link failed")
		default:
			return false, fmt.Errorf("alldebrid delayed link: unknown status %d", data.Status)
		}
	})
	if err != nil {
		return "", fmt.Errorf("alldebrid delayed link: %w", err)
	}
	return download, nil
}
