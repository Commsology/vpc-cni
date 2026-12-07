package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/IBM/rovs-vpc-cni-lite/pkg/flow"
)

var (
	tfB      = flow.VMRef{Namespace: "ns", Name: "tf-b", Network: "ns/net"}
	tfBAddr  = netip.MustParseAddr("10.250.3.11")
	internet = netip.MustParseAddr("198.51.100.73")
)

type testCollector struct {
	*collector
	clock    *clock
	storeDir string
}

// newTestCollector builds a collector at 12:30 with tf-b on n1 and one stored
// row: 100 bytes in from the internet to tf-b:8080 at 11:50.
func newTestCollector(t *testing.T) *testCollector {
	t.Helper()
	clk := &clock{t: t0.Add(30 * time.Minute)}
	dir := filepath.Join(t.TempDir(), "rows")
	store, err := flow.OpenStore(flow.StoreOptions{Dir: dir, Now: clk.now})
	if err != nil {
		t.Fatal(err)
	}
	stored := flow.Row{Minute: t0.Add(-10 * time.Minute), VM: tfB, VMAddr: tfBAddr, Peer: internet,
		ServicePort: 8080, Proto: 6, Initiator: flow.InitiatorPeer, BytesIn: 100, PacketsIn: 2, Conns: 1, Node: "n1"}
	if err := store.Append([]flow.Row{stored}); err != nil {
		t.Fatal(err)
	}
	index := flow.NewVMIndex()
	index.Observe(flow.VMISnapshot{VMRef: flow.VMRef{Namespace: "ns", Name: "tf-b"}, Node: "n1", At: t0.Add(-time.Hour),
		Interfaces: []flow.VMIInterface{{Network: "ns/net", Addrs: []netip.Addr{tfBAddr}}}})
	cov := openTestCoverage(t)
	c := newCollector(collectorConfig{
		Store: store, Coverage: cov, Index: index, APIToken: testToken,
		Agents: newAgentTracker(cov, clk.now), Now: clk.now,
	})
	return &testCollector{collector: c, clock: clk, storeDir: dir}
}

// ingestLive feeds one 50-byte record from the internet to tf-b at 12:30:05.
func (tc *testCollector) ingestLive() {
	tc.ingest([]flow.Record{{Node: "n1", End: t0.Add(30*time.Minute + 5*time.Second),
		Src: internet, Dst: tfBAddr, SrcPort: 55984, DstPort: 8080, Proto: 6, Bytes: 50, Packets: 1}})
}

const testToken = "s3cret-test-token"

func get(t *testing.T, h http.Handler, url string, into any) int {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, url, nil)
	req.Header.Set("Authorization", "Bearer "+testToken)
	h.ServeHTTP(rec, req)
	if into != nil && rec.Code == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), into); err != nil {
			t.Fatalf("%s: bad JSON %q: %v", url, rec.Body.String(), err)
		}
	}
	return rec.Code
}

type vmBody struct {
	Rows          []flow.Row  `json:"rows"`
	Gaps          []flow.Gap  `json:"gaps"`
	HistoryFrom   time.Time   `json:"historyFrom"`
	DataAt        time.Time   `json:"dataAt"`
	RepairedHours []time.Time `json:"repairedHours"`
}

const vmURL = "/v1/vm?namespace=ns&name=tf-b&from=2026-10-29T11:00:00Z&to=2026-10-29T12:35:00Z"

func TestAPI_VMMergesLiveAndStore(t *testing.T) {
	tc := newTestCollector(t)
	tc.ingestLive()
	h := tc.routes()

	check := func(when string) {
		t.Helper()
		var body vmBody
		if code := get(t, h, vmURL, &body); code != http.StatusOK {
			t.Fatalf("%s: status %d", when, code)
		}
		if len(body.Rows) != 1 {
			t.Fatalf("%s: want 1 summed row, got %+v", when, body.Rows)
		}
		r := body.Rows[0]
		if r.BytesIn != 150 || r.PacketsIn != 3 || r.Peer != internet || r.ServicePort != 8080 || r.Initiator != flow.InitiatorPeer {
			t.Errorf("%s: row = %+v, want 150 bytes in from %v to port 8080", when, r, internet)
		}
		if !body.HistoryFrom.Equal(t0.Add(-time.Hour)) {
			t.Errorf("%s: historyFrom = %v, want 11:00", when, body.HistoryFrom)
		}
		if !body.DataAt.Equal(t0.Add(30*time.Minute + 5*time.Second)) {
			t.Errorf("%s: dataAt = %v, want the newest record's end", when, body.DataAt)
		}
		if body.Gaps == nil || body.RepairedHours == nil {
			t.Errorf("%s: gaps and repairedHours must be arrays, not null", when)
		}
	}
	check("before flush")

	// The minute closes and goes to the store: the answer must not change.
	tc.clock.set(t0.Add(31*time.Minute + 20*time.Second))
	tc.flush()
	check("after flush")
	if got, _ := tc.store.QueryVM(context.Background(), "ns", "tf-b", t0, t0.Add(time.Hour)); len(got) != 1 || got[0].BytesIn != 50 {
		t.Errorf("the flushed minute should be in the store, got %+v", got)
	}
}

