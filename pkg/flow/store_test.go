package flow

import (
	"context"
	"errors"
	"io"
	"net/netip"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func storeRow(min time.Time, vm, peer string, port uint16, out, in uint64) Row {
	return Row{
		Minute:      min,
		VM:          VMRef{Namespace: "ns", Name: vm, Network: "ns/net"},
		Peer:        netip.MustParseAddr(peer),
		ServicePort: port,
		Proto:       6,
		Initiator:   InitiatorVM,
		BytesOut:    out,
		BytesIn:     in,
		Conns:       1,
		Node:        "w1",
	}
}

func openTest(t *testing.T, dir string, now time.Time, max int64) *Store {
	t.Helper()
	s, err := OpenStore(StoreOptions{
		Dir:      dir,
		MaxBytes: max,
		Now:      func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestStore_QueryVMAcrossHours(t *testing.T) {
	now := time.Date(2026, 10, 29, 12, 0, 0, 0, time.UTC)
	s := openTest(t, t.TempDir(), now, 0)
	m1 := time.Date(2026, 10, 29, 10, 59, 0, 0, time.UTC)
	m2 := time.Date(2026, 10, 29, 11, 1, 0, 0, time.UTC)
	if err := s.Append([]Row{storeRow(m1, "tf-d", "10.0.0.9", 443, 100, 10)}); err != nil {
		t.Fatal(err)
	}
	if err := s.Append([]Row{storeRow(m2, "tf-d", "10.0.0.9", 443, 200, 20), storeRow(m2, "other", "10.0.0.9", 443, 5, 5)}); err != nil {
		t.Fatal(err)
	}
	got, err := s.QueryVM(context.Background(), "ns", "tf-d", m1, m2.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("want 1 summed row, got %d: %+v", len(got), got)
	}
	r := got[0]
	if r.BytesOut != 300 || r.BytesIn != 30 || r.Conns != 2 {
		t.Errorf("sum = out %d in %d conns %d, want 300/30/2", r.BytesOut, r.BytesIn, r.Conns)
	}
	if !r.Minute.Equal(m1) {
		t.Errorf("Minute = %v, want first minute with data %v", r.Minute, m1)
	}
	// A window that ends before the second row excludes it.
	got, _ = s.QueryVM(context.Background(), "ns", "tf-d", m1, m1.Add(time.Minute))
	if len(got) != 1 || got[0].BytesOut != 100 {
		t.Errorf("narrow window = %+v, want only the 10:59 row", got)
	}
}

func TestStore_RetentionDropsOlderThan7Days(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 10, 29, 12, 30, 0, 0, time.UTC)
	s := openTest(t, dir, now, 0)
	old := now.Add(-7*24*time.Hour - 2*time.Hour)
	fresh := now.Add(-6 * 24 * time.Hour)
	if err := s.Append([]Row{storeRow(old, "a", "10.0.0.9", 443, 1, 1), storeRow(fresh, "a", "10.0.0.9", 443, 1, 1)}); err != nil {
		t.Fatal(err)
	}
	files, _ := filepath.Glob(filepath.Join(dir, "rows-*.jsonl.gz"))
	if len(files) != 1 {
		t.Fatalf("want 1 file after retention, got %v", files)
	}
	if got := s.HistoryFrom(); !got.Equal(fresh.Truncate(time.Hour)) {
		t.Errorf("HistoryFrom = %v, want %v", got, fresh.Truncate(time.Hour))
	}
}

func TestStore_SizeCapDropsOldestHourFirst(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 10, 29, 12, 30, 0, 0, time.UTC)
	s := openTest(t, dir, now, 1) // smaller than any one file
	h1 := time.Date(2026, 10, 29, 9, 0, 0, 0, time.UTC)
	h2 := h1.Add(time.Hour)
	if err := s.Append([]Row{storeRow(h1, "a", "10.0.0.9", 443, 1, 1)}); err != nil {
		t.Fatal(err)
	}
	if got := s.HistoryFrom(); !got.Equal(h1) {
		t.Fatalf("HistoryFrom = %v, want %v (newest file is never dropped)", got, h1)
	}
	if err := s.Append([]Row{storeRow(h2, "a", "10.0.0.9", 443, 1, 1)}); err != nil {
		t.Fatal(err)
	}
	files, _ := filepath.Glob(filepath.Join(dir, "rows-*.jsonl.gz"))
	if len(files) != 1 || filepath.Base(files[0]) != "rows-2026102910.jsonl.gz" {
		t.Fatalf("want only the newer hour file, got %v", files)
	}
	if got := s.HistoryFrom(); !got.Equal(h2) {
		t.Errorf("HistoryFrom = %v, want %v", got, h2)
	}
}

func TestStore_ReopenKeepsHistory(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 10, 29, 12, 30, 0, 0, time.UTC)
	m := time.Date(2026, 10, 29, 11, 15, 0, 0, time.UTC)
	s := openTest(t, dir, now, 0)
	if err := s.Append([]Row{storeRow(m, "a", "10.0.0.9", 443, 7, 3)}); err != nil {
		t.Fatal(err)
	}
	if err := s.Append([]Row{storeRow(m, "a", "10.0.0.9", 443, 1, 1)}); err != nil {
		t.Fatal(err)
	}
	s2 := openTest(t, dir, now, 0)
	if got := s2.HistoryFrom(); !got.Equal(m.Truncate(time.Hour)) {
		t.Errorf("HistoryFrom = %v", got)
	}
	got, err := s2.QueryVM(context.Background(), "ns", "a", m, m.Add(time.Minute))
	if err != nil || len(got) != 1 || got[0].BytesOut != 8 {
		t.Errorf("after reopen: %+v, %v (two appended members must both read)", got, err)
	}
}

func TestStore_RowsKeepVMNameAtWriteTime(t *testing.T) {
	now := time.Date(2026, 10, 29, 12, 30, 0, 0, time.UTC)
	s := openTest(t, t.TempDir(), now, 0)
	m := time.Date(2026, 10, 29, 11, 15, 0, 0, time.UTC)
	peer := VMRef{Namespace: "ns", Name: "old-peer", Network: "ns/net"}
	r := storeRow(m, "old-name", "10.0.0.9", 443, 1, 1)
	r.PeerVM = &peer
	if err := s.Append([]Row{r}); err != nil {
		t.Fatal(err)
	}
	got, err := s.QueryVM(context.Background(), "ns", "old-name", m, m.Add(time.Minute))
	if err != nil || len(got) != 1 {
		t.Fatalf("%+v, %v", got, err)
	}
	if got[0].VM.Name != "old-name" || got[0].PeerVM == nil || got[0].PeerVM.Name != "old-peer" {
		t.Errorf("names changed: %+v", got[0])
	}
}

func TestStore_TopCountsVMtoVMConversationOnce(t *testing.T) {
	now := time.Date(2026, 10, 29, 12, 30, 0, 0, time.UTC)
	s := openTest(t, t.TempDir(), now, 0)
	m := time.Date(2026, 10, 29, 11, 15, 0, 0, time.UTC)
	d := VMRef{Namespace: "ns", Name: "tf-d", Network: "ns/net"}
	b := VMRef{Namespace: "ns", Name: "tf-b", Network: "ns/net"}
	dAddr, bAddr := netip.MustParseAddr("10.0.0.4"), netip.MustParseAddr("10.0.0.2")

	// d calls b on 443: request 100 bytes d->b, reply 900 bytes b->d.
	// Attribute gives each side a mirrored row per record.
	dView := Row{Minute: m, VM: d, VMAddr: dAddr, Peer: bAddr, PeerVM: &b, ServicePort: 443, Proto: 6,
		Initiator: InitiatorVM, BytesOut: 100, PacketsOut: 1, BytesIn: 900, PacketsIn: 9, Conns: 1, Node: "w1"}
	bView := Row{Minute: m, VM: b, VMAddr: bAddr, Peer: dAddr, PeerVM: &d, ServicePort: 443, Proto: 6,
		Initiator: InitiatorPeer, BytesOut: 900, PacketsOut: 9, BytesIn: 100, PacketsIn: 1, Conns: 1, Node: "w2"}
	// An unrelated, bigger talker to a non-VM peer.
	ext := storeRow(m, "tf-d", "192.0.2.7", 80, 5000, 5000)
	ext.PacketsOut = 50
	if err := s.Append([]Row{dView, bView, ext}); err != nil {
		t.Fatal(err)
	}

	got, err := s.Top(context.Background(), m, m.Add(time.Minute), 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("want 2 talkers, got %d: %+v", len(got), got)
	}
	if got[0].Bytes != 10000 {
		t.Errorf("first talker Bytes = %d, want 10000 (sorted by bytes)", got[0].Bytes)
	}
	vv := got[1]
	if vv.Bytes != 1000 || vv.Packets != 10 || vv.Conns != 1 {
		t.Errorf("vm-to-vm = bytes %d packets %d conns %d, want 1000/10/1", vv.Bytes, vv.Packets, vv.Conns)
	}
	if vv.Key.A != bAddr || vv.Key.B != dAddr || vv.Key.ServicePort != 443 {
		t.Errorf("key = %+v", vv.Key)
	}
	if vv.AVM == nil || vv.AVM.Name != "tf-b" || vv.BVM == nil || vv.BVM.Name != "tf-d" {
		t.Errorf("AVM/BVM = %+v / %+v", vv.AVM, vv.BVM)
	}
	if lim, _ := s.Top(context.Background(), m, m.Add(time.Minute), 1); len(lim) != 1 {
		t.Errorf("limit 1 returned %d", len(lim))
	}
}

func TestStore_TopOneSidedVMGetsRightKey(t *testing.T) {
	now := time.Date(2026, 10, 29, 12, 30, 0, 0, time.UTC)
	s := openTest(t, t.TempDir(), now, 0)
	m := time.Date(2026, 10, 29, 11, 15, 0, 0, time.UTC)
	r := storeRow(m, "tf-d", "192.0.2.7", 80, 10, 10)
	r.VMAddr = netip.MustParseAddr("10.0.0.4")
	if err := s.Append([]Row{r}); err != nil {
		t.Fatal(err)
	}
	got, err := s.Top(context.Background(), m, m.Add(time.Minute), 10)
	if err != nil || len(got) != 1 {
		t.Fatalf("%+v, %v", got, err)
	}
	if got[0].Key.A != r.VMAddr || got[0].Key.B != r.Peer || got[0].AVM == nil || got[0].AVM.Name != "tf-d" || got[0].BVM != nil {
		t.Errorf("talker = %+v", got[0])
	}
}

func TestStore_TruncatedHourStillQueries(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 10, 29, 12, 30, 0, 0, time.UTC)
	s := openTest(t, dir, now, 0)
	m := time.Date(2026, 10, 29, 11, 15, 0, 0, time.UTC)
	if err := s.Append([]Row{storeRow(m, "a", "10.0.0.9", 443, 7, 3)}); err != nil {
		t.Fatal(err)
	}
	if err := s.Append([]Row{storeRow(m, "a", "10.0.0.9", 80, 100, 100)}); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "rows-"+m.Format("2006010215")+".jsonl.gz")
	fi, _ := os.Stat(p)
	if err := os.Truncate(p, fi.Size()-20); err != nil {
		t.Fatal(err)
	}
	got, err := s.QueryVM(context.Background(), "ns", "a", m, m.Add(time.Minute))
	if err != nil {
		t.Fatalf("query failed: %v", err)
	}
	if len(got) != 1 || got[0].ServicePort != 443 || got[0].BytesOut != 7 {
		t.Errorf("got %+v, want only the row before the damage", got)
	}
}

