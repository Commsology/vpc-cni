package main

import (
	"context"
	"errors"
	"log/slog"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/IBM/rovs-vpc-cni-lite/pkg/flow"
)

const (
	// flushGrace lets records that arrive just after a minute closes still
	// land in that minute before it is written.
	flushGrace = 15 * time.Second
	// maxPendingRows bounds the rows kept in memory while the store cannot be
	// written. Past it the oldest are dropped and counted.
	maxPendingRows = 500_000
	// cloudQueue is how many flushed batches may wait for the Cloud Logs
	// sender. Past it a batch is dropped and counted.
	cloudQueue = flow.MaxQueuedBatches
	// cloudSendTimeout bounds one Cloud Logs send, retries included.
	cloudSendTimeout = 2 * time.Minute
)

type collectorConfig struct {
	Store     *flow.Store
	Coverage  *flow.Coverage
	Index     *flow.VMIndex
	Agents    *agentTracker
	VMIs      *vmiTracker      // optional, for unknown and internal addresses
	Drops     *dropScraper     // optional, the agents' dropped-flow counts
	Receiver  *receiver        // optional, for its dropped-record counts
	Enroller  *enroller        // optional, for its enrollment counts (mtls mode)
	CloudLogs *flow.CloudLogs  // nil when Cloud Logs is off
	Exporters []*flow.Exporter // Splunk, QRadar, IPFIX; none when off
	Now       func() time.Time
	APIToken  string // required: the bearer token for the query API
}

// collector turns records into rows, keeps the open minutes in memory, writes
// closed minutes to the store and serves the query API.
type collector struct {
	store  *flow.Store
	cov    *flow.Coverage
	index  *flow.VMIndex
	agents *agentTracker
	vmis   *vmiTracker
	drops  *dropScraper
	recv   *receiver
	enroll *enroller
	cloud  *flow.CloudLogs
	now    func() time.Time
	agg    *flow.Aggregator
	// apiToken is the bearer token every /v1 call must carry.
	apiToken string
	// started is when this collector began counting.
	started time.Time

	newest atomic.Int64 // UnixNano of the newest record end seen
	// ambiguous counts records dropped because an address had two or more
	// holders that the record's node could not tell apart (ruling 23).
	ambiguous atomic.Uint64

	// mu guards the hand-over from memory to the store. Every minute before
	// mark has been flushed: written to the store, or, if the write failed,
	// kept in pending. A flush takes it for writing; a query holds it for
	// reading across both its memory snapshot and its store read, so a flush
	// cannot move rows between the two and have them counted twice.
	mu           sync.RWMutex
	mark         time.Time
	pending      []flow.Row
	storeErr     string
	storeErrAt   time.Time
	storeDropped uint64

	cloudCh       chan []flow.Row
	cloudOverflow atomic.Uint64

	// exporters send each flushed batch to Splunk, QRadar or IPFIX.
	exporters []*exportLane

	// afterSnapshot, when set, runs inside a query after memory is read and
	// before the store is. Tests use it to try a flush at that moment.
	afterSnapshot func()
	// beforeCold, when set, runs inside a query after the lock is released
	// and before the old hour files are read.
	beforeCold func()
}

func newCollector(c collectorConfig) *collector {
	if c.Now == nil {
		c.Now = time.Now
	}
	started := c.Now().UTC().Truncate(time.Minute)
	return &collector{
		started:   started,
		store:     c.Store,
		cov:       c.Coverage,
		index:     c.Index,
		agents:    c.Agents,
		vmis:      c.VMIs,
		drops:     c.Drops,
		recv:      c.Receiver,
		enroll:    c.Enroller,
		cloud:     c.CloudLogs,
		exporters: newExportLanes(c.Exporters),
		now:       c.Now,
		agg:       flow.NewAggregator(),
		apiToken:  c.APIToken,
		mark:      started,
		cloudCh:   make(chan []flow.Row, cloudQueue),
	}
}

// ingest counts decoded agent records.
func (c *collector) ingest(recs []flow.Record) {
	arrived := c.now()
	seen := map[string]bool{}
	var rows []flow.Row
	for _, r := range recs {
		if !seen[r.Node] {
			seen[r.Node] = true
			c.cov.RecordFrom(r.Node, arrived)
		}
		for end, cur := r.End.UnixNano(), c.newest.Load(); end > cur; cur = c.newest.Load() {
			if c.newest.CompareAndSwap(cur, end) {
				break
			}
		}
		got, amb := flow.Attribute(r, c.index)
		if amb {
			c.ambiguous.Add(1)
		}
		rows = append(rows, got...)
	}
	if len(rows) > 0 {
		c.agg.Add(rows)
	}
}

