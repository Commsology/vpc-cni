package main

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/IBM/rovs-vpc-cni-lite/pkg/flow"
)

// maxWindow is the longest window a query may ask for.
const maxWindow = flow.DefaultRetention

// defaultTopLimit is how many talkers /v1/top returns without a limit.
const defaultTopLimit = 20

type vmResponse struct {
	Rows          []flow.Row  `json:"rows"`
	Gaps          []flow.Gap  `json:"gaps"`
	HistoryFrom   time.Time   `json:"historyFrom"`
	DataAt        time.Time   `json:"dataAt,omitzero"`
	RepairedHours []time.Time `json:"repairedHours"`
	// UnknownAddressNetworks lists the VM's managed networks ("ns/name")
	// with no known address: its traffic there cannot be shown (ruling 22).
	UnknownAddressNetworks []string `json:"unknownAddressNetworks"`
}

type topResponse struct {
	Talkers       []flow.Talker `json:"talkers"`
	Gaps          []flow.Gap    `json:"gaps"`
	HistoryFrom   time.Time     `json:"historyFrom"`
	RepairedHours []time.Time   `json:"repairedHours"`
}

type statusResponse struct {
	CloudLogs flow.CloudLogsStatus `json:"cloudLogs"`
	// Exports is the state of each Splunk, QRadar or IPFIX exporter; absent
	// when none is on.
	Exports []flow.ExportStatus `json:"exports,omitempty"`
	// BytesPerDay is the uncompressed JSON Cloud Logs would receive for the
	// rows written in the last 24 hours, whether or not it is on.
	BytesPerDay int64 `json:"bytesPerDay"`
	// CloudLogsBytesSent24h is what was actually sent in the last 24 hours;
	// absent when Cloud Logs is off.
	CloudLogsBytesSent24h *int64        `json:"cloudLogsBytesSent24h,omitempty"`
	HistoryFrom           time.Time     `json:"historyFrom"`
	Agents                []agentStatus `json:"agents"`
	RepairedHours         []time.Time   `json:"repairedHours"`
	// StoreError is the last failed store write, "" once a write succeeds.
	StoreError   string    `json:"storeError"`
	StoreErrorAt time.Time `json:"storeErrorAt,omitzero"`
	// StorePending is how many rows wait in memory for a store write.
	StorePending int `json:"storePending"`
	// StoreDropped counts rows dropped because the store stayed unwritable.
	StoreDropped uint64 `json:"storeDropped"`
	// CoverageError is the first failed write of the coverage file.
	CoverageError string `json:"coverageError"`
	// UnknownAgentRecords counts records dropped because the connection's
	// address matched no node.
	UnknownAgentRecords uint64 `json:"unknownAgentRecords"`
	// AgentMismatchRecords counts records dropped because the agent address
	// they name is not the address of the connection they came on.
	AgentMismatchRecords uint64 `json:"agentMismatchRecords"`
	// OutOfRangeRecords counts records dropped for a missing end time, or
	// one more than 10 minutes old or more than 1 minute in the future.
	OutOfRangeRecords uint64 `json:"outOfRangeRecords"`
	// UndecodedRecords counts records dropped for having no addresses.
	UndecodedRecords uint64 `json:"undecodedRecords"`
	// AgentDroppedFlows is, per node, how many flows its agent could not
	// record since the collector started (its flow map or export buffer was
	// full). A node whose count could not be read is in AgentMetricsErrors.
	AgentDroppedFlows  map[string]uint64 `json:"agentDroppedFlows"`
	AgentMetricsErrors map[string]string `json:"agentMetricsErrors"`
	// VMAddressInInternalRanges lists "ns/name address" for every VM address
	// inside flowMonitoring.internalRanges: the agent drops that VM's
	// traffic with other internal addresses.
	VMAddressInInternalRanges []string `json:"vmAddressInInternalRanges"`
	// AgentNotReadyRecords counts records dropped because their node had no
	// Ready flow-agent pod.
	AgentNotReadyRecords uint64 `json:"agentNotReadyRecords"`
	// AmbiguousAddressRecords counts records dropped because an address had
	// two or more VMs on the record's node, on different networks.
	AmbiguousAddressRecords uint64 `json:"ambiguousAddressRecords"`
	// Enrollment counts agent certificate requests: signed, and refused by
	// reason. Absent unless agents authenticate with certificates.
	Enrollment *enrollStats `json:"enrollment,omitempty"`
}