func TestCollector_FailedAppendKeepsRowsLive(t *testing.T) {
	tc := newTestCollector(t)
	tc.ingestLive()
	h := tc.routes()

	// The 12:00 hour file cannot be created.
	if err := os.Chmod(tc.storeDir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(tc.storeDir, 0o700) })
	tc.clock.set(t0.Add(31*time.Minute + 20*time.Second))
	tc.flush()

	var status map[string]any
	get(t, h, "/v1/status", &status)
	if s, _ := status["storeError"].(string); s == "" {
		t.Errorf("status storeError is empty after a failed write: %v", status)
	}
	var body vmBody
	get(t, h, vmURL, &body)
	if len(body.Rows) != 1 || body.Rows[0].BytesIn != 150 {
		t.Errorf("rows after a failed write = %+v, want 150 bytes in (unsaved rows still shown)", body.Rows)
	}

	// The disk recovers: the kept rows are written and the error clears.
	if err := os.Chmod(tc.storeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	tc.clock.set(t0.Add(31*time.Minute + 30*time.Second))
	tc.flush()
	status = nil
	get(t, h, "/v1/status", &status)
	if s, _ := status["storeError"].(string); s != "" {
		t.Errorf("storeError = %q after a good write, want empty", s)
	}
	body = vmBody{}
	get(t, h, vmURL, &body)
	if len(body.Rows) != 1 || body.Rows[0].BytesIn != 150 {
		t.Errorf("rows after recovery = %+v, want 150 bytes in, counted once", body.Rows)
	}
}

func TestAPI_TopAndStatusShapes(t *testing.T) {
	tc := newTestCollector(t)
	tc.ingestLive()
	tc.agents.upsert(agentPod("agent-a", "n1", true, t0))
	h := tc.routes()

	var top map[string]json.RawMessage
	if code := get(t, h, "/v1/top?from=2026-10-29T11:00:00Z&to=2026-10-29T12:35:00Z&limit=5", &top); code != http.StatusOK {
		t.Fatalf("top status %d", code)
	}
	for _, k := range []string{"talkers", "gaps", "historyFrom", "repairedHours"} {
		if _, ok := top[k]; !ok {
			t.Errorf("top has no %q: %v", k, top)
		}
	}
	var talkers []flow.Talker
	if err := json.Unmarshal(top["talkers"], &talkers); err != nil {
		t.Fatal(err)
	}
	if len(talkers) != 1 || talkers[0].Bytes != 150 || talkers[0].Key.ServicePort != 8080 {
		t.Errorf("talkers = %+v, want one with 150 bytes on 8080 (store + live)", talkers)
	}

	var status map[string]json.RawMessage
	if code := get(t, h, "/v1/status", &status); code != http.StatusOK {
		t.Fatalf("status status %d", code)
	}
	for _, k := range []string{"cloudLogs", "bytesPerDay", "historyFrom", "agents", "repairedHours", "storeError", "coverageError"} {
		if _, ok := status[k]; !ok {
			t.Errorf("status has no %q: %v", k, status)
		}
	}
	var cl flow.CloudLogsStatus
	if err := json.Unmarshal(status["cloudLogs"], &cl); err != nil || cl.Enabled {
		t.Errorf("cloudLogs = %s, want enabled false", status["cloudLogs"])
	}
	var agents []map[string]any
	if err := json.Unmarshal(status["agents"], &agents); err != nil {
		t.Fatal(err)
	}
	if len(agents) != 1 || agents[0]["node"] != "n1" || agents[0]["ready"] != true || agents[0]["since"] != "2026-10-29T12:00:00Z" {
		t.Errorf("agents = %v, want n1 ready since 12:00", agents)
	}
	var bpd int64
	if err := json.Unmarshal(status["bytesPerDay"], &bpd); err != nil || bpd <= 0 {
		t.Errorf("bytesPerDay = %s, want a positive integer", status["bytesPerDay"])
	}
}

