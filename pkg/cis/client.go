// Package cis is a small REST client for the DNS records of an IBM Cloud
// Internet Services (CIS) zone. It lists and updates records; it never creates
// or deletes one.
package cis

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Record is one DNS record in a CIS zone.
type Record struct {
	ID, Name, Type, Content string
	TTL                     int64
	// Proxied is true when CIS proxies the record. It is sent back unchanged.
	Proxied bool
}

// Client is the seam for tests.
type Client interface {
	// ListDNSRecords returns the records of this name and type in the zone.
	ListDNSRecords(ctx context.Context, crn, zoneID, name, recordType string) ([]Record, error)
	// UpdateDNSRecord sets the name, type, content and TTL of the record r.ID.
	UpdateDNSRecord(ctx context.Context, crn, zoneID string, r Record) (*Record, error)
}

// Config configures the client.
type Config struct {
	Endpoint    string // default "https://api.cis.cloud.ibm.com"
	TokenSource func(ctx context.Context) (string, error)
	HTTPClient  *http.Client
}

// APIError is an answer from CIS that is not a success.
type APIError struct {
	StatusCode int
	Message    string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("CIS API %d: %s", e.StatusCode, e.Message)
}

// IsTransient reports whether a retry may succeed: a 429, a 5xx, or an error
// that never reached CIS.
func IsTransient(err error) bool {
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		return err != nil
	}
	return apiErr.StatusCode == http.StatusTooManyRequests || apiErr.StatusCode >= 500
}

type client struct {
	endpoint    string
	tokenSource func(ctx context.Context) (string, error)
	http        *http.Client
}

// New returns a client.
func New(cfg Config) Client {
	c := &client{endpoint: cfg.Endpoint, tokenSource: cfg.TokenSource, http: cfg.HTTPClient}
	if c.endpoint == "" {
		c.endpoint = "https://api.cis.cloud.ibm.com"
	}
	if c.http == nil {
		c.http = &http.Client{Timeout: 30 * time.Second}
	}
	return c
}

type recordJSON struct {
	ID      string `json:"id,omitempty"`
	Name    string `json:"name"`
	Type    string `json:"type"`
	Content string `json:"content"`
	TTL     int64  `json:"ttl"`
	Proxied bool   `json:"proxied"`
}

func (j recordJSON) record() Record {
	return Record(j)
}

const perPage = 100

func recordsPath(crn, zoneID string) string {
	return "/v1/" + url.PathEscape(crn) + "/zones/" + url.PathEscape(zoneID) + "/dns_records"
}

func (c *client) ListDNSRecords(ctx context.Context, crn, zoneID, name, recordType string) ([]Record, error) {
	var out []Record
	for page := 1; ; page++ {
		q := url.Values{"name": {name}, "type": {recordType}, "page": {strconv.Itoa(page)}, "per_page": {strconv.Itoa(perPage)}}
		var resp struct {
			Result     []recordJSON `json:"result"`
			ResultInfo struct {
				TotalCount int `json:"total_count"`
			} `json:"result_info"`
		}
		if err := c.do(ctx, http.MethodGet, recordsPath(crn, zoneID)+"?"+q.Encode(), nil, &resp); err != nil {
			return nil, err
		}
		for _, r := range resp.Result {
			out = append(out, r.record())
		}
		// CIS reports total_count, not a page count.
		if len(resp.Result) < perPage || len(out) >= resp.ResultInfo.TotalCount {
			return out, nil
		}
	}
}

func (c *client) UpdateDNSRecord(ctx context.Context, crn, zoneID string, r Record) (*Record, error) {
	body := recordJSON{Name: r.Name, Type: r.Type, Content: r.Content, TTL: r.TTL, Proxied: r.Proxied}
	var resp struct {
		Result recordJSON `json:"result"`
	}
	if err := c.do(ctx, http.MethodPut, recordsPath(crn, zoneID)+"/"+url.PathEscape(r.ID), body, &resp); err != nil {
		return nil, err
	}
	rec := resp.Result.record()
	return &rec, nil
}

func (c *client) do(ctx context.Context, method, path string, body, out any) error {
	token, err := c.tokenSource(ctx)
	if err != nil {
		return fmt.Errorf("obtain IAM token: %w", err)
	}
	var reader io.Reader
	if body != nil {
		payload, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.endpoint+path, reader)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("CIS %s: %w", method, err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode >= 300 {
		var envelope struct {
			Errors []struct{ Message string } `json:"errors"`
		}
		msg := strings.TrimSpace(string(raw))
		if json.Unmarshal(raw, &envelope) == nil && len(envelope.Errors) > 0 {
			msg = envelope.Errors[0].Message
		}
		return &APIError{StatusCode: resp.StatusCode, Message: msg}
	}
	if out == nil || len(raw) == 0 {
		return nil
	}
	return json.Unmarshal(raw, out)
}