// requireToken lets a request through only with "Authorization: Bearer
// <token>" naming the shared API token. Both sides are hashed before the
// constant-time compare, so neither the content nor the length of the token
// leaks through timing. The 401 never names the token.
func (c *collector) requireToken(h http.HandlerFunc) http.HandlerFunc {
	want := sha256.Sum256([]byte(c.apiToken))
	return func(w http.ResponseWriter, r *http.Request) {
		scheme, got, ok := strings.Cut(r.Header.Get("Authorization"), " ")
		sum := sha256.Sum256([]byte(got))
		if !ok || !strings.EqualFold(scheme, "Bearer") || got == "" || c.apiToken == "" ||
			subtle.ConstantTimeCompare(sum[:], want[:]) != 1 {
			w.Header().Set("WWW-Authenticate", "Bearer")
			writeError(w, http.StatusUnauthorized, "a valid bearer token is required")
			return
		}
		h(w, r)
	}
}

// routes serves the read-only query API. Every /v1 call needs the API token;
// /healthz does not, for the kubelet's probes.
func (c *collector) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/vm", c.requireToken(getOnly(c.handleVM)))
	mux.HandleFunc("/v1/top", c.requireToken(getOnly(c.handleTop)))
	mux.HandleFunc("/v1/status", c.requireToken(getOnly(c.handleStatus)))
	mux.HandleFunc("/healthz", getOnly(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	return mux
}

func getOnly(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			writeError(w, http.StatusMethodNotAllowed, "only GET is allowed")
			return
		}
		h(w, r)
	}
}

func (c *collector) handleVM(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	ns, name := q.Get("namespace"), q.Get("name")
	if ns == "" || name == "" {
		writeError(w, http.StatusBadRequest, "namespace and name are required")
		return
	}
	from, to, err := parseWindow(q)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	var stored []flow.Row
	mem, err := c.query(r.Context(), from, to, func(ctx context.Context, from, to time.Time) error {
		got, err := c.store.QueryVM(ctx, ns, name, from, to)
		stored = append(stored, got...)
		return err
	})
	if err != nil {
		c.queryFailed(w, r, err)
		return
	}
	var mine []flow.Row
	for _, row := range mem {
		if row.VM.Namespace == ns && row.VM.Name == name && inWindow(row, from, to) {
			mine = append(mine, row)
		}
	}
	rows := flow.SumVM(stored, mine)
	unknown := []string{}
	if c.vmis != nil {
		unknown = c.vmis.unknownFor(ns, name)
	}
	writeJSON(w, vmResponse{
		Rows:                   rows,
		Gaps:                   c.vmGaps(ns, name, from, to),
		HistoryFrom:            c.historyFrom(),
		DataAt:                 c.dataAt(),
		RepairedHours:          c.repairedHoursIn(from, to),
		UnknownAddressNetworks: unknown,
	})
}

func (c *collector) handleTop(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	from, to, err := parseWindow(q)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	limit := defaultTopLimit
	if s := q.Get("limit"); s != "" {
		if limit, err = strconv.Atoi(s); err != nil || limit < 1 {
			writeError(w, http.StatusBadRequest, "limit must be a whole number of at least 1")
			return
		}
	}
	var stored []flow.Talker
	mem, err := c.query(r.Context(), from, to, func(ctx context.Context, from, to time.Time) error {
		// No limit here: a conversation busy only right now must still rank.
		got, err := c.store.Top(ctx, from, to, 0)
		stored = append(stored, got...)
		return err
	})
	if err != nil {
		c.queryFailed(w, r, err)
		return
	}
	var inside []flow.Row
	for _, row := range mem {
		if inWindow(row, from, to) {
			inside = append(inside, row)
		}
	}
	talkers := flow.MergeTop(stored, inside, limit)
	writeJSON(w, topResponse{
		Talkers:       talkers,
		Gaps:          c.gaps(from, to),
		HistoryFrom:   c.historyFrom(),
		RepairedHours: c.repairedHoursIn(from, to),
	})
}

