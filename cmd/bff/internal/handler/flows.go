package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/IBM/rovs-vpc-cni-lite/pkg/firewall"
)

const (
	flowsLiveWindow   = 5 * time.Minute
	flowsMaxWindow    = 7 * 24 * time.Hour
	flowsDefaultLimit = 20
	flowsMaxLimit     = 100
	flowsMaxBody      = 32 << 20
	// A window longer than flowsLongWindow may take flowsLongTimeout to
	// answer; every other call flowsShortTimeout (ruling 25).
	flowsLongWindow   = 24 * time.Hour
	flowsShortTimeout = 10 * time.Second
	flowsLongTimeout  = 60 * time.Second
	flowsTooLargeMsg  = "This window is too large to answer quickly. Choose a shorter one."
)

// FlowsHandler answers GET /api/v1/flows/{vm,top,status}: it checks the
// window, then asks the in-cluster flow collector. It reads only.
type FlowsHandler struct {
	collectorURL string
	token        string
	client       *http.Client
	now          func() time.Time
	// shortTimeout bounds a call; longTimeout one for a window over 24 hours.
	shortTimeout, longTimeout time.Duration
	// plan reads the firewall policies with the caller's rights. When it is set,
	// a VM's flow rows say which rule decides them. A caller who cannot read the
	// policies gets the rows without that field.
	plan func(context.Context) (firewall.Plan, error)
}

// NewFlowsHandler returns the handler. An empty collectorURL means flow
// monitoring is off and every call answers 404.
func NewFlowsHandler(collectorURL, token string) *FlowsHandler {
	return &FlowsHandler{
		collectorURL: strings.TrimRight(collectorURL, "/"),
		token:        token,
		client:       &http.Client{},
		now:          time.Now,
		shortTimeout: flowsShortTimeout,
		longTimeout:  flowsLongTimeout,
	}
}

// NewFlowsHandlerFromFile reads the shared API token from tokenFile. A file
// that cannot be read is logged (never its content) and leaves the token
// empty, so the collector refuses the call and the console shows a 503.
func NewFlowsHandlerFromFile(collectorURL, tokenFile string) *FlowsHandler {
	if collectorURL == "" {
		return NewFlowsHandler("", "")
	}
	var token string
	if tokenFile == "" {
		slog.Error("flow monitoring: FLOW_API_TOKEN_FILE is not set")
	} else if b, err := os.ReadFile(tokenFile); err != nil {
		slog.Error("flow monitoring: cannot read the API token file", "path", tokenFile, "error", err)
	} else {
		token = strings.TrimSpace(string(b))
	}
	return NewFlowsHandler(collectorURL, token)
}

// WithFirewall makes the VM flow rows name the firewall rule that decides them,
// read with the caller's own rights.
func (h *FlowsHandler) WithFirewall(fw *FirewallHandler) *FlowsHandler {
	h.plan = func(ctx context.Context) (firewall.Plan, error) {
		s, err := fw.load(ctx)
		if err != nil {
			return firewall.Plan{}, err
		}
		return firewall.NewPlan(s.groups, s.policies, s.workloads), nil
	}
	return h
}

func flowsError(w http.ResponseWriter, status int, code, msg string) {
	WriteError(w, status, msg, code)
}

// ServeHTTP routes the three calls.
func (h *FlowsHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		flowsError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "only GET is allowed")
		return
	}
	if h.collectorURL == "" {
		flowsError(w, http.StatusNotFound, "FLOW_MONITORING_OFF", "flow monitoring is not switched on")
		return
	}
	q := r.URL.Query()
	out := url.Values{}
	path := "/v1/vm"
	switch strings.TrimPrefix(r.URL.Path, "/api/v1/flows") {
	case "/status":
		h.proxy(w, r, "/v1/status", out, nil)
		return
	case "/vm":
		ns, name := q.Get("namespace"), q.Get("name")
		if ns == "" || name == "" {
			flowsError(w, http.StatusBadRequest, "BAD_REQUEST", "namespace and name are required")
			return
		}
		out.Set("namespace", ns)
		out.Set("name", name)
	case "/top":
		path = "/v1/top"
		limit := flowsDefaultLimit
		if s := q.Get("limit"); s != "" {
			var err error
			if limit, err = strconv.Atoi(s); err != nil || limit < 1 || limit > flowsMaxLimit {
				flowsError(w, http.StatusBadRequest, "BAD_REQUEST", fmt.Sprintf("limit must be a whole number from 1 to %d", flowsMaxLimit))
				return
			}
		}
		out.Set("limit", strconv.Itoa(limit))
	default:
		flowsError(w, http.StatusNotFound, "NOT_FOUND", "unknown flows call")
		return
	}
	from, to, err := h.parseWindow(q)
	if err != nil {
		flowsError(w, http.StatusBadRequest, "BAD_WINDOW", err.Error())
		return
	}
	out.Set("from", from.Format(time.RFC3339))
	out.Set("to", to.Format(time.RFC3339))
	h.proxy(w, r, path, out, &[2]time.Time{from, to})
}

// parseWindow reads window=live or from and to: UTC RFC 3339, from before to,
// at most 7 days.
func (h *FlowsHandler) parseWindow(q url.Values) (time.Time, time.Time, error) {
	if q.Get("window") == "live" {
		to := h.now().UTC().Truncate(time.Second)
		return to.Add(-flowsLiveWindow), to, nil
	}
	if w := q.Get("window"); w != "" {
		return time.Time{}, time.Time{}, errors.New(`window must be "live", or leave it out and give from and to`)
	}
	from, err := parseFlowTime(q, "from")
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	to, err := parseFlowTime(q, "to")
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	if !to.After(from) {
		return time.Time{}, time.Time{}, errors.New("from must be before to")
	}
	if to.Sub(from) > flowsMaxWindow {
		return time.Time{}, time.Time{}, errors.New("the window may be at most 7 days")
	}
	return from, to, nil
}

