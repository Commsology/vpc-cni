package flow

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func testRows(n int) []Row {
	rows := make([]Row, n)
	for i := range rows {
		rows[i] = Row{
			Minute: t0, VM: VMRef{Namespace: "ns", Name: "vm", Network: "ns/net"},
			ServicePort: uint16(80 + i), Proto: 6, Initiator: InitiatorVM, BytesOut: uint64(i + 1), Node: "w1",
		}
	}
	return rows
}

func newTestCL(url string) *CloudLogs {
	cl := NewCloudLogs(CloudLogsConfig{
		Endpoint: url, App: "vpc-cni", Subsystem: "flow",
		Token: func(context.Context) (string, error) { return "tok", nil },
		Now:   func() time.Time { return t0 },
	})
	cl.sleep = func(context.Context, time.Duration) error { return nil }
	return cl
}

func TestCloudLogs_PostsOneBatchPerFlush(t *testing.T) {
	var mu sync.Mutex
	var posts int
	var auth, path string
	var items []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		defer mu.Unlock()
		posts++
		auth, path = r.Header.Get("Authorization"), r.URL.Path
		_ = json.Unmarshal(b, &items)
	}))
	defer srv.Close()
	cl := newTestCL(srv.URL)
	if err := cl.Send(context.Background(), testRows(3)); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if posts != 1 || path != "/logs/v1/singles" || auth != "Bearer tok" || len(items) != 3 {
		t.Fatalf("posts=%d path=%s auth=%s items=%d", posts, path, auth, len(items))
	}
	it := items[0]
	if it["applicationName"] != "vpc-cni" || it["subsystemName"] != "flow" || it["severity"] != float64(3) {
		t.Fatalf("item = %v", it)
	}
	// IBM's documented field for the payload is "text".
	text, ok := it["text"].(map[string]any)
	if !ok || text["servicePort"] != float64(80) || text["node"] != "w1" {
		t.Fatalf("text = %v", it["text"])
	}
	if st := cl.Status(); !st.Enabled || st.Queued != 0 || !st.LastSend.Equal(t0) || !st.LastError.IsZero() {
		t.Fatalf("status = %+v", st)
	}
}

func TestCloudLogs_RetriesWithBackoffThenKeepsQueue(t *testing.T) {
	var mu sync.Mutex
	var calls, okBodies int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		calls++
		if calls <= 3 {
			http.Error(w, "boom", 500)
			return
		}
		okBodies++
	}))
	defer srv.Close()
	cl := newTestCL(srv.URL)
	var sleeps []time.Duration
	cl.sleep = func(_ context.Context, d time.Duration) error { sleeps = append(sleeps, d); return nil }

	if err := cl.Send(context.Background(), testRows(2)); err == nil {
		t.Fatal("want error after 500s")
	}
	st := cl.Status()
	if st.LastError.IsZero() || st.LastErrorText == "" || st.Queued != 1 {
		t.Fatalf("status after failure = %+v", st)
	}
	if len(sleeps) != 2 || sleeps[1] <= sleeps[0] {
		t.Fatalf("backoff = %v", sleeps)
	}
	if err := cl.Send(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	st = cl.Status()
	mu.Lock()
	defer mu.Unlock()
	if okBodies != 1 || st.Queued != 0 || !st.LastError.IsZero() || st.LastErrorText != "" {
		t.Fatalf("ok=%d status=%+v", okBodies, st)
	}
}

func TestCloudLogs_QueueCappedAt60Batches(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "down", http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	cl := newTestCL(srv.URL)
	for i := 0; i < 62; i++ {
		_ = cl.Send(context.Background(), testRows(1))
	}
	st := cl.Status()
	if st.Queued != 60 || st.Dropped != 2 {
		t.Fatalf("queued=%d dropped=%d", st.Queued, st.Dropped)
	}
}

