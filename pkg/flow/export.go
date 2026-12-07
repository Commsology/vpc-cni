package flow

import (
	"context"
	"errors"
	"sync"
	"time"
)

// ExportRow is a row with the firewall verdict that governs it, for the
// collectors that take flow records outside IBM Cloud Logs (Splunk, QRadar,
// IPFIX). Rule and Allowed are empty when the firewall rule is not exported or
// no policy governs the row.
type ExportRow struct {
	Row     Row
	Rule    string // "policy/rule", "default deny", or "" when the default allows
	Allowed *bool  // nil when no policy governs the VM port
}

// RuleResolver names the firewall rule that decides a row. A nil resolver
// leaves the rule out of the export.
type RuleResolver func(Row) (rule string, allowed *bool)

// Sink delivers rows to one external collector. An error wrapped in
// permanentError is not retried: the batch is dropped and counted.
type Sink interface {
	Name() string
	Deliver(ctx context.Context, rows []ExportRow) error
}

// ExportStatus is what the console shows about one exporter.
type ExportStatus struct {
	Name          string    `json:"name"`
	LastSend      time.Time `json:"lastSend"`
	LastError     time.Time `json:"lastError"`
	LastErrorText string    `json:"lastErrorText"`
	Queued        int       `json:"queued"`
	Dropped       uint64    `json:"dropped"`
}

// Exporter queues batches for one Sink and retries them. It is safe for
// concurrent use. The queue is capped like the Cloud Logs queue: the oldest
// batch goes first and is counted.
type Exporter struct {
	sink    Sink
	resolve RuleResolver
	now     func() time.Time
	sleep   func(ctx context.Context, d time.Duration) error

	flushMu sync.Mutex
	mu      sync.Mutex
	queue   []exportBatch
	nextID  uint64
	status  ExportStatus
}

type exportBatch struct {
	id   uint64
	rows []ExportRow
}

// NewExporter builds an exporter. resolve may be nil.
func NewExporter(s Sink, resolve RuleResolver, now func() time.Time) *Exporter {
	if now == nil {
		now = time.Now
	}
	return &Exporter{sink: s, resolve: resolve, now: now, sleep: sleepCtx, status: ExportStatus{Name: s.Name()}}
}

// Status returns the exporter's state.
func (e *Exporter) Status() ExportStatus {
	e.mu.Lock()
	defer e.mu.Unlock()
	s := e.status
	s.Queued = len(e.queue)
	return s
}

// Send queues rows as one batch and flushes the queue, oldest first. A batch
// that fails after retries stays queued for the next call and the error is
// returned. A batch the target rejects for good is dropped and counted.
// Send(ctx, nil) only flushes.
func (e *Exporter) Send(ctx context.Context, rows []Row) error {
	if len(rows) > 0 {
		out := make([]ExportRow, len(rows))
		for i, r := range rows {
			out[i].Row = r
			if e.resolve != nil {
				out[i].Rule, out[i].Allowed = e.resolve(r)
			}
		}
		e.mu.Lock()
		e.nextID++
		e.queue = append(e.queue, exportBatch{id: e.nextID, rows: out})
		for len(e.queue) > MaxQueuedBatches {
			e.queue = e.queue[1:]
			e.status.Dropped++
		}
		e.mu.Unlock()
	}
	return e.flush(ctx)
}

func (e *Exporter) flush(ctx context.Context) error {
	e.flushMu.Lock()
	defer e.flushMu.Unlock()
	var dropErr error
	for {
		e.mu.Lock()
		if len(e.queue) == 0 {
			e.mu.Unlock()
			break
		}
		head := e.queue[0]
		e.mu.Unlock()

		err := e.deliver(ctx, head.rows)
		var perm permanentError
		switch {
		case err == nil:
			e.mu.Lock()
			e.status.LastSend = e.now().UTC()
			e.mu.Unlock()
		case errors.As(err, &perm):
			e.mu.Lock()
			e.status.Dropped++
			e.status.LastError = e.now().UTC()
			e.status.LastErrorText = err.Error()
			e.mu.Unlock()
			if dropErr == nil {
				dropErr = err
			}
		default:
			e.mu.Lock()
			e.status.LastError = e.now().UTC()
			e.status.LastErrorText = err.Error()
			e.mu.Unlock()
			return err
		}
		e.mu.Lock()
		// Overflow may have dropped this batch while we delivered.
		if len(e.queue) > 0 && e.queue[0].id == head.id {
			e.queue = e.queue[1:]
		}
		e.mu.Unlock()
	}
	if dropErr == nil {
		e.mu.Lock()
		e.status.LastError = time.Time{}
		e.status.LastErrorText = ""
		e.mu.Unlock()
	}
	return dropErr
}

// deliver tries the sink, with backoff, until it works, the error is
// permanent or the attempts run out.
func (e *Exporter) deliver(ctx context.Context, rows []ExportRow) error {
	var last error
	for attempt := 0; attempt < sendAttempts; attempt++ {
		if attempt > 0 {
			if err := e.sleep(ctx, sendBackoff<<(attempt-1)); err != nil {
				return err
			}
		}
		err := e.sink.Deliver(ctx, rows)
		if err == nil {
			return nil
		}
		var perm permanentError
		if errors.As(err, &perm) {
			return err
		}
		last = err
	}
	return last
}