func (c *collector) handleStatus(w http.ResponseWriter, _ *http.Request) {
	st := c.storeState()
	resp := statusResponse{
		CloudLogs:     c.cloudStatus(),
		Exports:       c.exportStatuses(),
		BytesPerDay:   c.store.BytesPerDay(),
		HistoryFrom:   c.historyFrom(),
		Agents:        c.agents.list(),
		RepairedHours: c.repairedHours(),
		StoreError:    st.err,
		StoreErrorAt:  st.errAt,
		StorePending:  st.pending,
		StoreDropped:  st.dropped,

		AmbiguousAddressRecords:   c.ambiguous.Load(),
		VMAddressInInternalRanges: []string{},
	}
	if c.vmis != nil {
		resp.VMAddressInInternalRanges = c.vmis.internalAddresses()
	}
	resp.AgentDroppedFlows, resp.AgentMetricsErrors = map[string]uint64{}, map[string]string{}
	if c.drops != nil {
		resp.AgentDroppedFlows, resp.AgentMetricsErrors = c.drops.state()
	}
	if c.cloud != nil {
		sent := c.cloud.BytesSent24h()
		resp.CloudLogsBytesSent24h = &sent
	}
	if err := c.cov.Err(); err != nil {
		resp.CoverageError = err.Error()
	}
	if c.recv != nil {
		resp.UnknownAgentRecords = c.recv.unknown.Load()
		resp.AgentMismatchRecords = c.recv.agentMismatch.Load()
		resp.OutOfRangeRecords = c.recv.outOfRange.Load()
		resp.UndecodedRecords = c.recv.undecoded.Load()
		resp.AgentNotReadyRecords = c.recv.agentNotReady.Load()
	}
	if c.enroll != nil {
		s := c.enroll.stats()
		resp.Enrollment = &s
	}
	writeJSON(w, resp)
}

func (c *collector) queryFailed(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		slog.Info("store query stopped: the caller went away", "path", r.URL.Path, "error", err)
		writeError(w, http.StatusServiceUnavailable, "the query was stopped before it finished")
		return
	}
	slog.Error("store query failed", "error", err)
	writeError(w, http.StatusInternalServerError, "reading the flow store failed; the collector log has the detail")
}

// gaps lists the workers with no working agent in the window, up to now at
// most, so an open silence is not stretched into the future.
func (c *collector) gaps(from, to time.Time) []flow.Gap {
	end := minTime(to, c.now().UTC())
	if !end.After(from) {
		return []flow.Gap{}
	}
	g := c.cov.Gaps(from, end)
	if g == nil {
		g = []flow.Gap{}
	}
	return g
}

// vmGaps are the gaps of the nodes that ran the VM in the window, from the
// index's node history. The index knows nothing from before this collector
// started, so a gap that begins before then is kept whatever its node.
func (c *collector) vmGaps(ns, name string, from, to time.Time) []flow.Gap {
	out := []flow.Gap{}
	for _, g := range c.gaps(from, to) {
		if g.From.Before(c.started) || containsString(c.index.VMNodes(ns, name, g.From, g.To), g.Node) {
			out = append(out, g)
		}
	}
	return out
}

func containsString(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// historyFrom is how far back data goes: the oldest stored hour, or, with an
// empty store, when this collector started counting.
func (c *collector) historyFrom() time.Time {
	if h := c.store.HistoryFrom(); !h.IsZero() {
		return h.UTC()
	}
	return c.started
}

// repairedHoursIn lists the repaired hours that overlap [from, to).
func (c *collector) repairedHoursIn(from, to time.Time) []time.Time {
	out := []time.Time{}
	for _, h := range c.store.RepairedHours() {
		if h.Add(time.Hour).After(from) && h.Before(to) {
			out = append(out, h)
		}
	}
	return out
}

func (c *collector) repairedHours() []time.Time {
	h := c.store.RepairedHours()
	if h == nil {
		h = []time.Time{}
	}
	return h
}

// parseWindow reads from and to: RFC 3339, from before to, at most 7 days.
func parseWindow(q url.Values) (time.Time, time.Time, error) {
	from, err := parseTime(q, "from")
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	to, err := parseTime(q, "to")
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	if !to.After(from) {
		return time.Time{}, time.Time{}, errors.New("from must be before to")
	}
	if to.Sub(from) > maxWindow {
		return time.Time{}, time.Time{}, errors.New("the window may be at most 7 days")
	}
	return from, to, nil
}

func parseTime(q url.Values, key string) (time.Time, error) {
	s := q.Get(key)
	if s == "" {
		return time.Time{}, fmt.Errorf("%s is required", key)
	}
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return time.Time{}, fmt.Errorf("%s must be an RFC 3339 time, such as 2026-10-29T12:00:00Z", key)
	}
	return t.UTC(), nil
}

func inWindow(r flow.Row, from, to time.Time) bool {
	return !r.Minute.Before(from) && r.Minute.Before(to)
}

func maxTime(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

func minTime(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(v); err != nil {
		slog.Error("writing response failed", "error", err)
	}
}

func writeError(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}