func TestStore_HugeWindowIsClamped(t *testing.T) {
	now := time.Date(2026, 10, 29, 12, 30, 0, 0, time.UTC)
	s := openTest(t, t.TempDir(), now, 0)
	m := time.Date(2026, 10, 29, 11, 15, 0, 0, time.UTC)
	if err := s.Append([]Row{storeRow(m, "a", "10.0.0.9", 443, 7, 3)}); err != nil {
		t.Fatal(err)
	}
	from := time.Date(1, 1, 1, 0, 0, 0, 0, time.UTC)
	to := time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC)
	got, err := s.QueryVM(context.Background(), "ns", "a", from, to)
	if err != nil || len(got) != 1 || got[0].BytesOut != 7 {
		t.Fatalf("got %+v, %v", got, err)
	}
	if _, err := s.Top(context.Background(), from, to, 5); err != nil {
		t.Fatal(err)
	}
	if _, err := s.QueryVM(context.Background(), "ns", "a", to, from); err == nil {
		t.Error("reversed window: want an error")
	}
}

func TestStore_WindowBeforeHistoryIsEmptyNotError(t *testing.T) {
	now := time.Date(2026, 10, 29, 12, 30, 0, 0, time.UTC)
	s := openTest(t, t.TempDir(), now, 0)
	m := time.Date(2026, 10, 29, 11, 15, 0, 0, time.UTC)
	if err := s.Append([]Row{storeRow(m, "a", "10.0.0.9", 443, 7, 3)}); err != nil {
		t.Fatal(err)
	}
	from := now.Add(-30 * 24 * time.Hour)
	got, err := s.QueryVM(context.Background(), "ns", "a", from, from.Add(time.Hour))
	if err != nil || len(got) != 0 {
		t.Errorf("QueryVM = %+v, %v; want no rows, no error", got, err)
	}
	top, err := s.Top(context.Background(), from, from.Add(time.Hour), 5)
	if err != nil || len(top) != 0 {
		t.Errorf("Top = %+v, %v; want no rows, no error", top, err)
	}
}

