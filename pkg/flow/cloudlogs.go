package flow

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

// The application and subsystem names every row is sent under.
const (
	CloudLogsApp       = "rovs-vpc-cni-lite"
	CloudLogsSubsystem = "flows"
)

// MaxQueuedBatches caps the Cloud Logs queue. When it is full the oldest batch
// is dropped and counted.
const MaxQueuedBatches = 60

// A request carries at most MaxChunkRows items and MaxChunkBytes of JSON. IBM's
// limit is 2 MB per request.
const (
	MaxChunkRows  = 1000
	MaxChunkBytes = 1_500_000
)

const (
	sendAttempts   = 3
	sendBackoff    = time.Second
	severityInfo   = 3
	singlesPath    = "/logs/v1/singles"
	maxErrBodyText = 200
)

// CloudLogsConfig configures the Cloud Logs sender. Endpoint is the instance
// ingress URL, https://<instance-id>.ingress.<region>.logs.cloud.ibm.com. Token
// returns an IAM bearer token.
type CloudLogsConfig struct {
	Endpoint  string
	Token     func(ctx context.Context) (string, error)
	App       string
	Subsystem string
	HTTP      *http.Client
	Now       func() time.Time
}

// CloudLogsStatus is what the console shows about the sender.
type CloudLogsStatus struct {
	Enabled       bool      `json:"enabled"`
	LastSend      time.Time `json:"lastSend"`
	LastError     time.Time `json:"lastError"`
	LastErrorText string    `json:"lastErrorText"`
	Queued        int       `json:"queued"`
	Dropped       uint64    `json:"dropped"` // batches or chunks dropped: queue full, or rejected for good
}

type queued struct {
	id   uint64
	rows []Row
}

// CloudLogs posts rows to IBM Cloud Logs. It is safe for concurrent use.
type CloudLogs struct {
	cfg   CloudLogsConfig
	sleep func(ctx context.Context, d time.Duration) error

	flushMu sync.Mutex // one flush at a time

	mu     sync.Mutex
	queue  []queued
	nextID uint64
	status CloudLogsStatus
	sent   hourCounter // request body bytes accepted, per hour
}

// NewCloudLogs builds a sender.
func NewCloudLogs(c CloudLogsConfig) *CloudLogs {
	if c.HTTP == nil {
		c.HTTP = &http.Client{Timeout: 30 * time.Second}
	}
	if c.Now == nil {
		c.Now = time.Now
	}
	c.Endpoint = strings.TrimRight(c.Endpoint, "/")
	return &CloudLogs{cfg: c, sleep: sleepCtx, status: CloudLogsStatus{Enabled: true}, sent: hourCounter{}}
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// Status returns the sender's state.
func (c *CloudLogs) Status() CloudLogsStatus {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := c.status
	s.Queued = len(c.queue)
	return s
}

// BytesSent24h is how many request body bytes Cloud Logs accepted in the last
// 24 hours, since this sender started.
func (c *CloudLogs) BytesSent24h() int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.sent.last24(c.cfg.Now())
}

// Send queues rows as one batch and flushes the queue, oldest batch first.
// Each batch is posted in chunks of at most MaxChunkRows rows and
// MaxChunkBytes bytes. A chunk that fails after retries stays queued for the
// next call and the error is returned. A chunk the service rejects for good (a
// 4xx other than 408 and 429) is dropped and counted, and later chunks still
// go out. Send(ctx, nil) only flushes.
func (c *CloudLogs) Send(ctx context.Context, rows []Row) error {
	if len(rows) > 0 {
		c.mu.Lock()
		c.nextID++
		c.queue = append(c.queue, queued{id: c.nextID, rows: append([]Row(nil), rows...)})
		for len(c.queue) > MaxQueuedBatches {
			c.queue = c.queue[1:]
			c.status.Dropped++
		}
		c.mu.Unlock()
	}
	return c.flush(ctx)
}

// permanentError marks a rejection that retrying cannot fix.
type permanentError struct{ error }

func (c *CloudLogs) flush(ctx context.Context) error {
	c.flushMu.Lock()
	defer c.flushMu.Unlock()
	var dropErr error // first permanent rejection in this flush
	for {
		c.mu.Lock()
		if len(c.queue) == 0 {
			c.mu.Unlock()
			break
		}
		head := c.queue[0]
		c.mu.Unlock()

		chunks, err := chunkRows(c.cfg.App, c.cfg.Subsystem, head.rows)
		if err != nil {
			return err
		}
		sent := 0
		for _, ch := range chunks {
			err := c.post(ctx, ch.body)
			var perm permanentError
			switch {
			case err == nil:
			case errors.As(err, &perm):
				c.mu.Lock()
				c.status.Dropped++
				c.status.LastError = c.cfg.Now().UTC()
				c.status.LastErrorText = err.Error()
				c.mu.Unlock()
				if dropErr == nil {
					dropErr = err
				}
			default:
				c.mu.Lock()
				c.status.LastError = c.cfg.Now().UTC()
				c.status.LastErrorText = err.Error()
				// Keep the rows not yet sent at the front of the queue.
				if len(c.queue) > 0 && c.queue[0].id == head.id {
					c.queue[0].rows = head.rows[sent:]
				}
				c.mu.Unlock()
				return err
			}
			sent += ch.n
			if err == nil {
				c.mu.Lock()
				c.status.LastSend = c.cfg.Now().UTC()
				c.sent.add(c.cfg.Now(), int64(len(ch.body)))
				c.mu.Unlock()
			}
		}
		c.mu.Lock()
		// Overflow may have dropped this batch while we posted.
		if len(c.queue) > 0 && c.queue[0].id == head.id {
			c.queue = c.queue[1:]
		}
		c.mu.Unlock()
	}
	if dropErr == nil {
		c.mu.Lock()
		c.status.LastError = time.Time{}
		c.status.LastErrorText = ""
		c.mu.Unlock()
	}
	return dropErr
}