func TestAPI_WindowIn400s(t *testing.T) {
	h := newTestCollector(t).routes()
	cases := map[string]string{
		"from after to":  "from=2026-10-29T12:00:00Z&to=2026-10-29T11:00:00Z",
		"from equals to": "from=2026-10-29T12:00:00Z&to=2026-10-29T12:00:00Z",
		"over 7 days":    "from=2026-10-20T12:00:00Z&to=2026-10-29T12:00:00Z",
		"bad time":       "from=yesterday&to=2026-10-29T12:00:00Z",
		"missing to":     "from=2026-10-29T11:00:00Z",
		"not RFC 3339":   "from=2026-10-29+11:00&to=2026-10-29T12:00:00Z",
	}
	for name, q := range cases {
		for _, path := range []string{"/v1/vm?namespace=ns&name=tf-b&", "/v1/top?"} {
			if code := get(t, h, path+q, nil); code != http.StatusBadRequest {
				t.Errorf("%s %s: status %d, want 400", name, path, code)
			}
		}
	}
	ok := "from=2026-10-29T11:00:00Z&to=2026-10-29T12:00:00Z"
	if code := get(t, h, "/v1/vm?name=tf-b&"+ok, nil); code != http.StatusBadRequest {
		t.Errorf("vm without namespace: status %d, want 400", code)
	}
	if code := get(t, h, "/v1/top?limit=many&"+ok, nil); code != http.StatusBadRequest {
		t.Errorf("top with a bad limit: status %d, want 400", code)
	}
	if code := get(t, h, "/v1/top?"+"from=2026-10-22T12:00:00Z&to=2026-10-29T12:00:00Z", nil); code != http.StatusOK {
		t.Errorf("exactly 7 days: status %d, want 200", code)
	}
	rec := httptest.NewRecorder()
	post := httptest.NewRequest(http.MethodPost, "/v1/status", nil)
	post.Header.Set("Authorization", "Bearer "+testToken)
	h.ServeHTTP(rec, post)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST: status %d, want 405", rec.Code)
	}
}

var v1URLs = []string{vmURL, "/v1/top?from=2026-10-29T11:00:00Z&to=2026-10-29T12:35:00Z", "/v1/status"}

func TestAPI_RequiresBearerToken(t *testing.T) {
	h := newTestCollector(t).routes()
	for _, u := range v1URLs {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, u, nil))
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s without a token: status %d, want 401", u, rec.Code)
		}
		if strings.Contains(rec.Body.String(), testToken) {
			t.Errorf("%s: the 401 body names the token", u)
		}
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusOK {
		t.Errorf("/healthz without a token: status %d, want 200 (for probes)", rec.Code)
	}
}

func TestAPI_WrongTokenIs401(t *testing.T) {
	h := newTestCollector(t).routes()
	for _, auth := range []string{"Bearer wrong", "Bearer " + testToken + "x", "Basic " + testToken, testToken, "Bearer "} {
		for _, u := range v1URLs {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, u, nil)
			req.Header.Set("Authorization", auth)
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusUnauthorized {
				t.Errorf("%s with %q: status %d, want 401", u, auth, rec.Code)
			}
			if strings.Contains(rec.Body.String(), testToken) {
				t.Errorf("%s: the 401 body names the token", u)
			}
		}
	}
}

func TestAPI_StatusShowsDroppedRecords(t *testing.T) {
	tc := newTestCollector(t)
	r := &receiver{}
	r.unknown.Add(1)
	r.agentMismatch.Add(2)
	r.outOfRange.Add(3)
	tc.recv = r
	var status map[string]any
	get(t, tc.routes(), "/v1/status", &status)
	for k, want := range map[string]float64{"unknownAgentRecords": 1, "agentMismatchRecords": 2, "outOfRangeRecords": 3} {
		if status[k] != want {
			t.Errorf("status %s = %v, want %v", k, status[k], want)
		}
	}
}

