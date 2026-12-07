// Package transitgateway is a small client for the IBM Cloud Transit Gateway
// API: the calls the multi-site link needs (gateways, connections, prefix
// filters, route reports), over plain HTTP like pkg/rovs.
package transitgateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	defaultEndpoint = "https://transit.cloud.ibm.com/v1"
	// apiVersion is the version the ibmcloud tg CLI sends.
	apiVersion         = "2020-03-31"
	defaultHTTPTimeout = 60 * time.Second
)

// Gateway is a Transit Gateway.
type Gateway struct{ ID, Name, CRN, Location, Status string }

// Connection is one network connected to a gateway.
// Connection is one network attached to a gateway. NetworkID is the network's
// CRN (for a VPC, it names the VPC's region).
type Connection struct{ ID, Name, NetworkType, NetworkID, Status, DefaultFilter string }

// PrefixFilter is one filter on a connection. Action is "permit" or "deny".
type PrefixFilter struct {
	ID, Action, Prefix string
	LE, GE             *int64
	CreatedAt          time.Time
}

// RouteReport is a gateway's route report. Status is "pending" or "complete".
type RouteReport struct {
	ID, Status string
	CreatedAt  time.Time
	// Routes maps a connection ID to the prefixes it announces.
	Routes map[string][]string
}

// Client is the Transit Gateway API the operator uses.
type Client interface {
	GetGateway(ctx context.Context, gwID string) (*Gateway, error)
	GetConnection(ctx context.Context, gwID, connID string) (*Connection, error)
	ListPrefixFilters(ctx context.Context, gwID, connID string) ([]PrefixFilter, error)
	// CreatePrefixFilter places f before the filter with ID before; "" places it last.
	CreatePrefixFilter(ctx context.Context, gwID, connID string, f PrefixFilter, before string) (*PrefixFilter, error)
	DeletePrefixFilter(ctx context.Context, gwID, connID, filterID string) error
	CreateRouteReport(ctx context.Context, gwID string) (*RouteReport, error)
	GetRouteReport(ctx context.Context, gwID, reportID string) (*RouteReport, error)
}

// Config configures the client. TokenSource returns an IAM bearer token.
type Config struct {
	Endpoint    string
	TokenSource func(ctx context.Context) (string, error)
	HTTPClient  *http.Client
}

// APIError is a non-2xx answer from the API.
type APIError struct {
	StatusCode int
	Message    string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("transit gateway API %d: %s", e.StatusCode, e.Message)
}

// IsTransient reports whether err may pass on retry: throttling, a server
// error, or no answer at all. Any other API answer is a refusal.
func IsTransient(err error) bool {
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		return err != nil
	}
	return apiErr.StatusCode == http.StatusTooManyRequests || apiErr.StatusCode >= 500
}

// IsNotFound reports whether err is the API's 404.
func IsNotFound(err error) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotFound
}

// maxAttempts is how often a request refused with 429 is sent in all.
const maxAttempts = 4

type client struct {
	endpoint    string
	tokenSource func(ctx context.Context) (string, error)
	http        *http.Client
	// retryWait is the first wait after a 429; it doubles each time.
	retryWait time.Duration
}

// New builds a Client.
func New(cfg Config) Client {
	c := &client{endpoint: strings.TrimSuffix(cfg.Endpoint, "/"), tokenSource: cfg.TokenSource, http: cfg.HTTPClient}
	if c.endpoint == "" {
		c.endpoint = defaultEndpoint
	}
	if c.http == nil {
		c.http = &http.Client{Timeout: defaultHTTPTimeout}
	}
	c.retryWait = time.Second
	return c
}

// do sends one request. A 429 was not processed, so it is sent again, for
// any method, up to maxAttempts in all, with a doubling wait.
func (c *client) do(ctx context.Context, method, path string, body, out any) error {
	wait := c.retryWait
	for attempt := 1; ; attempt++ {
		err := c.once(ctx, method, path, body, out)
		var apiErr *APIError
		if attempt == maxAttempts || !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusTooManyRequests {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(wait):
		}
		wait *= 2
	}
}

func (c *client) once(ctx context.Context, method, path string, body, out any) error {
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
	req, err := http.NewRequestWithContext(ctx, method, c.endpoint+path+"?version="+apiVersion, reader)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("transit gateway %s %s: %w", method, path, err)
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

func esc(s string) string { return url.PathEscape(s) }

type gatewayJSON struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	CRN      string `json:"crn"`
	Location string `json:"location"`
	Status   string `json:"status"`
}