type singleLog struct {
	ApplicationName string `json:"applicationName"`
	SubsystemName   string `json:"subsystemName"`
	Severity        int    `json:"severity"`
	Timestamp       int64  `json:"timestamp"` // UTC milliseconds
	Text            Row    `json:"text"`
}

// CloudLogsBytes is how many bytes the rows take in Cloud Logs request
// bodies, uncompressed and wrapped as Cloud Logs receives them: each item and
// the bracket or comma before it. It is what Cloud Logs bills by.
func CloudLogsBytes(rows []Row) int64 {
	var n int64
	for _, r := range rows {
		item, err := json.Marshal(singleLog{CloudLogsApp, CloudLogsSubsystem, severityInfo, r.Minute.UnixMilli(), r})
		if err != nil {
			continue
		}
		n += int64(len(item)) + 1
	}
	return n
}

// hourCounter sums a count per UTC hour and keeps the last day of it.
type hourCounter map[time.Time]int64

func (h hourCounter) add(now time.Time, n int64) {
	now = now.UTC()
	h[now.Truncate(time.Hour)] += n
	for k := range h {
		if k.Before(now.Add(-25 * time.Hour)) {
			delete(h, k)
		}
	}
}

// last24 sums the hours from the one 24 hours before now.
func (h hourCounter) last24(now time.Time) int64 {
	cutoff := now.UTC().Add(-24 * time.Hour).Truncate(time.Hour)
	var total int64
	for k, v := range h {
		if !k.Before(cutoff) {
			total += v
		}
	}
	return total
}

type chunk struct {
	body []byte
	n    int // rows in the body
}

// chunkRows encodes rows into request bodies of at most MaxChunkRows items and
// MaxChunkBytes bytes. A single row larger than the byte limit goes alone.
func chunkRows(app, sub string, rows []Row) ([]chunk, error) {
	var out []chunk
	var buf bytes.Buffer
	n := 0
	flush := func() {
		if n == 0 {
			return
		}
		buf.WriteByte(']')
		out = append(out, chunk{body: append([]byte(nil), buf.Bytes()...), n: n})
		buf.Reset()
		n = 0
	}
	for _, r := range rows {
		item, err := json.Marshal(singleLog{app, sub, severityInfo, r.Minute.UnixMilli(), r})
		if err != nil {
			return nil, err
		}
		if n > 0 && (n >= MaxChunkRows || buf.Len()+1+len(item)+1 > MaxChunkBytes) {
			flush()
		}
		if n == 0 {
			buf.WriteByte('[')
		} else {
			buf.WriteByte(',')
		}
		buf.Write(item)
		n++
	}
	flush()
	return out, nil
}

// post sends one body, retrying with backoff. A rejection that cannot be fixed
// by retrying comes back as a permanentError.
func (c *CloudLogs) post(ctx context.Context, body []byte) error {
	var last error
	for attempt := 0; attempt < sendAttempts; attempt++ {
		if attempt > 0 {
			if err := c.sleep(ctx, sendBackoff<<(attempt-1)); err != nil {
				return err
			}
		}
		retry, err := c.once(ctx, body)
		if err == nil {
			return nil
		}
		if !retry {
			return permanentError{err}
		}
		last = err
	}
	return last
}

// once makes one POST. The bool says whether a retry could help.
func (c *CloudLogs) once(ctx context.Context, body []byte) (bool, error) {
	tok, err := c.cfg.Token(ctx)
	if err != nil {
		return true, fmt.Errorf("cloud logs token: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.cfg.Endpoint+singlesPath, bytes.NewReader(body))
	if err != nil {
		return false, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err := c.cfg.HTTP.Do(req)
	if err != nil {
		// The error text can include the URL but never the token header.
		return true, fmt.Errorf("cloud logs post: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode/100 == 2 {
		_, _ = io.Copy(io.Discard, resp.Body)
		return false, nil
	}
	b, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrBodyText))
	retry := resp.StatusCode >= 500 || resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusRequestTimeout
	return retry, fmt.Errorf("cloud logs returned %d: %s", resp.StatusCode, strings.TrimSpace(string(b)))
}
