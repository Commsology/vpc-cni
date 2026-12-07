package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

var flowsNow = time.Date(2026, 10, 29, 12, 0, 0, 0, time.UTC)

// flowsStub is a collector stub that records the last request it saw.
type flowsStub struct {
	srv   *httptest.Server
	mu    sync.Mutex
	last  *http.Request
	token string
	body  string
	code  int
}

func newFlowsStub(t *testing.T, body string) *flowsStub {
	t.Helper()
	s := &flowsStub{body: body, code: http.StatusOK}
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.last = r
		s.token = r.Header.Get("Authorization")
		s.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(s.code)
		_, _ = w.Write([]byte(s.body))
	}))
	t.Cleanup(s.srv.Close)
	return s
}

func newTestFlows(url string) *FlowsHandler {
	h := NewFlowsHandler(url, "secret-token")
	h.now = func() time.Time { return flowsNow }
	return h
}

func flowsGet(h *FlowsHandler, target string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
	return rec
}

func errParts(t *testing.T, rec *httptest.ResponseRecorder) (code, msg string) {
	t.Helper()
	var e struct {
		Error struct{ Code, Message string }
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &e); err != nil || e.Error.Code == "" {
		t.Fatalf("error body not the standard shape: %q", rec.Body.String())
	}
	return e.Error.Code, e.Error.Message
}

func errText(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	_, msg := errParts(t, rec)
	return msg
}

func (s *flowsStub) request() *http.Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.last
}

func (s *flowsStub) auth() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.token
}

func TestFlowsHandler_RejectsBadWindow(t *testing.T) {
	stub := newFlowsStub(t, `{}`)
	h := newTestFlows(stub.srv.URL)
	cases := []struct{ name, target, want, code string }{
		{"from after to", "/api/v1/flows/top?from=2026-10-29T11:00:00Z&to=2026-10-29T10:00:00Z", "from must be before to", "BAD_WINDOW"},
		{"over 7 days", "/api/v1/flows/top?from=2026-10-01T00:00:00Z&to=2026-10-29T00:00:00Z", "7 days", "BAD_WINDOW"},
		{"non-UTC offset", "/api/v1/flows/top?from=2026-10-29T10:00:00%2B02:00&to=2026-10-29T11:00:00Z", "UTC", "BAD_WINDOW"},
		{"missing name", "/api/v1/flows/vm?namespace=ns&window=live", "namespace and name", "BAD_REQUEST"},
		{"missing from", "/api/v1/flows/top?to=2026-10-29T11:00:00Z", "from", "BAD_WINDOW"},
		{"bad limit", "/api/v1/flows/top?window=live&limit=0", "limit", "BAD_REQUEST"},
		{"limit over max", "/api/v1/flows/top?window=live&limit=101", "limit", "BAD_REQUEST"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rec := flowsGet(h, c.target)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400", rec.Code)
			}
			code, got := errParts(t, rec)
			if !strings.Contains(got, c.want) {
				t.Fatalf("reason %q does not mention %q", got, c.want)
			}
			if code != c.code {
				t.Fatalf("code = %q, want %q", code, c.code)
			}
		})
	}
	if stub.request() != nil {
		t.Fatal("a bad request reached the collector")
	}
}

func TestFlowsHandler_LiveIsLastFiveMinutes(t *testing.T) {
	stub := newFlowsStub(t, `{"talkers":[]}`)
	rec := flowsGet(newTestFlows(stub.srv.URL), "/api/v1/flows/top?window=live&limit=5")
	if rec.Code != 200 {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body)
	}
	q := stub.request().URL.Query()
	if q.Get("from") != "2026-10-29T11:55:00Z" || q.Get("to") != "2026-10-29T12:00:00Z" || q.Get("limit") != "5" {
		t.Fatalf("collector saw %v", q)
	}
	if stub.request().URL.Path != "/v1/top" {
		t.Fatalf("path = %s", stub.request().URL.Path)
	}
	var out struct {
		Window  struct{ From, To string }
		Talkers []any
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.Window.From != "2026-10-29T11:55:00Z" || out.Window.To != "2026-10-29T12:00:00Z" {
		t.Fatalf("window = %+v", out.Window)
	}
	if out.Talkers == nil {
		t.Fatal("collector body not passed through")
	}
}

func TestFlowsHandler_VMPassesNameAndWindow(t *testing.T) {
	stub := newFlowsStub(t, `{"rows":[]}`)
	rec := flowsGet(newTestFlows(stub.srv.URL),
		"/api/v1/flows/vm?namespace=a&name=b&from=2026-10-29T10:00:00Z&to=2026-10-29T11:00:00Z")
	if rec.Code != 200 {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body)
	}
	q := stub.request().URL.Query()
	if stub.request().URL.Path != "/v1/vm" || q.Get("namespace") != "a" || q.Get("name") != "b" ||
		q.Get("from") != "2026-10-29T10:00:00Z" || q.Get("to") != "2026-10-29T11:00:00Z" {
		t.Fatalf("collector saw %s", stub.request().URL)
	}
}