// Ruling 24: BytesPerDay is the uncompressed JSON Cloud Logs would receive
// for the rows written in the last 24 hours, wrapper included, counted when
// they are written and kept across a reopen.
func TestStore_BytesPerDayIsCloudLogsVolume(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 10, 29, 12, 30, 0, 0, time.UTC)
	cur := now
	clk := &cur
	open := func() *Store {
		s, err := OpenStore(StoreOptions{Dir: dir, Now: func() time.Time { return *clk }})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	s := open()
	if got := s.BytesPerDay(); got != 0 {
		t.Fatalf("empty store BytesPerDay = %d", got)
	}
	first := []Row{storeRow(now.Add(-2*time.Hour), "a", "10.0.0.9", 443, 1, 1), storeRow(now.Add(-3*24*time.Hour), "a", "10.0.0.9", 443, 1, 1)}
	if err := s.Append(first); err != nil {
		t.Fatal(err)
	}
	want := CloudLogsBytes(first)
	if want < 400 {
		t.Fatalf("CloudLogsBytes = %d, want the uncompressed size of two wrapped rows", want)
	}
	if got := s.BytesPerDay(); got != want {
		t.Errorf("BytesPerDay = %d, want %d", got, want)
	}

	*clk = now.Add(20 * time.Hour)
	second := []Row{storeRow(clk.Add(-time.Minute), "b", "10.0.0.8", 80, 5, 5)}
	if err := open().Append(second); err != nil {
		t.Fatal(err)
	}
	if got := open().BytesPerDay(); got != want+CloudLogsBytes(second) {
		t.Errorf("after reopen BytesPerDay = %d, want %d", got, want+CloudLogsBytes(second))
	}
	*clk = now.Add(26 * time.Hour)
	if got := open().BytesPerDay(); got != CloudLogsBytes(second) {
		t.Errorf("a day later BytesPerDay = %d, want only the second write, %d", got, CloudLogsBytes(second))
	}
}

