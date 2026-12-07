package flow

import (
	"bufio"
	"context"
	"compress/flate"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

// DefaultRetention is how long rows are kept.
const DefaultRetention = 7 * 24 * time.Hour

const (
	filePrefix = "rows-"
	fileSuffix = ".jsonl.gz"
	hourLayout = "2006010215"
)

// StoreOptions configures OpenStore. Zero Retention means 7 days, zero
// MaxBytes means no size cap, nil Now means time.Now.
type StoreOptions struct {
	Dir       string
	Retention time.Duration
	MaxBytes  int64
	Now       func() time.Time
}

// Store keeps rows on disk in one gzip file per UTC hour. Each Append adds
// one gzip member to the hour's file. It is safe for concurrent use.
type Store struct {
	mu       sync.Mutex
	opts     StoreOptions
	repaired []time.Time
	// volume is the Cloud Logs size of the rows written, per hour of writing
	// (ruling 24), kept in volumeFile.
	volume hourCounter
	// readHook, if set, runs before each row is handed to a reader. Tests use
	// it to hold a query open.
	readHook func()
	// wrapWriter, if set, wraps the hour file for a write. Tests use it to
	// fail a write halfway.
	wrapWriter func(io.Writer) io.Writer
	// closeFile, if set, closes the hour file after a write. Tests use it to
	// fail the close.
	closeFile func(*os.File) error
}

// OpenStore creates the directory if needed and applies retention.
func OpenStore(o StoreOptions) (*Store, error) {
	if o.Dir == "" {
		return nil, errors.New("flow store: Dir is required")
	}
	if o.Retention <= 0 {
		o.Retention = DefaultRetention
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if err := os.MkdirAll(o.Dir, 0o755); err != nil {
		return nil, err
	}
	s := &Store{opts: o, volume: loadVolume(filepath.Join(o.Dir, volumeFile))}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.repair(); err != nil {
		return nil, err
	}
	return s, s.enforce()
}

// RepairedHours lists the hours whose file had a damaged tail when the store
// was opened. The damaged bytes were cut off; rows before them are kept.
func (s *Store) RepairedHours() []time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]time.Time(nil), s.repaired...)
}

// repair checks every hour file and truncates a damaged tail back to the end
// of the last good gzip member. A file with no good member is removed.
func (s *Store) repair() error {
	files, err := s.files()
	if err != nil {
		return err
	}
	for _, hf := range files {
		good, err := goodPrefix(s.path(hf.hour))
		if err != nil {
			return err
		}
		if good == hf.size {
			continue
		}
		if good == 0 {
			err = os.Remove(s.path(hf.hour))
		} else {
			err = os.Truncate(s.path(hf.hour), good)
		}
		if err != nil {
			return err
		}
		s.repaired = append(s.repaired, hf.hour)
	}
	return nil
}

// goodPrefix returns the length of the longest prefix of the file made of
// complete, valid gzip members.
func goodPrefix(path string) (int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer func() { _ = f.Close() }()
	br := bufio.NewReader(f)
	var good int64
	var zr *gzip.Reader
	for {
		if zr == nil {
			zr, err = gzip.NewReader(br)
		} else {
			err = zr.Reset(br)
		}
		if errors.Is(err, io.EOF) {
			return good, nil // clean end between members
		}
		if err != nil {
			if isDamage(err) {
				return good, nil
			}
			return 0, err
		}
		zr.Multistream(false)
		if _, err = io.Copy(io.Discard, zr); err != nil {
			if isDamage(err) {
				return good, nil
			}
			return 0, err
		}
		pos, err := f.Seek(0, io.SeekCurrent)
		if err != nil {
			return 0, err
		}
		good = pos - int64(br.Buffered())
	}
}

// isDamage reports whether err means the bytes on disk are damaged or cut
// short, as opposed to a failure to read them.
func isDamage(err error) bool {
	var corrupt flate.CorruptInputError
	var syntax *json.SyntaxError
	return errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, gzip.ErrHeader) ||
		errors.Is(err, gzip.ErrChecksum) || errors.As(err, &corrupt) || errors.As(err, &syntax)
}

func (s *Store) path(hour time.Time) string {
	return filepath.Join(s.opts.Dir, filePrefix+hour.UTC().Format(hourLayout)+fileSuffix)
}

type hourFile struct {
	hour time.Time
	size int64
}