func parseFlowTime(q url.Values, key string) (time.Time, error) {
	s := q.Get(key)
	if s == "" {
		return time.Time{}, fmt.Errorf("%s is required, or use window=live", key)
	}
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return time.Time{}, fmt.Errorf("%s must be an RFC 3339 time in UTC, such as 2026-10-29T12:00:00Z", key)
	}
	if _, off := t.Zone(); off != 0 {
		return time.Time{}, fmt.Errorf("%s must be in UTC (end with Z), not a local offset", key)
	}
	return t.UTC(), nil
}

func (h *FlowsHandler) proxy(w http.ResponseWriter, r *http.Request, path string, q url.Values, window *[2]time.Time) {
	target := h.collectorURL + path
	if len(q) > 0 {
		target += "?" + q.Encode()
	}
	timeout := h.shortTimeout
	if window != nil && window[1].Sub(window[0]) > flowsLongWindow {
		timeout = h.longTimeout
	}
	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()
	// timedOut: our own deadline passed (not the caller going away) on a
	// windowed call, which the console shows as a window too large.
	timedOut := func(err error) bool {
		return window != nil && errors.Is(err, context.DeadlineExceeded) && r.Context().Err() == nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		slog.ErrorContext(r.Context(), "flows: building the collector request failed", "error", err)
		flowsError(w, http.StatusServiceUnavailable, "COLLECTOR_UNAVAILABLE", "the flow collector address is not valid")
		return
	}
	req.Header.Set("Authorization", "Bearer "+h.token)
	resp, err := h.client.Do(req)
	if err != nil && timedOut(err) {
		slog.WarnContext(r.Context(), "flows: the collector did not answer in time", "path", path, "timeout", timeout)
		flowsError(w, http.StatusGatewayTimeout, "WINDOW_TOO_LARGE", flowsTooLargeMsg)
		return
	}
	if err != nil {
		slog.ErrorContext(r.Context(), "flows: the collector is not reachable", "path", path, "error", err)
		flowsError(w, http.StatusServiceUnavailable, "COLLECTOR_UNAVAILABLE", "the flow collector is not reachable; try again shortly")
		return
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusUnauthorized {
		slog.ErrorContext(r.Context(), "flows: the collector refused the API token; the BFF and collector token Secrets differ")
		flowsError(w, http.StatusServiceUnavailable, "COLLECTOR_UNAVAILABLE", "the flow collector refused the console's credentials; this is a deployment fault, ask a cluster admin")
		return
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, flowsMaxBody+1))
	if err != nil && timedOut(err) {
		slog.WarnContext(r.Context(), "flows: the collector reply did not finish in time", "path", path, "timeout", timeout)
		flowsError(w, http.StatusGatewayTimeout, "WINDOW_TOO_LARGE", flowsTooLargeMsg)
		return
	}
	if err != nil {
		slog.ErrorContext(r.Context(), "flows: reading the collector reply failed", "error", err)
		flowsError(w, http.StatusServiceUnavailable, "COLLECTOR_UNAVAILABLE", "the flow collector reply was cut short; try again")
		return
	}
	if len(body) > flowsMaxBody {
		slog.ErrorContext(r.Context(), "flows: the collector reply is too large", "path", path)
		flowsError(w, http.StatusBadGateway, "COLLECTOR_REPLY_TOO_LARGE", "the flow collector reply is too large; ask for a shorter window")
		return
	}
	if resp.StatusCode != http.StatusOK {
		var e struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(body, &e)
		switch {
		case resp.StatusCode == http.StatusBadRequest:
			msg := e.Error
			if msg == "" {
				msg = "the flow collector did not accept the request"
			}
			flowsError(w, http.StatusBadRequest, "BAD_REQUEST", msg)
		case resp.StatusCode >= 400 && resp.StatusCode <= 599:
			slog.ErrorContext(r.Context(), "flows: the collector returned an error", "path", path, "status", resp.StatusCode, "message", e.Error)
			flowsError(w, resp.StatusCode, "COLLECTOR_ERROR", "the flow collector could not answer")
		default:
			slog.ErrorContext(r.Context(), "flows: the collector sent an unexpected status", "path", path, "status", resp.StatusCode)
			flowsError(w, http.StatusBadGateway, "COLLECTOR_BAD_REPLY", "the flow collector sent a reply the console cannot read")
		}
		return
	}
	if window != nil {
		var obj map[string]json.RawMessage
		if err := json.Unmarshal(body, &obj); err != nil || obj == nil {
			slog.ErrorContext(r.Context(), "flows: the collector reply is not a JSON object", "path", path)
			flowsError(w, http.StatusBadGateway, "COLLECTOR_BAD_REPLY", "the flow collector sent a reply the console cannot read")
			return
		}
		win, _ := json.Marshal(map[string]string{
			"from": window[0].Format(time.RFC3339),
			"to":   window[1].Format(time.RFC3339),
		})
		obj["window"] = win
		if body, err = json.Marshal(obj); err != nil {
			slog.ErrorContext(r.Context(), "flows: adding the window failed", "error", err)
			flowsError(w, http.StatusBadGateway, "COLLECTOR_BAD_REPLY", "the flow collector sent a reply the console cannot read")
			return
		}
	}
	if path == "/v1/vm" && h.plan != nil {
		if plan, err := h.plan(ctx); err != nil {
			slog.WarnContext(r.Context(), "flows: the firewall policies could not be read; rows are shown without rules", "error", err)
		} else {
			body = annotateFirewall(body, plan)
		}
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(body)
}
