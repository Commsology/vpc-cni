package flow

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func decodeConcatenated(t *testing.T, b []byte) []map[string]any {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(string(b)))
	var out []map[string]any
	for dec.More() {
		var m map[string]any
		if err := dec.Decode(&m); err != nil {
			t.Fatalf("bad JSON %q: %v", b, err)
		}
		out = append(out, m)
	}
	return out
}

func TestSplunk_PostsEnvelopesToTheEventEndpoint(t *testing.T) {
	var auth, path, ctype string
	var events []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth, path, ctype = r.Header.Get("Authorization"), r.URL.Path, r.Header.Get("Content-Type")
		b, _ := io.ReadAll(r.Body)
		events = decodeConcatenated(t, b)
		_, _ = w.Write([]byte(`{"text":"Success","code":0}`))
	}))
	defer srv.Close()
	s := NewSplunkSink(SplunkConfig{URL: srv.URL, Token: "hec-token", Index: "net", SourceType: "rovs:flow", Host: "collector"})
	yes := true
	rows := []ExportRow{{Row: exportRows(1)[0], Rule: "app/web", Allowed: &yes}}
	if err := s.Deliver(context.Background(), rows); err != nil {
		t.Fatal(err)
	}
	if auth != "Splunk hec-token" || path != "/services/collector/event" || ctype != "application/json" {
		t.Fatalf("auth=%q path=%q ctype=%q", auth, path, ctype)
	}
	if len(events) != 1 {
		t.Fatalf("events = %v", events)
	}
	ev := events[0]
	if ev["sourcetype"] != "rovs:flow" || ev["index"] != "net" || ev["host"] != "collector" {
		t.Errorf("envelope = %v", ev)
	}
	// time is seconds.milliseconds since the epoch.
	if ts, _ := ev["time"].(float64); ts != float64(t0.Unix()) {
		t.Errorf("time = %v, want %d", ev["time"], t0.Unix())
	}
	body, _ := ev["event"].(map[string]any)
	fw, _ := body["firewall"].(map[string]any)
	if body["vm"] == nil || fw["rule"] != "app/web" || fw["allowed"] != true {
		t.Errorf("event = %v", body)
	}
}

func TestSplunk_OmitsEmptyOptionalEnvelopeKeys(t *testing.T) {
	var events []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		events = decodeConcatenated(t, b)
	}))
	defer srv.Close()
	s := NewSplunkSink(SplunkConfig{URL: srv.URL, Token: "t"})
	_ = s.Deliver(context.Background(), []ExportRow{{Row: exportRows(1)[0]}})
	if _, has := events[0]["index"]; has {
		t.Errorf("index should be left out: %v", events[0])
	}
	if body, _ := events[0]["event"].(map[string]any); body["firewall"] != nil {
		t.Errorf("no rule, so no firewall key: %v", body)
	}
}

func TestSplunk_SplitsLargeBatches(t *testing.T) {
	posts := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { posts++ }))
	defer srv.Close()
	s := NewSplunkSink(SplunkConfig{URL: srv.URL, Token: "t"})
	rows := make([]ExportRow, MaxChunkRows+1)
	for i := range rows {
		rows[i] = ExportRow{Row: exportRows(1)[0]}
	}
	if err := s.Deliver(context.Background(), rows); err != nil {
		t.Fatal(err)
	}
	if posts != 2 {
		t.Errorf("posts = %d, want 2", posts)
	}
}

func TestSplunk_ErrorsDoNotLeakTheToken(t *testing.T) {
	for _, tc := range []struct {
		code      int
		permanent bool
	}{{403, true}, {400, true}, {503, false}, {429, false}} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "nope", tc.code)
		}))
		s := NewSplunkSink(SplunkConfig{URL: srv.URL, Token: "SECRET-TOKEN"})
		err := s.Deliver(context.Background(), []ExportRow{{Row: exportRows(1)[0]}})
		srv.Close()
		if err == nil || strings.Contains(err.Error(), "SECRET-TOKEN") {
			t.Fatalf("code %d: err = %v", tc.code, err)
		}
		var p permanentError
		if got := asPermanent(err, &p); got != tc.permanent {
			t.Errorf("code %d: permanent = %v, want %v", tc.code, got, tc.permanent)
		}
	}
}