// files lists the hour files, oldest first.
func (s *Store) files() ([]hourFile, error) {
	entries, err := os.ReadDir(s.opts.Dir)
	if err != nil {
		return nil, err
	}
	var out []hourFile
	for _, e := range entries {
		n := e.Name()
		if e.IsDir() || len(n) != len(filePrefix)+len(hourLayout)+len(fileSuffix) ||
			n[:len(filePrefix)] != filePrefix || n[len(n)-len(fileSuffix):] != fileSuffix {
			continue
		}
		h, err := time.Parse(hourLayout, n[len(filePrefix):len(n)-len(fileSuffix)])
		if err != nil {
			continue
		}
		info, err := e.Info()
		if err != nil {
			return nil, err
		}
		out = append(out, hourFile{hour: h, size: info.Size()})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].hour.Before(out[j].hour) })
	return out, nil
}

// enforce drops hour files past retention, then the oldest hours until the
// size cap holds. The newest file is never dropped for size.
func (s *Store) enforce() error {
	files, err := s.files()
	if err != nil {
		return err
	}
	cutoff := s.opts.Now().UTC().Add(-s.opts.Retention)
	var kept []hourFile
	for _, f := range files {
		if !f.hour.Add(time.Hour).After(cutoff) {
			if err := os.Remove(s.path(f.hour)); err != nil {
				return err
			}
			continue
		}
		kept = append(kept, f)
	}
	if s.opts.MaxBytes <= 0 {
		return nil
	}
	var total int64
	for _, f := range kept {
		total += f.size
	}
	for len(kept) > 1 && total > s.opts.MaxBytes {
		if err := os.Remove(s.path(kept[0].hour)); err != nil {
			return err
		}
		total -= kept[0].size
		kept = kept[1:]
	}
	return nil
}

// ErrCleanup wraps an error from the retention or size-cap step that Append
// runs after writing. When Append returns it, the rows were written.
var ErrCleanup = errors.New("store cleanup failed after the rows were written")

// Append writes rows, each to the file of its minute's hour, then enforces
// retention and the size cap. An error that wraps ErrCleanup means every row
// was written and only the cleanup failed; write the rows again and they are
// counted twice.
func (s *Store) Append(rows []Row) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	byHour := map[time.Time][]Row{}
	for _, r := range rows {
		h := r.Minute.UTC().Truncate(time.Hour)
		byHour[h] = append(byHour[h], r)
	}
	for h, rs := range byHour {
		if err := s.appendHour(h, rs); err != nil {
			return err
		}
		s.volume.add(s.opts.Now(), CloudLogsBytes(rs))
	}
	if err := s.saveVolume(); err != nil {
		return fmt.Errorf("%w: %v", ErrCleanup, err)
	}
	if err := s.enforce(); err != nil {
		return fmt.Errorf("%w: %v", ErrCleanup, err)
	}
	return nil
}

// appendHour adds one gzip member to the hour's file. A failed write, or a
// failed flush of the member, cuts the file back to its size before the
// write, so no partial member hides the rows appended after it. A close that
// fails after the whole member was written counts as written: it is logged,
// not returned, so the caller does not write the rows twice.
func (s *Store) appendHour(hour time.Time, rows []Row) error {
	path := s.path(hour)
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	st, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return err
	}
	size := st.Size()
	var w io.Writer = f
	if s.wrapWriter != nil {
		w = s.wrapWriter(f)
	}
	if err := writeMember(w, rows); err != nil {
		if terr := f.Truncate(size); terr != nil {
			_ = f.Close()
			return fmt.Errorf("%v; cutting %s back to %d bytes also failed: %w", err, path, size, terr)
		}
		_ = f.Close()
		return err
	}
	closeFile := (*os.File).Close
	if s.closeFile != nil {
		closeFile = s.closeFile
	}
	if err := closeFile(f); err != nil {
		slog.Warn("closing a store hour file failed after a complete write; the rows count as written", "file", path, "error", err)
	}
	return nil
}

// writeMember writes rows as one complete gzip member.
func writeMember(w io.Writer, rows []Row) error {
	zw := gzip.NewWriter(w)
	enc := json.NewEncoder(zw)
	for _, r := range rows {
		if err := enc.Encode(r); err != nil {
			return err
		}
	}
	return zw.Close()
}

// read calls fn for every row whose minute is in [from, to). The window is
// clamped to what the store can hold, and only existing hour files inside it
// are opened, so a huge window costs no more than the files on disk. It
// stops with ctx's error once ctx is done.
func (s *Store) read(ctx context.Context, from, to time.Time, fn func(Row)) error {
	s.mu.Lock()
	files, err := s.files()
	s.mu.Unlock()
	if err != nil {
		return err
	}
	now := s.opts.Now().UTC()
	from, to = from.UTC(), to.UTC()
	if !to.After(from) {
		return errors.New("flow store: window end must be after its start")
	}
	if floor := now.Add(-s.opts.Retention); from.Before(floor) {
		from = floor
	}
	if len(files) > 0 && from.Before(files[0].hour) {
		from = files[0].hour
	}
	if ceil := now.Add(time.Hour); to.After(ceil) {
		to = ceil
	}
	if !to.After(from) {
		return nil // wholly outside the stored range: no rows
	}
	for _, f := range files {
		if f.hour.Add(time.Hour).After(from) && f.hour.Before(to) {
			if err := s.readHour(ctx, f.hour, from, to, fn); err != nil {
				return err
			}
		}
	}
	return nil
}