func hourPath(dir string, m time.Time) string {
	return filepath.Join(dir, "rows-"+m.Format("2006010215")+".jsonl.gz")
}

func TestStore_DamagedTailRepairedOnOpen(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 10, 29, 12, 30, 0, 0, time.UTC)
	m := time.Date(2026, 10, 29, 11, 15, 0, 0, time.UTC)
	s := openTest(t, dir, now, 0)
	if err := s.Append([]Row{storeRow(m, "a", "10.0.0.9", 443, 7, 3)}); err != nil {
		t.Fatal(err)
	}
	if err := s.Append([]Row{storeRow(m, "a", "10.0.0.9", 80, 100, 100)}); err != nil {
		t.Fatal(err)
	}
	p := hourPath(dir, m)
	fi, _ := os.Stat(p)
	if err := os.Truncate(p, fi.Size()-20); err != nil {
		t.Fatal(err)
	}

	s2 := openTest(t, dir, now, 0)
	if got := s2.RepairedHours(); len(got) != 1 || !got[0].Equal(m.Truncate(time.Hour)) {
		t.Fatalf("RepairedHours = %v", got)
	}
	if err := s2.Append([]Row{storeRow(m, "a", "10.0.0.9", 22, 1, 1)}); err != nil {
		t.Fatal(err)
	}
	got, err := s2.QueryVM(context.Background(), "ns", "a", m, m.Add(time.Minute))
	if err != nil || len(got) != 2 {
		t.Fatalf("got %+v, %v; want the earlier row and the new row", got, err)
	}
	ports := map[uint16]bool{}
	for _, r := range got {
		ports[r.ServicePort] = true
	}
	if !ports[443] || !ports[22] || ports[80] {
		t.Errorf("ports = %v, want 443 and 22 only", ports)
	}
	if again := openTest(t, dir, now, 0); len(again.RepairedHours()) != 0 {
		t.Errorf("a repaired file should open clean, got %v", again.RepairedHours())
	}
}