func TestFlowsHandler_ClampsToHistory(t *testing.T) {
	stub := newFlowsStub(t, `{"rows":[],"historyFrom":"2026-10-29T08:00:00Z"}`)
	rec := flowsGet(newTestFlows(stub.srv.URL),
		"/api/v1/flows/vm?namespace=a&name=b&from=2026-10-27T00:00:00Z&to=2026-10-29T11:00:00Z")
	if rec.Code != 200 {
		t.Fatalf("status = %d", rec.Code)
	}
	if stub.request().URL.Query().Get("from") != "2026-10-27T00:00:00Z" {
		t.Fatal("window was altered before reaching the collector")
	}
	var out map[string]json.RawMessage
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if string(out["historyFrom"]) != `"2026-10-29T08:00:00Z"` {
		t.Fatalf("historyFrom missing: %s", rec.Body)
	}
}

func TestFlowsHandler_Status(t *testing.T) {
	stub := newFlowsStub(t, `{"bytesPerDay":5}`)
	rec := flowsGet(newTestFlows(stub.srv.URL), "/api/v1/flows/status")
	if rec.Code != 200 || stub.request().URL.Path != "/v1/status" || !strings.Contains(rec.Body.String(), "bytesPerDay") {
		t.Fatalf("status %d path %s body %s", rec.Code, stub.request().URL.Path, rec.Body)
	}
}

func TestFlowsHandler_OffIs404(t *testing.T) {
	h := newTestFlows("")
	for _, p := range []string{"/api/v1/flows/status", "/api/v1/flows/top?window=live", "/api/v1/flows/vm?namespace=a&name=b&window=live"} {
		rec := flowsGet(h, p)
		code, msg := "", ""
		if rec.Code == 404 {
			code, msg = errParts(t, rec)
		}
		if rec.Code != 404 || code != "FLOW_MONITORING_OFF" || msg != "flow monitoring is not switched on" {
			t.Fatalf("%s: %d %s", p, rec.Code, rec.Body)
		}
	}
}