// ctxCheckEvery is how many rows a read decodes between checks of its context.
const ctxCheckEvery = 1024

func (s *Store) readHour(ctx context.Context, hour, from, to time.Time, fn func(Row)) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f, err := os.Open(s.path(hour))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	zr, err := gzip.NewReader(bufio.NewReader(f))
	if err != nil {
		if isDamage(err) || errors.Is(err, io.EOF) {
			return nil
		}
		return err
	}
	dec := json.NewDecoder(zr)
	for n := 1; ; n++ {
		if n%ctxCheckEvery == 0 {
			if err := ctx.Err(); err != nil {
				return err
			}
		}
		var r Row
		if err := dec.Decode(&r); err != nil {
			// End of file, or damage that a crash can leave: keep what was read.
			if errors.Is(err, io.EOF) || isDamage(err) {
				return nil
			}
			return err
		}
		if r.Minute.Before(from) || !r.Minute.Before(to) {
			continue
		}
		if s.readHook != nil {
			s.readHook()
		}
		fn(r)
	}
}

// QueryVM returns the VM's rows in [from, to), summed per conversation. Each
// summed row carries the first minute in the window that had data.
func (s *Store) QueryVM(ctx context.Context, ns, name string, from, to time.Time) ([]Row, error) {
	sums := vmSum{}
	err := s.read(ctx, from, to, func(r Row) {
		if r.VM.Namespace != ns || r.VM.Name != name {
			return
		}
		sums.add(r)
	})
	if err != nil {
		return nil, err
	}
	return sums.rows(), nil
}

// Talker is one conversation in the window, counted once. AVM is the VM at
// Key.A and BVM the VM at Key.B; either is nil when that end is not a VM.
type Talker struct {
	Key     ConversationKey `json:"key"`
	AVM     *VMRef          `json:"aVM"`
	BVM     *VMRef          `json:"bVM"`
	Bytes   uint64          `json:"bytes"`
	Packets uint64          `json:"packets"`
	Conns   uint64          `json:"conns"`
	// Server is the end that owns the service port (Key.A or Key.B), from
	// the first row seen; empty for ICMP, which has no service port.
	Server netip.Addr `json:"server"`
}

// Top returns the busiest conversations in [from, to) by bytes, at most limit
// (all when limit <= 0).
//
// A conversation between two VMs has a mirrored row on each side, so only the
// outbound counters are taken (each record is outbound on exactly one side),
// and Conns comes from the client side's view. A conversation with a peer that
// is not a VM has one row, and both directions are taken.
func (s *Store) Top(ctx context.Context, from, to time.Time, limit int) ([]Talker, error) {
	sums := talkerSum{}
	if err := s.read(ctx, from, to, sums.add); err != nil {
		return nil, err
	}
	return sums.list(limit), nil
}

// HistoryFrom is the start of the oldest hour on disk, or the zero time when
// the store is empty.
func (s *Store) HistoryFrom() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	files, err := s.files()
	if err != nil || len(files) == 0 {
		return time.Time{}
	}
	return files[0].hour
}

// BytesPerDay is the uncompressed JSON, wrapped as Cloud Logs receives it,
// of the rows written in the last 24 hours (ruling 24): what Cloud Logs
// would bill for a day, whether or not it is on.
func (s *Store) BytesPerDay() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.volume.last24(s.opts.Now())
}

// volumeFile keeps the per-hour volume across restarts.
const volumeFile = "volume.json"

// loadVolume reads the volume file. A missing or damaged file starts empty:
// the figure is an estimate and fills again within a day.
func loadVolume(path string) hourCounter {
	h := hourCounter{}
	b, err := os.ReadFile(path)
	if err != nil {
		return h
	}
	var m map[string]int64
	if json.Unmarshal(b, &m) != nil {
		return h
	}
	for k, v := range m {
		if t, err := time.Parse(hourLayout, k); err == nil {
			h[t] = v
		}
	}
	return h
}

// saveVolume writes the volume file through a rename, so a crash leaves the
// old one or the new one. Call with s.mu held.
func (s *Store) saveVolume() error {
	m := make(map[string]int64, len(s.volume))
	for k, v := range s.volume {
		m[k.UTC().Format(hourLayout)] = v
	}
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	path := filepath.Join(s.opts.Dir, volumeFile)
	if err := os.WriteFile(path+".tmp", b, 0o644); err != nil {
		return err
	}
	return os.Rename(path+".tmp", path)
}