func TestStore_GarbageFileFromFirstByte(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 10, 29, 12, 30, 0, 0, time.UTC)
	m := time.Date(2026, 10, 29, 11, 15, 0, 0, time.UTC)
	if err := os.WriteFile(hourPath(dir, m), []byte("this is not gzip at all"), 0o644); err != nil {
		t.Fatal(err)
	}
	s := openTest(t, dir, now, 0)
	if got := s.RepairedHours(); len(got) != 1 {
		t.Fatalf("RepairedHours = %v", got)
	}
	if got, err := s.QueryVM(context.Background(), "ns", "a", m, m.Add(time.Minute)); err != nil || len(got) != 0 {
		t.Fatalf("got %+v, %v", got, err)
	}
	if err := s.Append([]Row{storeRow(m, "a", "10.0.0.9", 443, 7, 3)}); err != nil {
		t.Fatal(err)
	}
	if got, err := s.QueryVM(context.Background(), "ns", "a", m, m.Add(time.Minute)); err != nil || len(got) != 1 {
		t.Fatalf("after append: %+v, %v", got, err)
	}
}

func TestStore_AppendNotBlockedByLongQuery(t *testing.T) {
	now := time.Date(2026, 10, 29, 12, 30, 0, 0, time.UTC)
	s := openTest(t, t.TempDir(), now, 0)
	m := time.Date(2026, 10, 29, 11, 15, 0, 0, time.UTC)
	if err := s.Append([]Row{storeRow(m, "a", "10.0.0.9", 443, 7, 3)}); err != nil {
		t.Fatal(err)
	}
	inRead := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	s.readHook = func() {
		once.Do(func() { close(inRead) })
		<-release
	}
	done := make(chan error, 1)
	go func() {
		_, err := s.QueryVM(context.Background(), "ns", "a", m, m.Add(time.Minute))
		done <- err
	}()
	<-inRead // the query is now inside its read, holding no lock
	if err := s.Append([]Row{storeRow(m.Add(time.Hour), "a", "10.0.0.9", 80, 1, 1)}); err != nil {
		t.Fatal(err)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestStore_IOErrorIsReturned(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can read any file")
	}
	dir := t.TempDir()
	now := time.Date(2026, 10, 29, 12, 30, 0, 0, time.UTC)
	m := time.Date(2026, 10, 29, 11, 15, 0, 0, time.UTC)
	s := openTest(t, dir, now, 0)
	if err := s.Append([]Row{storeRow(m, "a", "10.0.0.9", 443, 7, 3)}); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(hourPath(dir, m), 0); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chmod(hourPath(dir, m), 0o644) }()
	if _, err := s.QueryVM(context.Background(), "ns", "a", m, m.Add(time.Minute)); err == nil {
		t.Error("QueryVM: want the read error, got nil")
	}
	if _, err := s.Top(context.Background(), m, m.Add(time.Minute), 5); err == nil {
		t.Error("Top: want the read error, got nil")
	}
}

func TestStore_CleanupErrorSaysRowsWereWritten(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 10, 29, 12, 30, 0, 0, time.UTC)
	clock := now
	s, err := OpenStore(StoreOptions{Dir: dir, Retention: time.Hour, Now: func() time.Time { return clock }})
	if err != nil {
		t.Fatal(err)
	}
	old := storeRow(now.Add(-30*time.Minute), "tf-d", "192.0.2.7", 80, 1, 0)
	cur := storeRow(now.Add(90*time.Minute), "tf-d", "192.0.2.7", 80, 1, 0)
	if err := s.Append([]Row{old, cur}); err != nil {
		t.Fatal(err)
	}
	// Two hours on, the 12:00 hour is past retention, but the directory
	// cannot be changed, so the expired file cannot be removed.
	clock = now.Add(2 * time.Hour)
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	err = s.Append([]Row{storeRow(now.Add(95*time.Minute), "tf-d", "192.0.2.7", 80, 5, 0)})
	if err == nil {
		t.Fatal("want the cleanup error")
	}
	if !errors.Is(err, ErrCleanup) {
		t.Errorf("err = %v, want it to wrap ErrCleanup (rows were written)", err)
	}
	got, qerr := s.QueryVM(context.Background(), "ns", "tf-d", now.Add(time.Hour), now.Add(2*time.Hour))
	if qerr != nil || len(got) != 1 || got[0].BytesOut != 6 {
		t.Errorf("rows = %+v (err %v), want the new row written: 6 bytes out", got, qerr)
	}
}