// dataAt is the end time of the newest record seen, or zero.
func (c *collector) dataAt() time.Time {
	n := c.newest.Load()
	if n == 0 {
		return time.Time{}
	}
	return time.Unix(0, n).UTC()
}

// flush writes the closed minutes to the store and queues them for Cloud
// Logs. If the write fails the rows are kept, retried on the next flush and
// still served from memory, so a disk fault never shows as quiet traffic.
func (c *collector) flush() {
	c.flushBefore(c.now().UTC().Add(-flushGrace).Truncate(time.Minute))
}

// flushAll writes every minute, the open one too. It is for shutdown.
func (c *collector) flushAll() {
	c.flushBefore(c.now().UTC().Add(time.Hour))
}

func (c *collector) flushBefore(before time.Time) {
	c.mu.Lock()
	rows := c.agg.Flush(before)
	c.pending = append(c.pending, rows...)
	if over := len(c.pending) - maxPendingRows; over > 0 {
		c.pending = append([]flow.Row(nil), c.pending[over:]...)
		c.storeDropped += uint64(over)
		slog.Error("store write backlog full, dropping the oldest rows", "dropped", over)
	}
	c.writePending()
	// The mark always moves: rows that could not be written stay in pending,
	// which queries serve from memory.
	if before.After(c.mark) {
		c.mark = before
	}
	c.mu.Unlock()
	c.cov.Heartbeat(c.now())
	c.queueCloud(rows)
	c.queueExports(rows)
}

// writePending appends the pending rows one hour at a time, so a failure in
// one hour does not write the others twice on the retry. Rows of a failed
// hour stay pending. A cleanup error after a write (flow.ErrCleanup) means
// the rows were written: they are not kept, but the error is shown. Call
// with c.mu held for writing.
func (c *collector) writePending() {
	if len(c.pending) == 0 {
		return
	}
	byHour := map[time.Time][]flow.Row{}
	var hours []time.Time
	for _, r := range c.pending {
		h := r.Minute.UTC().Truncate(time.Hour)
		if _, ok := byHour[h]; !ok {
			hours = append(hours, h)
		}
		byHour[h] = append(byHour[h], r)
	}
	sort.Slice(hours, func(i, j int) bool { return hours[i].Before(hours[j]) })
	var kept []flow.Row
	var firstErr error
	for _, h := range hours {
		err := c.store.Append(byHour[h])
		if err != nil && !errors.Is(err, flow.ErrCleanup) {
			kept = append(kept, byHour[h]...)
		}
		if err != nil && firstErr == nil {
			firstErr = err
		}
	}
	c.pending = kept
	if firstErr != nil {
		if c.storeErr != firstErr.Error() {
			slog.Error("store write failed", "error", firstErr, "rowsKeptInMemory", len(kept))
		}
		c.storeErr, c.storeErrAt = firstErr.Error(), c.now().UTC()
		return
	}
	if c.storeErr != "" {
		slog.Info("store writes work again")
	}
	c.storeErr, c.storeErrAt = "", time.Time{}
}

// query reads [from, to) from the store with read, and returns the rows only
// in memory: the unwritten pending rows and every minute from the mark on.
// The store holds the written rows before the mark.
//
// A flush must not move a row from memory to the store between the two
// reads, or it is counted twice. So the hour files a flush may still write
// (from the cold boundary on) are read under the hand-over lock, together
// with the memory snapshot. Older hour files are read after the lock is
// released, so a long window does not hold up the flush: no row of the
// snapshot can land in them.
func (c *collector) query(ctx context.Context, from, to time.Time, read func(ctx context.Context, from, to time.Time) error) ([]flow.Row, error) {
	c.mu.RLock()
	unlocked := false
	unlock := func() {
		if !unlocked {
			unlocked = true
			c.mu.RUnlock()
		}
	}
	defer unlock()
	mem := append([]flow.Row(nil), c.pending...)
	mem = append(mem, c.agg.Live(c.mark)...)
	mark, cold := c.mark, c.coldBefore()
	if c.afterSnapshot != nil {
		c.afterSnapshot()
	}
	var err error
	if hotFrom, hotTo := maxTime(from, cold), minTime(to, mark); hotTo.After(hotFrom) {
		err = read(ctx, hotFrom, hotTo)
	}
	unlock()
	if err != nil {
		return nil, err
	}
	if c.beforeCold != nil {
		c.beforeCold()
	}
	if coldTo := minTime(minTime(to, cold), mark); coldTo.After(from) {
		if err := read(ctx, from, coldTo); err != nil {
			return nil, err
		}
	}
	return mem, nil
}