func (c *client) GetGateway(ctx context.Context, gwID string) (*Gateway, error) {
	var g gatewayJSON
	if err := c.do(ctx, http.MethodGet, "/transit_gateways/"+esc(gwID), nil, &g); err != nil {
		return nil, err
	}
	return &Gateway{ID: g.ID, Name: g.Name, CRN: g.CRN, Location: g.Location, Status: g.Status}, nil
}

type connectionJSON struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	NetworkType   string `json:"network_type"`
	NetworkID     string `json:"network_id"`
	Status        string `json:"status"`
	DefaultFilter string `json:"prefix_filters_default"`
}

func (c *client) GetConnection(ctx context.Context, gwID, connID string) (*Connection, error) {
	var j connectionJSON
	if err := c.do(ctx, http.MethodGet, "/transit_gateways/"+esc(gwID)+"/connections/"+esc(connID), nil, &j); err != nil {
		return nil, err
	}
	return &Connection{ID: j.ID, Name: j.Name, NetworkType: j.NetworkType, NetworkID: j.NetworkID, Status: j.Status, DefaultFilter: j.DefaultFilter}, nil
}

type filterJSON struct {
	ID     string `json:"id,omitempty"`
	Action string `json:"action"`
	Prefix string `json:"prefix"`
	LE     *int64 `json:"le,omitempty"`
	GE     *int64 `json:"ge,omitempty"`
	Before string `json:"before,omitempty"`
	// CreatedAt is read only; the API sets it.
	CreatedAt *time.Time `json:"created_at,omitempty"`
}

func (f filterJSON) filter() PrefixFilter {
	out := PrefixFilter{ID: f.ID, Action: f.Action, Prefix: f.Prefix, LE: f.LE, GE: f.GE}
	if f.CreatedAt != nil {
		out.CreatedAt = *f.CreatedAt
	}
	return out
}

func filtersPath(gwID, connID string) string {
	return "/transit_gateways/" + esc(gwID) + "/connections/" + esc(connID) + "/prefix_filters"
}

func (c *client) ListPrefixFilters(ctx context.Context, gwID, connID string) ([]PrefixFilter, error) {
	var out struct {
		Filters []filterJSON `json:"prefix_filters"`
	}
	if err := c.do(ctx, http.MethodGet, filtersPath(gwID, connID), nil, &out); err != nil {
		return nil, err
	}
	filters := make([]PrefixFilter, 0, len(out.Filters))
	for _, f := range out.Filters {
		filters = append(filters, f.filter())
	}
	return filters, nil
}

func (c *client) CreatePrefixFilter(ctx context.Context, gwID, connID string, f PrefixFilter, before string) (*PrefixFilter, error) {
	in := filterJSON{Action: f.Action, Prefix: f.Prefix, LE: f.LE, GE: f.GE, Before: before}
	var out filterJSON
	if err := c.do(ctx, http.MethodPost, filtersPath(gwID, connID), in, &out); err != nil {
		return nil, err
	}
	created := out.filter()
	return &created, nil
}

func (c *client) DeletePrefixFilter(ctx context.Context, gwID, connID, filterID string) error {
	return c.do(ctx, http.MethodDelete, filtersPath(gwID, connID)+"/"+esc(filterID), nil, nil)
}

type reportJSON struct {
	ID          string    `json:"id"`
	Status      string    `json:"status"`
	CreatedAt   time.Time `json:"created_at"`
	Connections []struct {
		ID     string `json:"id"`
		Routes []struct {
			Prefix string `json:"prefix"`
		} `json:"routes"`
	} `json:"connections"`
}

func (r reportJSON) report() *RouteReport {
	out := &RouteReport{ID: r.ID, Status: r.Status, CreatedAt: r.CreatedAt, Routes: map[string][]string{}}
	for _, conn := range r.Connections {
		for _, route := range conn.Routes {
			out.Routes[conn.ID] = append(out.Routes[conn.ID], route.Prefix)
		}
	}
	return out
}

func (c *client) CreateRouteReport(ctx context.Context, gwID string) (*RouteReport, error) {
	var r reportJSON
	if err := c.do(ctx, http.MethodPost, "/transit_gateways/"+esc(gwID)+"/route_reports", nil, &r); err != nil {
		return nil, err
	}
	return r.report(), nil
}

func (c *client) GetRouteReport(ctx context.Context, gwID, reportID string) (*RouteReport, error) {
	var r reportJSON
	if err := c.do(ctx, http.MethodGet, "/transit_gateways/"+esc(gwID)+"/route_reports/"+esc(reportID), nil, &r); err != nil {
		return nil, err
	}
	return r.report(), nil
}
