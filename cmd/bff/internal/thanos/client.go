package thanos

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"time"
)

// Client queries the Thanos/Prometheus Query API.
type Client struct {
	baseURL    string
	httpClient *http.Client
}

// defaultCAFile is the cluster service CA bundle, which signs the Thanos
// querier's serving certificate.
const defaultCAFile = "/var/run/secrets/kubernetes.io/serviceaccount/service-ca.crt"

// NewClient creates a Thanos client that verifies the server certificate
// against the system roots.
func NewClient(baseURL string) *Client {
	return newClient(baseURL, &tls.Config{MinVersion: tls.VersionTLS12})
}

// NewClientWithCA creates a Thanos client that verifies the server
// certificate against the CA bundle in caFile.
func NewClientWithCA(baseURL, caFile string) (*Client, error) {
	pem, err := os.ReadFile(caFile)
	if err != nil {
		return nil, fmt.Errorf("read CA file: %w", err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(pem) {
		return nil, fmt.Errorf("no certificates found in %s", caFile)
	}
	return newClient(baseURL, &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots}), nil
}

// maxResponseBytes caps what one query may return.
const maxResponseBytes = 16 << 20

func newClient(baseURL string, tlsConfig *tls.Config) *Client {
	return &Client{
		baseURL: baseURL,
		httpClient: &http.Client{
			Timeout:   30 * time.Second,
			Transport: &http.Transport{TLSClientConfig: tlsConfig},
		},
	}
}

// NewClientFromEnv creates a client from the THANOS_URL env var. Returns nil
// if it is not set, or if the CA bundle (THANOS_CA_FILE, default the cluster
// service CA) cannot be loaded: metrics are then off rather than unverified.
func NewClientFromEnv() *Client {
	url := os.Getenv("THANOS_URL")
	if url == "" {
		return nil
	}
	caFile := os.Getenv("THANOS_CA_FILE")
	if caFile == "" {
		caFile = defaultCAFile
	}
	c, err := NewClientWithCA(url, caFile)
	if err != nil {
		slog.Error("thanos client disabled", "error", err)
		return nil
	}
	return c
}

// QueryResult represents the response from Prometheus/Thanos query API.
type QueryResult struct {
	Status string     `json:"status"`
	Data   ResultData `json:"data"`
}

// ResultData holds the data portion of a query result.
type ResultData struct {
	ResultType string       `json:"resultType"`
	Result     []DataSeries `json:"result"`
}

// DataSeries represents a single time series result.
type DataSeries struct {
	Metric map[string]string `json:"metric"`
	Value  []interface{}     `json:"value,omitempty"`  // for instant queries: [timestamp, value]
	Values [][]interface{}   `json:"values,omitempty"` // for range queries: [[t,v], [t,v], ...]
}

// QueryInstant executes an instant query against the Thanos API.
func (c *Client) QueryInstant(ctx context.Context, query string) (*QueryResult, error) {
	params := url.Values{
		"query": {query},
	}
	return c.doQuery(ctx, "/api/v1/query", params)
}

// QueryRange executes a range query against the Thanos API.
func (c *Client) QueryRange(ctx context.Context, query, start, end, step string) (*QueryResult, error) {
	params := url.Values{
		"query": {query},
		"start": {start},
		"end":   {end},
		"step":  {step},
	}
	return c.doQuery(ctx, "/api/v1/query_range", params)
}

func (c *Client) doQuery(ctx context.Context, path string, params url.Values) (*QueryResult, error) {
	reqURL := fmt.Sprintf("%s%s?%s", c.baseURL, path, params.Encode())

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}

	// Add bearer token from service account
	token, err := os.ReadFile("/var/run/secrets/kubernetes.io/serviceaccount/token")
	if err == nil && len(token) > 0 {
		req.Header.Set("Authorization", "Bearer "+string(token))
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("thanos query: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read response: %w", err)
	}
	if len(body) > maxResponseBytes {
		return nil, fmt.Errorf("thanos response over %d bytes", maxResponseBytes)
	}

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("thanos returned %d: %s", resp.StatusCode, string(body))
	}

	var result QueryResult
	if err := json.Unmarshal(body, &result); err != nil {
		return nil, fmt.Errorf("unmarshal response: %w", err)
	}

	return &result, nil
}