func TestConfig_APITokenFileRequired(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	files := map[string]string{"/tok": "  abc123\n", "/empty": "\n", "/ns": "flows"}
	read := func(p string) ([]byte, error) {
		if v, ok := files[p]; ok {
			return []byte(v), nil
		}
		return nil, os.ErrNotExist
	}
	base := map[string]string{"AGENT_NAMESPACE": "flows"}
	if _, err := loadConfig(env(base), read); err == nil {
		t.Error("no FLOW_API_TOKEN_FILE: want an error")
	}
	base["FLOW_API_TOKEN_FILE"] = "/empty"
	if _, err := loadConfig(env(base), read); err == nil {
		t.Error("an empty token file: want an error")
	}
	base["FLOW_API_TOKEN_FILE"] = "/missing"
	if _, err := loadConfig(env(base), read); err == nil {
		t.Error("a missing token file: want an error")
	}
	base["FLOW_API_TOKEN_FILE"] = "/tok"
	c, err := loadConfig(env(base), read)
	if err != nil || c.APIToken != "abc123" {
		t.Errorf("token = %q, err %v; want abc123 trimmed", c.APIToken, err)
	}
	if err != nil && strings.Contains(err.Error(), "abc123") {
		t.Error("an error names the token")
	}
}

func TestCollector_CleanupErrorDoesNotRewriteRows(t *testing.T) {
	clk := &clock{t: t0.Add(30 * time.Minute)}
	dir := filepath.Join(t.TempDir(), "rows")
	store, err := flow.OpenStore(flow.StoreOptions{Dir: dir, Retention: time.Hour, Now: clk.now})
	if err != nil {
		t.Fatal(err)
	}
	old := flow.Row{Minute: t0.Add(-10 * time.Minute), VM: tfB, VMAddr: tfBAddr, Peer: internet,
		ServicePort: 8080, Proto: 6, Initiator: flow.InitiatorPeer, BytesIn: 1, Node: "n1"}
	cur := old
	cur.Minute, cur.BytesIn = t0.Add(10*time.Minute), 100
	if err := store.Append([]flow.Row{old, cur}); err != nil {
		t.Fatal(err)
	}
	index := flow.NewVMIndex()
	index.Observe(flow.VMISnapshot{VMRef: flow.VMRef{Namespace: "ns", Name: "tf-b"}, Node: "n1", At: t0.Add(-time.Hour),
		Interfaces: []flow.VMIInterface{{Network: "ns/net", Addrs: []netip.Addr{tfBAddr}}}})
	cov := openTestCoverage(t)
	tc := &testCollector{collector: newCollector(collectorConfig{Store: store, Coverage: cov, Index: index,
		APIToken: testToken, Agents: newAgentTracker(cov, clk.now), Now: clk.now}), clock: clk, storeDir: dir}
	tc.ingestLive()

	// At 13:05 the 11:00 hour has expired but cannot be removed.
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	tc.clock.set(t0.Add(65*time.Minute + 20*time.Second))
	tc.flush()
	tc.clock.set(t0.Add(65*time.Minute + 30*time.Second))
	tc.flush()

	got, err := store.QueryVM(context.Background(), "ns", "tf-b", t0, t0.Add(time.Hour))
	if err != nil || len(got) != 1 || got[0].BytesIn != 150 {
		t.Errorf("stored rows = %+v (err %v), want 150 bytes in: the live row written once", got, err)
	}
	var status map[string]any
	get(t, tc.routes(), "/v1/status", &status)
	if s, _ := status["storeError"].(string); s == "" {
		t.Errorf("storeError is empty; a failed cleanup must be visible")
	}
	if n, _ := status["storePending"].(float64); n != 0 {
		t.Errorf("storePending = %v, want 0: written rows must not be kept for retry", n)
	}
}

