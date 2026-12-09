package debrid

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const maxResponse = 4 << 20

// APIError describes an upstream failure without credentials or request URLs.
type APIError struct {
	Provider   Provider
	Operation  string
	Status     int
	Code       string
	Message    string
	RetryAfter time.Duration
}

func (e *APIError) Error() string {
	s := fmt.Sprintf("%s %s", e.Provider, e.Operation)
	if e.Status != 0 {
		s += fmt.Sprintf(": HTTP %d", e.Status)
	}
	if e.Code != "" {
		s += ": " + e.Code
	}
	if e.Message != "" {
		s += ": " + e.Message
	}
	return s
}

type apiClient struct {
	provider Provider
	baseURL  string
	apiKey   string
	http     *http.Client
	timeout  time.Duration
	keyParam string // send the key as this query parameter instead of a Bearer header
	// allowKeyLink lets download links carry the key (Options.AllowKeyInLink).
	allowKeyLink bool
}

// downloadURL checks a provider's download link, refusing one that carries
// the key unless that is allowed.
func (c apiClient) downloadURL(raw string) (string, error) {
	if c.allowKeyLink {
		return validDownloadURL(raw)
	}
	return validDownloadURL(raw, c.apiKey)
}

type request struct {
	method      string
	operation   string
	path        string
	query       url.Values
	form        url.Values
	body        io.Reader
	contentType string
}

func (c apiClient) do(ctx context.Context, r request, out any) error {
	if r.method == "" {
		r.method = http.MethodGet
	}
	if r.form != nil {
		r.body = strings.NewReader(r.form.Encode())
		r.contentType = "application/x-www-form-urlencoded"
	}
	u := c.baseURL + r.path
	query := r.query
	if c.keyParam != "" {
		query = url.Values{}
		for k, v := range r.query {
			query[k] = v
		}
		query.Set(c.keyParam, c.apiKey)
	}
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	rctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(rctx, r.method, u, r.body)
	if err != nil {
		return redactError(fmt.Errorf("%s %s: %w", c.provider, r.operation, err), c.apiKey)
	}
	if c.keyParam == "" {
		req.Header.Set("Authorization", "Bearer "+c.apiKey)
	}
	if r.contentType != "" {
		req.Header.Set("Content-Type", r.contentType)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return redactError(fmt.Errorf("%s %s: %w", c.provider, r.operation, err), c.apiKey)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
	if err != nil {
		return redactError(fmt.Errorf("%s %s response: %w", c.provider, r.operation, err), c.apiKey)
	}
	if len(body) > maxResponse {
		return fmt.Errorf("%s %s: response exceeds %d bytes", c.provider, r.operation, maxResponse)
	}
	if resp.StatusCode/100 != 2 {
		return &APIError{
			Provider: c.provider, Operation: r.operation, Status: resp.StatusCode,
			Message: redactString(snippet(body), c.apiKey), RetryAfter: retryAfter(resp.Header),
		}
	}
	if out == nil {
		return nil
	}
	if len(strings.TrimSpace(string(body))) == 0 {
		return fmt.Errorf("%s %s: empty response", c.provider, r.operation)
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("%s %s response: %w", c.provider, r.operation, err)
	}
	return nil
}

func retryAfter(h http.Header) time.Duration {
	if n, err := time.ParseDuration(h.Get("Retry-After") + "s"); err == nil && n > 0 {
		return n
	}
	return 0
}

func snippet(body []byte) string {
	s := strings.TrimSpace(string(body))
	if len(s) > 300 {
		return s[:300] + "…"
	}
	return s
}

func redactString(s, key string) string {
	if key == "" {
		return s
	}
	for _, secret := range []string{url.QueryEscape(key), url.PathEscape(key), key} {
		if secret != "" {
			s = strings.ReplaceAll(s, secret, "REDACTED")
		}
	}
	return s
}

type redactedError struct {
	message string
	cause   error
}

func (e *redactedError) Error() string { return e.message }
func (e *redactedError) Unwrap() error { return e.cause }

func redactError(err error, key string) error {
	if err == nil {
		return nil
	}
	return &redactedError{message: redactString(err.Error(), key), cause: err}
}

func validDownloadURL(raw string, keys ...string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.Scheme != "https" || u.User != nil {
		return "", fmt.Errorf("invalid download URL")
	}
	for _, key := range keys {
		if key != "" && redactString(raw, key) != raw {
			return "", fmt.Errorf("download URL reflects the API key")
		}
	}
	return raw, nil
}
