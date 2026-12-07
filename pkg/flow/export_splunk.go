package flow

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

const splunkEventPath = "/services/collector/event"

// SplunkConfig configures the Splunk HTTP Event Collector sink. URL is the
// HEC base URL, https://<host>:8088. Token is the HEC token; it goes only in
// the Authorization header and never into an error.
type SplunkConfig struct {
	URL        string
	Token      string
	Index      string // optional
	Source     string // optional
	SourceType string // optional
	Host       string // optional
	HTTP       *http.Client
}

// SplunkSink posts rows to Splunk HEC as JSON event envelopes.
type SplunkSink struct {
	cfg SplunkConfig
}

// NewSplunkSink builds the sink.
func NewSplunkSink(c SplunkConfig) *SplunkSink {
	if c.HTTP == nil {
		c.HTTP = &http.Client{Timeout: 30 * time.Second}
	}
	c.URL = strings.TrimRight(c.URL, "/")
	return &SplunkSink{cfg: c}
}

// Name implements Sink.
func (s *SplunkSink) Name() string { return "splunk" }

type splunkEnvelope struct {
	Time       string `json:"time"` // <seconds>.<milliseconds>, as a number
	Host       string `json:"host,omitempty"`
	Source     string `json:"source,omitempty"`
	SourceType string `json:"sourcetype,omitempty"`
	Index      string `json:"index,omitempty"`
	Event      any    `json:"event"`
}

type splunkEvent struct {
	Row
	Firewall *splunkFirewall `json:"firewall,omitempty"`
}

type splunkFirewall struct {
	Rule    string `json:"rule,omitempty"`
	Allowed *bool  `json:"allowed,omitempty"`
}

// MarshalJSON writes time as a bare number, which HEC reads as epoch seconds.
func (e splunkEnvelope) MarshalJSON() ([]byte, error) {
	type plain splunkEnvelope
	b, err := json.Marshal(plain(e))
	if err != nil {
		return nil, err
	}
	return bytes.Replace(b, []byte(`"time":"`+e.Time+`"`), []byte(`"time":`+e.Time), 1), nil
}

// Deliver posts rows in requests of at most MaxChunkRows events and
// MaxChunkBytes bytes, as concatenated envelopes.
func (s *SplunkSink) Deliver(ctx context.Context, rows []ExportRow) error {
	var buf bytes.Buffer
	n := 0
	post := func() error {
		if n == 0 {
			return nil
		}
		err := s.post(ctx, buf.Bytes())
		buf.Reset()
		n = 0
		return err
	}
	for _, r := range rows {
		ev := splunkEvent{Row: r.Row}
		if r.Rule != "" || r.Allowed != nil {
			ev.Firewall = &splunkFirewall{Rule: r.Rule, Allowed: r.Allowed}
		}
		ms := r.Row.Minute.UnixMilli()
		item, err := json.Marshal(splunkEnvelope{
			Time: fmt.Sprintf("%d.%03d", ms/1000, ms%1000), Host: s.cfg.Host, Source: s.cfg.Source,
			SourceType: s.cfg.SourceType, Index: s.cfg.Index, Event: ev,
		})
		if err != nil {
			return err
		}
		if n > 0 && (n >= MaxChunkRows || buf.Len()+len(item) > MaxChunkBytes) {
			if err := post(); err != nil {
				return err
			}
		}
		buf.Write(item)
		n++
	}
	return post()
}

func (s *SplunkSink) post(ctx context.Context, body []byte) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.cfg.URL+splunkEventPath, bytes.NewReader(body))
	if err != nil {
		return permanentError{err}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Splunk "+s.cfg.Token)
	resp, err := s.cfg.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("splunk post: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode/100 == 2 {
		_, _ = io.Copy(io.Discard, resp.Body)
		return nil
	}
	b, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrBodyText))
	err = fmt.Errorf("splunk returned %d: %s", resp.StatusCode, strings.TrimSpace(string(b)))
	if resp.StatusCode >= 500 || resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusRequestTimeout {
		return err
	}
	return permanentError{err}
}