func TestCollector_FailingHourDoesNotHideLaterRows(t *testing.T) {
	clk := &clock{t: t0.Add(90 * time.Minute)} // 13:30
	dir := filepath.Join(t.TempDir(), "rows")
	store, err := flow.OpenStore(flow.StoreOptions{Dir: dir, Now: clk.now})
	if err != nil {
		t.Fatal(err)
	}
	row := func(m time.Time, bytesIn uint64) flow.Row {
		return flow.Row{Minute: m, VM: tfB, VMAddr: tfBAddr, Peer: internet, ServicePort: 8080, Proto: 6,
			Initiator: flow.InitiatorPeer, BytesIn: bytesIn, PacketsIn: 1, Node: "n1", ClientPort: 55984}
	}
	// The 13:00 hour file exists; the 12:00 one does not and cannot be made.
	other := row(t0.Add(65*time.Minute), 1)
	other.Peer = netip.MustParseAddr("192.0.2.1")
	if err := store.Append([]flow.Row{other}); err != nil {
		t.Fatal(err)
	}
	cov := openTestCoverage(t)
	tc := &testCollector{collector: newCollector(collectorConfig{Store: store, Coverage: cov, Index: flow.NewVMIndex(),
		APIToken: testToken, Agents: newAgentTracker(cov, clk.now), Now: clk.now}), clock: clk, storeDir: dir}
	tc.agg.Add([]flow.Row{row(t0.Add(50*time.Minute), 10), row(t0.Add(90*time.Minute), 20)}) // 12:50 and 13:30
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })

	const u = "/v1/vm?namespace=ns&name=tf-b&from=2026-10-29T12:00:00Z&to=2026-10-29T14:00:00Z"
	check := func(when string) {
		t.Helper()
		var body vmBody
		get(t, tc.routes(), u, &body)
		var got uint64
		for _, r := range body.Rows {
			if r.Peer == internet {
				got += r.BytesIn
			}
		}
		if got != 30 {
			t.Errorf("%s: bytes in from %v = %d, want 30 (12:50 unwritten + 13:30 written, each once)", when, internet, got)
		}
	}
	clk.set(t0.Add(91*time.Minute + 20*time.Second))
	tc.flush()
	check("12:00 hour failing")
	clk.set(t0.Add(91*time.Minute + 30*time.Second))
	tc.flush()
	check("still failing")

	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	clk.set(t0.Add(91*time.Minute + 40*time.Second))
	tc.flush()
	check("after recovery")
}

func TestCollector_NoDoubleCountWhenFlushDuringQuery(t *testing.T) {
	tc := newTestCollector(t)
	tc.ingestLive()
	h := tc.routes()

	// The 12:30 minute closes but cannot be written: it waits in memory.
	if err := os.Chmod(tc.storeDir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(tc.storeDir, 0o700) })
	tc.clock.set(t0.Add(31*time.Minute + 20*time.Second))
	tc.flush()
	if err := os.Chmod(tc.storeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	tc.clock.set(t0.Add(31*time.Minute + 30*time.Second))

	// Between the snapshot of memory and the store read, a flush that now
	// writes the waiting rows tries to run.
	var once sync.Once
	tc.afterSnapshot = func() {
		once.Do(func() {
			done := make(chan struct{})
			go func() { tc.flush(); close(done) }()
			select {
			case <-done:
			case <-time.After(100 * time.Millisecond):
			}
		})
	}
	var body vmBody
	get(t, h, vmURL, &body)
	if len(body.Rows) != 1 || body.Rows[0].BytesIn != 150 {
		t.Errorf("rows = %+v, want 150 bytes in, counted once", body.Rows)
	}
	eventually(t, "the blocked flush to finish", func() bool {
		got, _ := tc.store.QueryVM(context.Background(), "ns", "tf-b", t0, t0.Add(time.Hour))
		return len(got) == 1
	})
	body = vmBody{}
	tc.afterSnapshot = nil
	get(t, h, vmURL, &body)
	if len(body.Rows) != 1 || body.Rows[0].BytesIn != 150 {
		t.Errorf("rows after the flush = %+v, want 150 bytes in", body.Rows)
	}
}

func TestAPI_StoreErrorDoesNotLeakDetail(t *testing.T) {
	tc := newTestCollector(t)
	// Make the stored hour unreadable.
	path := filepath.Join(tc.storeDir, "rows-2026102911.jsonl.gz")
	if err := os.Chmod(path, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(path, 0o644) })
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, vmURL, nil)
	req.Header.Set("Authorization", "Bearer "+testToken)
	tc.routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status %d, want 500", rec.Code)
	}
	if strings.Contains(rec.Body.String(), tc.storeDir) || strings.Contains(rec.Body.String(), "rows-") {
		t.Errorf("body %q names a file path", rec.Body.String())
	}
}

