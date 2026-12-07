// Package dnssvcs is a small REST client for the resource records of an IBM
// Cloud DNS Services private zone. It handles A and TXT records only.
package dnssvcs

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

// Record is one DNS record. Content is the address of an A record or the text
// of a TXT record. Name is relative to the zone when sent and a full name when
// read back.
type Record struct {
	ID, Name, Type, Content string
	TTL                     int64
}

// Client is the seam for tests.
type Client interface {
	// ListRecords returns every record of this type in the zone.
	ListRecords(ctx context.Context, instanceID, zoneID, recordType string) ([]Record, error)
	CreateRecord(ctx context.Context, instanceID, zoneID string, r Record) (*Record, error)
	// UpdateRecord sets the name, content and TTL of the record r.ID.
	UpdateRecord(ctx context.Context, instanceID, zoneID string, r Record) (*Record, error)
	// DeleteRecord removes a record. A record already gone is a success.
	DeleteRecord(ctx context.Context, instanceID, zoneID, recordID string) error
}

// Config configures the client.
type Config struct {
	Endpoint    string // default "https://api.dns-svcs.cloud.ibm.com"
	TokenSource func(ctx context.Context) (string, error)
	HTTPClient  *http.Client
}

// APIError is an answer from DNS Services that is not a success.
type APIError struct {
	StatusCode int
	Message    string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("DNS Services API %d: %s", e.StatusCode, e.Message)
}

// IsTransient reports whether a retry may succeed: a 429, a 5xx, or an error
// that never reached DNS Services.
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
	pageSize    int
}

// New returns a client.
func New(cfg Config) Client {
	c := &client{endpoint: cfg.Endpoint, tokenSource: cfg.TokenSource, http: cfg.HTTPClient, pageSize: 200}
	if c.endpoint == "" {
		c.endpoint = "https://api.dns-svcs.cloud.ibm.com"
	}
	if c.http == nil {
		c.http = &http.Client{Timeout: 30 * time.Second}
	}
	return c
}

type recordJSON struct {
	ID    string         `json:"id,omitempty"`
	Name  string         `json:"name,omitempty"`
	Type  string         `json:"type,omitempty"`
	TTL   int64          `json:"ttl,omitempty"`
	Rdata map[string]any `json:"rdata,omitempty"`
}

func (j recordJSON) record() Record {
	r := Record{ID: j.ID, Name: j.Name, Type: j.Type, TTL: j.TTL}
	key := "ip"
	if j.Type == "TXT" {
		key = "text"
	}
	if s, ok := j.Rdata[key].(string); ok {
		r.Content = s
	}
	return r
}

func toJSON(r Record) recordJSON {
	key := "ip"
	if r.Type == "TXT" {
		key = "text"
	}
	return recordJSON{Name: r.Name, Type: r.Type, TTL: r.TTL, Rdata: map[string]any{key: r.Content}}
}

func recordsPath(instanceID, zoneID string) string {
	return "/v1/instances/" + url.PathEscape(instanceID) + "/dnszones/" + url.PathEscape(zoneID) + "/resource_records"
}

func (c *client) ListRecords(ctx context.Context, instanceID, zoneID, recordType string) ([]Record, error) {
	var out []Record
	for offset := 0; ; {
		q := url.Values{"type": {recordType}, "offset": {strconv.Itoa(offset)}, "limit": {strconv.Itoa(c.pageSize)}}
		var resp struct {
			Records    []recordJSON `json:"resource_records"`
			TotalCount int          `json:"total_count"`
		}
		if err := c.do(ctx, http.MethodGet, recordsPath(instanceID, zoneID)+"?"+q.Encode(), nil, &resp); err != nil {
			return nil, err
		}
		for _, r := range resp.Records {
			out = append(out, r.record())
		}
		offset += len(resp.Records)
		if len(resp.Records) == 0 || offset >= resp.TotalCount {
			return out, nil
		}
	}
}

func (c *client) CreateRecord(ctx context.Context, instanceID, zoneID string, r Record) (*Record, error) {
	var resp recordJSON
	if err := c.do(ctx, http.MethodPost, recordsPath(instanceID, zoneID), toJSON(r), &resp); err != nil {
		return nil, err
	}
	rec := resp.record()
	return &rec, nil
}

func (c *client) UpdateRecord(ctx context.Context, instanceID, zoneID string, r Record) (*Record, error) {
	body := toJSON(r)
	body.Type = "" // the type of a record cannot change
	var resp recordJSON
	if err := c.do(ctx, http.MethodPut, recordsPath(instanceID, zoneID)+"/"+url.PathEscape(r.ID), body, &resp); err != nil {
		return nil, err
	}
	rec := resp.record()
	return &rec, nil
}

func (c *client) DeleteRecord(ctx context.Context, instanceID, zoneID, recordID string) error {
	err := c.do(ctx, http.MethodDelete, recordsPath(instanceID, zoneID)+"/"+url.PathEscape(recordID), nil, nil)
	var apiErr *APIError
	if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotFound {
		return nil
	}
	return err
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
		return fmt.Errorf("DNS Services %s: %w", method, err)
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
