package debrid

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"strings"

	"github.com/tordex/tordex/internal/store"
)

// Offcloud (https://github.com/Offcloud/offcloud-api; offcloud.com/api is a
// login page since the 2025 rebuild). Endpoints and response shapes follow
// a client checked against the live API (cache, add, status, explore):
//
//   - auth: ?key= (no header form)
//   - POST /cache hashes[]=… → {"cachedItems": [hash…]}
//   - POST /cloud url=<magnet> → {"requestId", "status", "url", …}
//   - POST /cloud/status requestId=… → {"status": {…request…}}
//   - GET /cloud/explore/{requestId} → ["https://…/file", …] (multi-file;
//     a single-file request answers with an error and its own url is the file)
//
// Errors can come back as {"error": "…"} or {"not_available": "…"} with
// HTTP 200.
type offcloud struct {
	api     apiClient
	options Options
}

const offcloudCacheBatch = 100

type ocRequest struct {
	RequestID   string `json:"requestId"`
	Status      string `json:"status"`
	FileName    string `json:"fileName"`
	URL         string `json:"url"`
	IsDirectory bool   `json:"isDirectory"`
}

// call does one request and checks Offcloud's in-body errors.
func (o *offcloud) call(ctx context.Context, r request, out any) error {
	var raw json.RawMessage
	if err := o.api.do(ctx, r, &raw); err != nil {
		return err
	}
	var e struct {
		Error        string `json:"error"`
		NotAvailable string `json:"not_available"`
	}
	if trimmed := strings.TrimSpace(string(raw)); strings.HasPrefix(trimmed, "{") && json.Unmarshal(raw, &e) == nil {
		switch {
		case e.Error != "":
			return &APIError{Provider: Offcloud, Operation: r.operation, Message: redactString(e.Error, o.api.apiKey)}
		case e.NotAvailable != "":
			return &APIError{Provider: Offcloud, Operation: r.operation, Code: "not_available",
				Message: redactString(e.NotAvailable, o.api.apiKey)}
		}
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("offcloud %s response: %w", r.operation, err)
	}
	return nil
}

func (o *offcloud) CheckCached(ctx context.Context, hashes []store.InfoHash) (map[store.InfoHash]CacheState, error) {
	states := unknownStates(hashes)
	var unique []store.InfoHash
	seen := map[store.InfoHash]bool{}
	for _, h := range hashes {
		if !seen[h] {
			seen[h] = true
			unique = append(unique, h)
		}
	}
	var errs []error
	for start := 0; start < len(unique); start += offcloudCacheBatch {
		batch := unique[start:min(start+offcloudCacheBatch, len(unique))]
		form := url.Values{}
		for _, h := range batch {
			form.Add("hashes[]", h.String())
		}
		var r struct {
			CachedItems *[]string `json:"cachedItems"`
		}
		if err := o.call(ctx, request{method: http.MethodPost, operation: "check cache", path: "/cache", form: form}, &r); err != nil {
			errs = append(errs, err)
			continue
		}
		if r.CachedItems == nil { // unrecognized shape: leave unknown
			errs = append(errs, errors.New("offcloud check cache: missing cachedItems"))
			continue
		}
		cached := map[string]bool{}
		for _, h := range *r.CachedItems {
			cached[strings.ToLower(h)] = true
		}
		for _, h := range batch {
			if cached[h.String()] {
				states[h] = CacheHit
			} else {
				states[h] = CacheMiss
			}
		}
	}
	return states, errors.Join(errs...)
}

func (o *offcloud) Resolve(ctx context.Context, req ResolveRequest) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, o.options.ResolveTimeout)
	defer cancel()
	var added ocRequest
	if err := o.call(ctx, request{method: http.MethodPost, operation: "add magnet", path: "/cloud",
		form: url.Values{"url": {magnet(req.InfoHash)}}}, &added); err != nil {
		return "", err
	}
	if added.RequestID == "" {
		return "", errors.New("offcloud add magnet: missing requestId")
	}
	current := added
	err := poll(ctx, o.options.PollInterval, func(ctx context.Context) (bool, error) {
		switch strings.ToLower(current.Status) {
		case "downloaded":
			return true, nil
		case "error", "canceled", "cancelled":
			return false, fmt.Errorf("offcloud request status %s", current.Status)
		}
		next, err := o.status(ctx, added.RequestID)
		if err != nil {
			return false, err
		}
		current = next
		return strings.EqualFold(current.Status, "downloaded"), nil
	})
	if err != nil {
		return "", fmt.Errorf("offcloud resolve: %w", err)
	}
	files, err := o.files(ctx, current)
	if err != nil {
		return "", err
	}
	target, err := selectFile(files, req)
	if err != nil {
		return "", fmt.Errorf("offcloud select file: %w", err)
	}
	return validDownloadURL(target.Link, o.api.apiKey)
}

// status reads one request; live answers are {"status": {…}}, and a bare
// request or {"requests": […]} are accepted too.
func (o *offcloud) status(ctx context.Context, id string) (ocRequest, error) {
	var raw json.RawMessage
	if err := o.call(ctx, request{method: http.MethodPost, operation: "request status", path: "/cloud/status",
		form: url.Values{"requestId": {id}}}, &raw); err != nil {
		return ocRequest{}, err
	}
	var env struct {
		Status   json.RawMessage `json:"status"`
		Requests []ocRequest     `json:"requests"`
	}
	var r ocRequest
	err := json.Unmarshal(raw, &env)
	switch {
	case err == nil && len(env.Requests) > 0:
		r = env.Requests[0]
	case err == nil && len(env.Status) > 0 && env.Status[0] == '{':
		err = json.Unmarshal(env.Status, &r)
	default:
		err = json.Unmarshal(raw, &r)
	}
	if err != nil {
		return ocRequest{}, fmt.Errorf("offcloud request status: %w", err)
	}
	if r.Status == "" {
		return ocRequest{}, errors.New("offcloud request status: missing status")
	}
	return r, nil
}

// files lists a finished request's files. Offcloud gives only links: the
// path is taken from the link (after /cloud/download/{id}/ when present),
// and sizes are unknown (0), so selectFile matches by path alone.
func (o *offcloud) files(ctx context.Context, r ocRequest) ([]remoteFile, error) {
	var links []string
	err := o.call(ctx, request{operation: "explore", path: "/cloud/explore/" + url.PathEscape(r.RequestID)}, &links)
	if err != nil || len(links) == 0 {
		if r.URL != "" && !r.IsDirectory { // single-file request
			links = []string{r.URL}
		} else {
			if err == nil {
				err = errors.New("no files")
			}
			return nil, fmt.Errorf("offcloud explore: %w", err)
		}
	}
	files := make([]remoteFile, len(links))
	for i, l := range links {
		files[i] = remoteFile{ID: l, Path: linkPath(l, r.RequestID), Link: l}
	}
	return files, nil
}

func linkPath(link, requestID string) string {
	u, err := url.Parse(link)
	if err != nil {
		return link
	}
	p := u.Path
	if _, rest, ok := strings.Cut(p, "/cloud/download/"+requestID+"/"); ok {
		p = rest
	} else {
		p = path.Base(p)
	}
	if un, err := url.PathUnescape(p); err == nil {
		return un
	}
	return p
}