// Ruling 23: a record whose address has two holders on its node is dropped
// and counted, never given to either VM.
func TestAPI_StatusCountsAmbiguousAddressRecords(t *testing.T) {
	tc := newTestCollector(t)
	tc.index.Observe(flow.VMISnapshot{VMRef: flow.VMRef{Namespace: "ns", Name: "twin"}, Node: "n1", At: t0.Add(-time.Hour),
		Interfaces: []flow.VMIInterface{{Network: "ns/other", Addrs: []netip.Addr{tfBAddr}}}})
	tc.ingestLive()
	var status map[string]any
	get(t, tc.routes(), "/v1/status", &status)
	if status["ambiguousAddressRecords"] != float64(1) {
		t.Errorf("ambiguousAddressRecords = %v, want 1", status["ambiguousAddressRecords"])
	}
	var body vmBody
	get(t, tc.routes(), vmURL, &body)
	if len(body.Rows) != 1 || body.Rows[0].BytesIn != 100 {
		t.Errorf("rows = %+v, want only the stored 100 bytes", body.Rows)
	}
}

// Ruling 25: hour files wholly before the cold boundary are decoded without
// the hand-over lock, so a long window does not hold up the flush. The newer
// hours are read under it.
func TestCollector_OldHoursAreReadWithoutTheLock(t *testing.T) {
	tc := newTestCollector(t) // 12:30, mark 12:30: cold before 12:00
	type call struct {
		from, to time.Time
		locked   bool
	}
	var calls []call
	_, err := tc.query(context.Background(), t0.Add(-time.Hour), t0.Add(35*time.Minute), func(_ context.Context, from, to time.Time) error {
		locked := !tc.mu.TryLock()
		if !locked {
			tc.mu.Unlock()
		}
		calls = append(calls, call{from, to, locked})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []call{{t0, t0.Add(30 * time.Minute), true}, {t0.Add(-time.Hour), t0, false}}
	if len(calls) != 2 || calls[0] != want[0] || calls[1] != want[1] {
		t.Errorf("reads = %+v, want %+v (12:00-12:30 under the lock, 11:00-12:00 without)", calls, want)
	}
}

// A row waiting in memory for an old hour keeps that hour under the lock: a
// flush between the two reads writes it, and it must still count once.
func TestCollector_PendingRowInOldHourCountsOnce(t *testing.T) {
	tc := newTestCollector(t)
	late := flow.Row{Minute: t0.Add(-40 * time.Minute), VM: tfB, VMAddr: tfBAddr, Peer: internet,
		ServicePort: 8080, Proto: 6, Initiator: flow.InitiatorPeer, BytesIn: 7, PacketsIn: 1, Node: "n1"}
	late.Minute = t0.Add(-100 * time.Minute) // 10:20: its hour has no file yet
	tc.agg.Add([]flow.Row{late})
	if err := os.Chmod(tc.storeDir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(tc.storeDir, 0o700) })
	tc.clock.set(t0.Add(31*time.Minute + 20*time.Second))
	tc.flush() // the 10:20 row now waits in memory
	if err := os.Chmod(tc.storeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	tc.beforeCold = func() { tc.flush() } // writes it between the two reads
	const u = "/v1/vm?namespace=ns&name=tf-b&from=2026-10-29T10:00:00Z&to=2026-10-29T12:35:00Z"
	var body vmBody
	get(t, tc.routes(), u, &body)
	if len(body.Rows) != 1 || body.Rows[0].BytesIn != 107 {
		t.Errorf("rows = %+v, want 107 bytes in (100 stored + 7 late), each once", body.Rows)
	}
	if got, _ := tc.store.QueryVM(context.Background(), "ns", "tf-b", t0.Add(-2*time.Hour), t0); len(got) != 1 || got[0].BytesIn != 107 {
		t.Errorf("the flush between the reads should have written the late row, store has %+v", got)
	}
}

// Ruling 24: with Cloud Logs on, the status also gives the bytes actually sent.
func TestAPI_StatusCloudLogsBytesSent(t *testing.T) {
	tc := newTestCollector(t)
	var status map[string]any
	get(t, tc.routes(), "/v1/status", &status)
	if _, ok := status["cloudLogsBytesSent24h"]; ok {
		t.Errorf("Cloud Logs off: status has cloudLogsBytesSent24h = %v", status["cloudLogsBytesSent24h"])
	}
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	t.Cleanup(srv.Close)
	tc.cloud = flow.NewCloudLogs(flow.CloudLogsConfig{Endpoint: srv.URL, App: flow.CloudLogsApp, Subsystem: flow.CloudLogsSubsystem,
		Token: func(context.Context) (string, error) { return "t", nil }, Now: tc.clock.now})
	rows := []flow.Row{{Minute: t0, VM: tfB, Peer: internet, Proto: 6}}
	if err := tc.cloud.Send(context.Background(), rows); err != nil {
		t.Fatal(err)
	}
	status = nil
	get(t, tc.routes(), "/v1/status", &status)
	if n, _ := status["cloudLogsBytesSent24h"].(float64); n != float64(flow.CloudLogsBytes(rows)+1) {
		t.Errorf("cloudLogsBytesSent24h = %v, want %d", status["cloudLogsBytesSent24h"], flow.CloudLogsBytes(rows)+1)
	}
}

// vmiOf is a running VM instance of tf-b on node with one managed network
// ns/net, reporting addrs.
func vmiOf(node string, addrs ...any) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"metadata": map[string]any{"namespace": "ns", "name": "tf-b"},
		"spec":     map[string]any{"networks": []any{map[string]any{"name": "n", "multus": map[string]any{"networkName": "net"}}}},
		"status": map[string]any{"phase": "Running", "nodeName": node,
			"interfaces": []any{map[string]any{"name": "n", "ipAddresses": addrs}}},
	}}
}

