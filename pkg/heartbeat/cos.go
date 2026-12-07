package heartbeat

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// maxObject caps what is read from the bucket: a beat is a few hundred bytes.
const maxObject = 16 << 10

// ErrNotFound means the object is not in the bucket.
var ErrNotFound = errors.New("not found")

// Store is where the two sites leave their beats.
type Store interface {
	Put(ctx context.Context, key string, data []byte) error
	// Get returns ErrNotFound when the object does not exist.
	Get(ctx context.Context, key string) ([]byte, error)
}

// COSConfig configures the IBM Cloud Object Storage store.
type COSConfig struct {
	// Endpoint is the bucket's https endpoint, for example
	// https://s3.eu-de.cloud-object-storage.appdomain.cloud.
	Endpoint string
	Bucket   string
	// TokenSource returns an IAM bearer token for the API key that may write
	// to the bucket.
	TokenSource func(ctx context.Context) (string, error)
	HTTPClient  *http.Client
}

type cos struct {
	base  string
	token func(ctx context.Context) (string, error)
	http  *http.Client
}

// NewCOS returns a Store over the COS REST API. The endpoint is operator
// configuration and must be https.
func NewCOS(cfg COSConfig) (Store, error) {
	u, err := url.Parse(cfg.Endpoint)
	switch {
	case err != nil || u.Scheme != "https" || u.Host == "":
		return nil, fmt.Errorf("heartbeat endpoint %q must be an https URL", cfg.Endpoint)
	case cfg.Bucket == "" || strings.ContainsAny(cfg.Bucket, "/?#"):
		return nil, fmt.Errorf("heartbeat bucket %q is not a bucket name", cfg.Bucket)
	case cfg.TokenSource == nil:
		return nil, errors.New("heartbeat needs a token source")
	}
	c := &cos{base: strings.TrimRight(cfg.Endpoint, "/") + "/" + cfg.Bucket + "/", token: cfg.TokenSource, http: cfg.HTTPClient}
	if c.http == nil {
		c.http = &http.Client{Timeout: 10 * time.Second}
	}
	return c, nil
}

func (c *cos) do(ctx context.Context, method, key string, body []byte) (*http.Response, error) {
	tok, err := c.token(ctx)
	if err != nil {
		return nil, fmt.Errorf("get a token for the heartbeat bucket: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+key, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	return c.http.Do(req)
}

func (c *cos) Put(ctx context.Context, key string, data []byte) error {
	resp, err := c.do(ctx, http.MethodPut, key, data)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxObject))
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("write the heartbeat: object storage answered %d", resp.StatusCode)
	}
	return nil
}

func (c *cos) Get(ctx context.Context, key string) ([]byte, error) {
	resp, err := c.do(ctx, http.MethodGet, key, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusNotFound {
		return nil, ErrNotFound
	}
	if resp.StatusCode/100 != 2 {
		return nil, fmt.Errorf("read the heartbeat: object storage answered %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxObject+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxObject {
		return nil, fmt.Errorf("the heartbeat object is larger than %d bytes", maxObject)
	}
	return data, nil
}