// failingWriter takes n bytes, then fails every write.
type failingWriter struct {
	w io.Writer
	n int
}

func (f *failingWriter) Write(p []byte) (int, error) {
	if len(p) > f.n {
		k, _ := f.w.Write(p[:f.n])
		f.n = 0
		return k, errors.New("disk full")
	}
	f.n -= len(p)
	return f.w.Write(p)
}

// A write that fails halfway leaves no partial member behind, so the retry,
// and every row before it, stays readable, each row once.
func TestStore_FailedWriteHalfwayIsCutBack(t *testing.T) {
	now := time.Date(2026, 10, 29, 12, 30, 0, 0, time.UTC)
	dir := t.TempDir()
	s := openTest(t, dir, now, 0)
	m := time.Date(2026, 10, 29, 12, 1, 0, 0, time.UTC)
	if err := s.Append([]Row{storeRow(m, "tf-d", "10.0.0.1", 443, 1, 0)}); err != nil {
		t.Fatal(err)
	}
	before, _ := os.Stat(hourPath(dir, m))
	s.wrapWriter = func(w io.Writer) io.Writer { return &failingWriter{w: w, n: 12} }
	second := []Row{storeRow(m.Add(time.Minute), "tf-d", "10.0.0.2", 443, 2, 0)}
	if err := s.Append(second); err == nil {
		t.Fatal("want the failed write's error")
	}
	if after, _ := os.Stat(hourPath(dir, m)); after.Size() != before.Size() {
		t.Fatalf("file is %d bytes after the failed write, want it cut back to %d", after.Size(), before.Size())
	}
	s.wrapWriter = nil
	if err := s.Append(second); err != nil {
		t.Fatal(err)
	}
	third := []Row{storeRow(m.Add(2*time.Minute), "tf-d", "10.0.0.3", 443, 4, 0)}
	if err := s.Append(third); err != nil {
		t.Fatal(err)
	}
	got, err := s.QueryVM(context.Background(), "ns", "tf-d", m, m.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	var total uint64
	for _, r := range got {
		total += r.BytesOut
	}
	if len(got) != 3 || total != 7 {
		t.Fatalf("rows = %+v, want three rows totalling 7 bytes (each once)", got)
	}
}

// A close that fails after every byte was written counts as written: the
// caller must not write the rows again.
func TestStore_CloseErrorAfterCompleteWriteCountsAsWritten(t *testing.T) {
	now := time.Date(2026, 10, 29, 12, 30, 0, 0, time.UTC)
	s := openTest(t, t.TempDir(), now, 0)
	s.closeFile = func(f *os.File) error { _ = f.Close(); return errors.New("close failed") }
	m := time.Date(2026, 10, 29, 12, 1, 0, 0, time.UTC)
	if err := s.Append([]Row{storeRow(m, "tf-d", "10.0.0.1", 443, 5, 0)}); err != nil {
		t.Fatalf("Append = %v, want nil: the rows were written", err)
	}
	got, err := s.QueryVM(context.Background(), "ns", "tf-d", m, m.Add(time.Hour))
	if err != nil || len(got) != 1 || got[0].BytesOut != 5 {
		t.Fatalf("rows = %+v (err %v), want the one row", got, err)
	}
}

// A cancelled read stops and says so, so a long window cannot run on after
// the caller has gone.
func TestStore_ReadStopsOnCancel(t *testing.T) {
	now := time.Date(2026, 10, 29, 12, 30, 0, 0, time.UTC)
	s := openTest(t, t.TempDir(), now, 0)
	m := time.Date(2026, 10, 29, 12, 1, 0, 0, time.UTC)
	if err := s.Append([]Row{storeRow(m, "a", "10.0.0.1", 443, 1, 0)}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := s.QueryVM(ctx, "ns", "a", m, m.Add(time.Hour)); !errors.Is(err, context.Canceled) {
		t.Errorf("QueryVM after cancel = %v, want context.Canceled", err)
	}
	if _, err := s.Top(ctx, m, m.Add(time.Hour), 5); !errors.Is(err, context.Canceled) {
		t.Errorf("Top after cancel = %v, want context.Canceled", err)
	}
}