type vmUnknownBody struct {
	UnknownAddressNetworks []string    `json:"unknownAddressNetworks"`
	Gaps                   []flow.Gap  `json:"gaps"`
	RepairedHours          []time.Time `json:"repairedHours"`
}

// Ruling 22: a managed network with no known address is named in /v1/vm, so
// the console never shows it as quiet.
func TestAPI_VMUnknownAddressNetworks(t *testing.T) {
	tc := newTestCollector(t)
	var body vmUnknownBody
	get(t, tc.routes(), vmURL, &body)
	if body.UnknownAddressNetworks == nil || len(body.UnknownAddressNetworks) != 0 {
		t.Errorf("no tracker: unknownAddressNetworks = %#v, want []", body.UnknownAddressNetworks)
	}
	tc.vmis = newVMITracker(tc.index, tc.cov, tc.clock.now)
	tc.vmis.upsert(vmiOf("n1"))
	body = vmUnknownBody{}
	get(t, tc.routes(), vmURL, &body)
	if len(body.UnknownAddressNetworks) != 1 || body.UnknownAddressNetworks[0] != "ns/net" {
		t.Errorf("unknownAddressNetworks = %v, want [ns/net]", body.UnknownAddressNetworks)
	}
}

// /v1/vm gives gaps only for nodes that ran the VM in the window. Before the
// collector started its index knows nothing, so those gaps all stay.
func TestAPI_VMGapsOnlyForNodesThatRanIt(t *testing.T) {
	tc := newTestCollector(t) // started 12:30; tf-b on n1
	for _, n := range []string{"n1", "n2"} {
		tc.cov.AgentReady(n, true, t0)
	}
	tc.cov.AgentReady("n2", false, t0.Add(10*time.Minute)) // 12:10, before the start
	tc.cov.AgentReady("n2", true, t0.Add(15*time.Minute))
	tc.cov.AgentReady("n1", false, t0.Add(32*time.Minute))
	tc.cov.AgentReady("n2", false, t0.Add(32*time.Minute))
	tc.clock.set(t0.Add(34 * time.Minute))
	var body vmUnknownBody
	get(t, tc.routes(), vmURL, &body)
	var got []string
	for _, g := range body.Gaps {
		got = append(got, g.Node+"@"+g.From.Format("15:04"))
	}
	if strings.Join(got, ",") != "n1@12:32,n2@12:10" {
		t.Errorf("gaps = %v, want n1@12:32 (ran tf-b) and n2@12:10 (before the start), not n2@12:32", got)
	}
	var top struct{ Gaps []flow.Gap }
	get(t, tc.routes(), "/v1/top?from=2026-10-29T11:00:00Z&to=2026-10-29T12:35:00Z", &top)
	if len(top.Gaps) != 3 {
		t.Errorf("top gaps = %+v, want all three", top.Gaps)
	}
}