func TestFlowsHandler_CollectorDownIs503(t *testing.T) {
	stub := newFlowsStub(t, `{}`)
	h := newTestFlows(stub.srv.URL)
	stub.srv.Close()
	rec := flowsGet(h, "/api/v1/flows/status")
	if rec.Code != 503 || !strings.Contains(errText(t, rec), "flow collector") {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

func TestFlowsHandler_SendsBearerToken(t *testing.T) {
	stub := newFlowsStub(t, `{}`)
	flowsGet(newTestFlows(stub.srv.URL), "/api/v1/flows/status")
	if stub.auth() != "Bearer secret-token" {
		t.Fatalf("Authorization = %q", stub.auth())
	}
}

func TestFlowsHandler_Collector401Is503(t *testing.T) {
	stub := newFlowsStub(t, `{"error":"a valid bearer token is required"}`)
	stub.code = http.StatusUnauthorized
	rec := flowsGet(newTestFlows(stub.srv.URL), "/api/v1/flows/status")
	if rec.Code != 503 {
		t.Fatalf("status = %d, want 503", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "secret-token") {
		t.Fatal("token leaked")
	}
}

func TestFlowsHandler_CollectorErrorMapping(t *testing.T) {
	cases := []struct {
		name       string
		status     int
		body       string
		wantStatus int
		wantCode   string
		wantMsg    string
	}{
		{"400 echoes message", 400, `{"error":"from must be before to"}`, 400, "BAD_REQUEST", "from must be before to"},
		{"404 fixed", 404, `{"error":"internal path /data/x"}`, 404, "COLLECTOR_ERROR", "the flow collector could not answer"},
		{"500 fixed", 500, `{"error":"boom /var/lib"}`, 500, "COLLECTOR_ERROR", "the flow collector could not answer"},
		{"204 is bad reply", 204, ``, 502, "COLLECTOR_BAD_REPLY", "the flow collector sent a reply the console cannot read"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			stub := newFlowsStub(t, c.body)
			stub.code = c.status
			rec := flowsGet(newTestFlows(stub.srv.URL), "/api/v1/flows/status")
			code, msg := "", ""
			if rec.Body.Len() > 0 {
				code, msg = errParts(t, rec)
			}
			if rec.Code != c.wantStatus || code != c.wantCode || msg != c.wantMsg {
				t.Fatalf("got %d %q %q: %s", rec.Code, code, msg, rec.Body)
			}
		})
	}
}

func TestFlowsHandler_GETOnly(t *testing.T) {
	h := newTestFlows(newFlowsStub(t, `{}`).srv.URL)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/flows/status", nil))
	if rec.Code != 405 {
		t.Fatalf("status = %d", rec.Code)
	}
}

func TestFlowsHandler_CollectorDownCode(t *testing.T) {
	stub := newFlowsStub(t, `{}`)
	h := newTestFlows(stub.srv.URL)
	stub.srv.Close()
	if code, _ := errParts(t, flowsGet(h, "/api/v1/flows/status")); code != "COLLECTOR_UNAVAILABLE" {
		t.Fatalf("code = %q", code)
	}
}

func TestFlowsHandler_ReplyTooLargeIs502(t *testing.T) {
	stub := newFlowsStub(t, `{"pad":"`+strings.Repeat("x", flowsMaxBody)+`"}`)
	rec := flowsGet(newTestFlows(stub.srv.URL), "/api/v1/flows/status")
	if code, _ := errParts(t, rec); rec.Code != 502 || code != "COLLECTOR_REPLY_TOO_LARGE" {
		t.Fatalf("%d %s", rec.Code, code)
	}
}

func TestFlowsHandler_NonObjectReplyIs502(t *testing.T) {
	for _, body := range []string{`[1,2]`, `null`, `not json`} {
		stub := newFlowsStub(t, body)
		rec := flowsGet(newTestFlows(stub.srv.URL), "/api/v1/flows/top?window=live")
		if code, _ := errParts(t, rec); rec.Code != 502 || code != "COLLECTOR_BAD_REPLY" {
			t.Fatalf("%s: %d %s", body, rec.Code, rec.Body)
		}
	}
}

func TestFlowsHandler_CancelledContextStopsCall(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(func() { close(release); srv.Close() })
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan *httptest.ResponseRecorder)
	go func() {
		rec := httptest.NewRecorder()
		newTestFlows(srv.URL).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/flows/status", nil).WithContext(ctx))
		done <- rec
	}()
	cancel()
	select {
	case rec := <-done:
		if rec.Code != 503 {
			t.Fatalf("status = %d", rec.Code)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("a cancelled request did not stop the collector call")
	}
}

// slowCollector answers after delay, or gives up when the call is cancelled.
func slowCollector(t *testing.T, delay time.Duration) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(delay):
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"rows":[]}`))
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// Ruling 25: a window longer than 24 hours gets the long timeout, and a
// timeout is a plain 504 the console can show.
func TestFlowsHandler_TimeoutByWindowLength(t *testing.T) {
	h := newTestFlows(slowCollector(t, 150*time.Millisecond))
	h.shortTimeout, h.longTimeout = 50*time.Millisecond, 2*time.Second

	rec := flowsGet(h, "/api/v1/flows/vm?namespace=ns&name=a&from=2026-10-29T10:00:00Z&to=2026-10-29T11:00:00Z")
	code, msg := errParts(t, rec)
	if rec.Code != http.StatusGatewayTimeout || code != "WINDOW_TOO_LARGE" ||
		msg != "This window is too large to answer quickly. Choose a shorter one." {
		t.Errorf("1 hour window past the short timeout: %d %s %q", rec.Code, code, msg)
	}
	rec = flowsGet(h, "/api/v1/flows/top?from=2026-10-29T10:00:00Z&to=2026-10-29T11:00:00Z")
	if code, _ := errParts(t, rec); rec.Code != http.StatusGatewayTimeout || code != "WINDOW_TOO_LARGE" {
		t.Errorf("top past the short timeout: %d %s", rec.Code, code)
	}
	if rec := flowsGet(h, "/api/v1/flows/vm?namespace=ns&name=a&from=2026-10-26T10:00:00Z&to=2026-10-29T10:00:00Z"); rec.Code != http.StatusOK {
		t.Errorf("3 day window within the long timeout: %d %s", rec.Code, rec.Body)
	}
	if rec := flowsGet(h, "/api/v1/flows/vm?namespace=ns&name=a&from=2026-10-28T10:00:00Z&to=2026-10-29T10:00:00Z"); rec.Code != http.StatusGatewayTimeout {
		t.Errorf("exactly 24 hours takes the short timeout: %d", rec.Code)
	}
}

func TestFlowsHandler_DefaultTimeouts(t *testing.T) {
	h := NewFlowsHandler("http://collector", "t")
	if h.shortTimeout != 10*time.Second || h.longTimeout != 60*time.Second {
		t.Errorf("timeouts = %v / %v, want 10s / 60s", h.shortTimeout, h.longTimeout)
	}
}