// coldBefore is the start of the oldest hour a flush may still write: the
// hour of a late record (up to maxRecordAge before the mark, plus the flush
// grace) or of the oldest pending row. Call with c.mu held.
func (c *collector) coldBefore() time.Time {
	b := c.mark.Add(-maxRecordAge - flushGrace)
	for _, r := range c.pending {
		if r.Minute.Before(b) {
			b = r.Minute
		}
	}
	return b.UTC().Truncate(time.Hour)
}

func (c *collector) queueCloud(rows []flow.Row) {
	if c.cloud == nil || len(rows) == 0 {
		return
	}
	select {
	case c.cloudCh <- rows:
	default:
		c.cloudOverflow.Add(1)
	}
}

// runCloud sends queued batches to Cloud Logs until ctx ends, so a slow or
// failing service never stalls the flush.
func (c *collector) runCloud(ctx context.Context) {
	if c.cloud == nil {
		return
	}
	lastErr := ""
	send := func(rows []flow.Row) {
		sctx, cancel := context.WithTimeout(context.Background(), cloudSendTimeout)
		defer cancel()
		err := c.cloud.Send(sctx, rows)
		switch {
		case err != nil && err.Error() != lastErr:
			slog.Warn("sending rows to Cloud Logs failed; they stay queued", "error", err)
			lastErr = err.Error()
		case err == nil && lastErr != "":
			slog.Info("Cloud Logs sends work again")
			lastErr = ""
		}
	}
	for {
		select {
		case <-ctx.Done():
			// Send what is already queued, once, before stopping.
			for {
				select {
				case rows := <-c.cloudCh:
					send(rows)
				default:
					return
				}
			}
		case rows := <-c.cloudCh:
			send(rows)
		}
	}
}

// cloudStatus is the sender's status, with batches the collector itself had
// to drop added to Dropped.
func (c *collector) cloudStatus() flow.CloudLogsStatus {
	if c.cloud == nil {
		return flow.CloudLogsStatus{}
	}
	s := c.cloud.Status()
	s.Dropped += c.cloudOverflow.Load()
	return s
}

type storeState struct {
	err     string
	errAt   time.Time
	dropped uint64
	pending int
}

func (c *collector) storeState() storeState {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return storeState{err: c.storeErr, errAt: c.storeErrAt, dropped: c.storeDropped, pending: len(c.pending)}
}

// exportLane is one exporter with its own queue, so a slow or failing target
// never stalls the flush or another target.
type exportLane struct {
	exp      *flow.Exporter
	ch       chan []flow.Row
	overflow atomic.Uint64
}

func newExportLanes(exps []*flow.Exporter) []*exportLane {
	var out []*exportLane
	for _, e := range exps {
		out = append(out, &exportLane{exp: e, ch: make(chan []flow.Row, cloudQueue)})
	}
	return out
}

func (c *collector) queueExports(rows []flow.Row) {
	if len(rows) == 0 {
		return
	}
	for _, l := range c.exporters {
		select {
		case l.ch <- rows:
		default:
			l.overflow.Add(1)
		}
	}
}

// runExporters sends queued batches to every exporter until ctx ends, then
// sends what is already queued once and returns.
func (c *collector) runExporters(ctx context.Context) {
	var wg sync.WaitGroup
	for _, l := range c.exporters {
		wg.Add(1)
		go func() { defer wg.Done(); l.run(ctx) }()
	}
	wg.Wait()
}

func (l *exportLane) run(ctx context.Context) {
	name := l.exp.Status().Name
	lastErr := ""
	send := func(rows []flow.Row) {
		sctx, cancel := context.WithTimeout(context.Background(), cloudSendTimeout)
		defer cancel()
		err := l.exp.Send(sctx, rows)
		switch {
		case err != nil && err.Error() != lastErr:
			slog.Warn("export failed; the rows stay queued", "target", name, "error", err)
			lastErr = err.Error()
		case err == nil && lastErr != "":
			slog.Info("export works again", "target", name)
			lastErr = ""
		}
	}
	for {
		select {
		case <-ctx.Done():
			for {
				select {
				case rows := <-l.ch:
					send(rows)
				default:
					return
				}
			}
		case rows := <-l.ch:
			send(rows)
		}
	}
}

// exportStatuses is each exporter's status, with the batches the collector
// itself had to drop added to Dropped.
func (c *collector) exportStatuses() []flow.ExportStatus {
	var out []flow.ExportStatus
	for _, l := range c.exporters {
		s := l.exp.Status()
		s.Dropped += l.overflow.Load()
		out = append(out, s)
	}
	return out
}