func TestCloudLogs_SplitsLargeBatch(t *testing.T) {
	var mu sync.Mutex
	var counts, sizes []int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var items []json.RawMessage
		_ = json.Unmarshal(b, &items)
		mu.Lock()
		counts, sizes = append(counts, len(items)), append(sizes, len(b))
		mu.Unlock()
	}))
	defer srv.Close()
	cl := newTestCL(srv.URL)
	if err := cl.Send(context.Background(), testRows(2500)); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(counts) != 3 || counts[0] != 1000 || counts[1] != 1000 || counts[2] != 500 {
		t.Fatalf("chunks = %v", counts)
	}
	for _, s := range sizes {
		if s > MaxChunkBytes {
			t.Fatalf("chunk of %d bytes", s)
		}
	}
	if st := cl.Status(); st.Queued != 0 || st.Dropped != 0 {
		t.Fatalf("status = %+v", st)
	}
}

func TestCloudLogs_SplitsBySize(t *testing.T) {
	var mu sync.Mutex
	var sizes []int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		sizes = append(sizes, len(b))
		mu.Unlock()
	}))
	defer srv.Close()
	cl := newTestCL(srv.URL)
	rows := testRows(10)
	for i := range rows {
		rows[i].VM.Name = strings.Repeat("x", 300_000) // ~300 KB per item
	}
	if err := cl.Send(context.Background(), rows); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(sizes) < 2 {
		t.Fatalf("sizes = %v", sizes)
	}
	for _, s := range sizes {
		if s > MaxChunkBytes {
			t.Fatalf("chunk of %d bytes", s)
		}
	}
}

func TestCloudLogs_PermanentRejectIsDroppedNotBlocking(t *testing.T) {
	var mu sync.Mutex
	var calls []int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var items []json.RawMessage
		_ = json.Unmarshal(b, &items)
		mu.Lock()
		calls = append(calls, len(items))
		first := len(calls) == 1
		mu.Unlock()
		if first {
			http.Error(w, "too large", http.StatusRequestEntityTooLarge)
		}
	}))
	defer srv.Close()
	cl := newTestCL(srv.URL)
	err := cl.Send(context.Background(), testRows(1500))
	if err == nil {
		t.Fatal("want the rejection reported")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(calls) != 2 || calls[0] != 1000 || calls[1] != 500 {
		t.Fatalf("calls = %v", calls)
	}
	st := cl.Status()
	if st.Dropped != 1 || st.Queued != 0 || st.LastError.IsZero() || st.LastErrorText == "" {
		t.Fatalf("status = %+v", st)
	}
}

func TestCloudLogs_QueueCappedOnNon503Error(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "broken", 500)
	}))
	defer srv.Close()
	cl := newTestCL(srv.URL)
	for i := 0; i < 65; i++ {
		_ = cl.Send(context.Background(), testRows(1))
	}
	if st := cl.Status(); st.Queued != 60 || st.Dropped != 5 {
		t.Fatalf("status = %+v", st)
	}
}

// Ruling 24: CloudLogsBytes is what one row costs in a request body, and the
// sender counts the bytes it actually sent in the last 24 hours.
func TestCloudLogs_CountsBytesSent(t *testing.T) {
	var mu sync.Mutex
	var got int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		got += int64(len(b))
		mu.Unlock()
	}))
	defer srv.Close()
	now := t0
	cl := NewCloudLogs(CloudLogsConfig{
		Endpoint: srv.URL, App: CloudLogsApp, Subsystem: CloudLogsSubsystem,
		Token: func(context.Context) (string, error) { return "tok", nil },
		Now:   func() time.Time { return now },
	})
	rows := testRows(3)
	if err := cl.Send(context.Background(), rows); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	sent := got
	mu.Unlock()
	if cl.BytesSent24h() != sent {
		t.Errorf("BytesSent24h = %d, want the %d bytes posted", cl.BytesSent24h(), sent)
	}
	// One request body is "[" + items joined by "," + "]".
	if est := CloudLogsBytes(rows); est != sent-1 {
		t.Errorf("CloudLogsBytes = %d, want %d (body less its closing bracket)", est, sent-1)
	}
	now = t0.Add(25 * time.Hour)
	if cl.BytesSent24h() != 0 {
		t.Errorf("a day later BytesSent24h = %d, want 0", cl.BytesSent24h())
	}
}