// The damaged-hours list in a window answer holds only hours inside it.
func TestAPI_RepairedHoursInsideWindowOnly(t *testing.T) {
	tc := newTestCollector(t) // a stored row at 11:50
	path := filepath.Join(tc.storeDir, "rows-2026102911.jsonl.gz")
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.Write([]byte{0x1f, 0x8b, 0x08, 0, 0}) // a cut-off member
	_ = f.Close()
	if tc.store, err = flow.OpenStore(flow.StoreOptions{Dir: tc.storeDir, Now: tc.clock.now}); err != nil {
		t.Fatal(err)
	}
	var body vmUnknownBody
	get(t, tc.routes(), "/v1/vm?namespace=ns&name=tf-b&from=2026-10-29T12:00:00Z&to=2026-10-29T12:35:00Z", &body)
	if body.RepairedHours == nil || len(body.RepairedHours) != 0 {
		t.Errorf("12:00-12:35: repairedHours = %#v, want []", body.RepairedHours)
	}
	body = vmUnknownBody{}
	get(t, tc.routes(), "/v1/vm?namespace=ns&name=tf-b&from=2026-10-29T11:30:00Z&to=2026-10-29T12:35:00Z", &body)
	if len(body.RepairedHours) != 1 || !body.RepairedHours[0].Equal(t0.Add(-time.Hour)) {
		t.Errorf("11:30-12:35: repairedHours = %v, want [11:00]", body.RepairedHours)
	}
	var top struct{ RepairedHours []time.Time }
	get(t, tc.routes(), "/v1/top?from=2026-10-29T12:00:00Z&to=2026-10-29T12:35:00Z", &top)
	if len(top.RepairedHours) != 0 {
		t.Errorf("top 12:00-12:35: repairedHours = %v, want none", top.RepairedHours)
	}
}

// A VM address inside flowMonitoring.internalRanges is warned about: the
// agent drops its traffic with other internal addresses.
func TestAPI_StatusWarnsVMAddressInInternalRanges(t *testing.T) {
	tc := newTestCollector(t)
	tc.vmis = newVMITracker(tc.index, tc.cov, tc.clock.now)
	tc.vmis.internal = []netip.Prefix{netip.MustParsePrefix("10.250.0.0/16")}
	tc.vmis.upsert(vmiOf("n1", "10.250.3.11"))
	var status struct {
		VMAddressInInternalRanges []string `json:"vmAddressInInternalRanges"`
	}
	get(t, tc.routes(), "/v1/status", &status)
	if len(status.VMAddressInInternalRanges) != 1 || status.VMAddressInInternalRanges[0] != "ns/tf-b 10.250.3.11" {
		t.Errorf("vmAddressInInternalRanges = %v, want [ns/tf-b 10.250.3.11]", status.VMAddressInInternalRanges)
	}
}

func TestConfig_InternalRanges(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	read := func(string) ([]byte, error) { return []byte("tok"), nil }
	base := map[string]string{"AGENT_NAMESPACE": "flows", "FLOW_API_TOKEN_FILE": "/tok", "INTERNAL_RANGES": "172.23.0.0/16, 10.128.0.0/14"}
	c, err := loadConfig(env(base), read)
	if err != nil || len(c.InternalRanges) != 2 || c.InternalRanges[1] != netip.MustParsePrefix("10.128.0.0/14") {
		t.Errorf("ranges = %v, err %v", c.InternalRanges, err)
	}
	base["INTERNAL_RANGES"] = "172.23.0.0/16,nonsense"
	if _, err := loadConfig(env(base), read); err == nil {
		t.Error("a bad range: want an error")
	}
}

// A read that panics must not leave the hand-over lock held.
func TestQuery_ReleasesLockWhenReadPanics(t *testing.T) {
	tc := newTestCollector(t)
	func() {
		defer func() { _ = recover() }()
		_, _ = tc.query(context.Background(), tc.mark.Add(-time.Minute), tc.mark, func(context.Context, time.Time, time.Time) error {
			panic("read failed")
		})
	}()
	if !tc.mu.TryLock() {
		t.Fatal("the hand-over lock is still held after a panic in read")
	}
	tc.mu.Unlock()
}
