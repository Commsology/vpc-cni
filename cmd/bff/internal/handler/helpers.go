package handler

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/IBM/rovs-vpc-cni-lite/cmd/bff/internal/auth"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
)

// statusRecorder wraps http.ResponseWriter to capture the status code.
type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

// LoggingMiddleware logs every HTTP request with method, path, status, and duration.
func LoggingMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		user := ""
		if u := auth.GetUserFromContext(r.Context()); u != nil {
			user = u.Name
		}
		slog.Info("http request",
			"method", r.Method,
			"path", r.URL.Path,
			"status", rec.status,
			"duration_ms", time.Since(start).Milliseconds(),
			"remote", r.RemoteAddr,
			"user", user,
		)
	})
}

// WriteJSON writes a JSON response with the given status code and data.
func WriteJSON(w http.ResponseWriter, statusCode int, data interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(statusCode)
	if err := json.NewEncoder(w).Encode(data); err != nil {
		http.Error(w, "failed to encode response", http.StatusInternalServerError)
	}
}

// WriteError writes a JSON error response.
func WriteError(w http.ResponseWriter, statusCode int, message string, code string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(statusCode)
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"error": map[string]interface{}{
			"code":    code,
			"message": message,
		},
	})
}

// ExtractPathParam extracts the last segment from a URL path.
// For example, "/api/v1/security-groups/abc123" returns "abc123".
func ExtractPathParam(path string, prefix string) string {
	trimmed := strings.TrimPrefix(path, prefix)
	trimmed = strings.TrimPrefix(trimmed, "/")
	// Return everything up to the next "/" (or the whole string)
	if idx := strings.Index(trimmed, "/"); idx != -1 {
		return trimmed[:idx]
	}
	return trimmed
}

// ReadJSON reads and decodes the request body, which must hold exactly one JSON
// value. A field the target does not have, or anything after the value, is an
// error. Targets that are maps accept any field.
func ReadJSON(r *http.Request, v interface{}) error {
	defer func() { _ = r.Body.Close() }()
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if dec.More() {
		return errors.New("unexpected data after the JSON value")
	}
	return nil
}

// writeBadBody answers a body ReadJSON refused with 400 and says what is wrong
// with it. The decoder's text only quotes what the caller sent.
func writeBadBody(w http.ResponseWriter, err error) {
	WriteError(w, http.StatusBadRequest, "invalid request body: "+err.Error(), "INVALID_REQUEST")
}

// GetQueryParam extracts a query parameter from the request.
func GetQueryParam(r *http.Request, name string) string {
	return r.URL.Query().Get(name)
}

// mapK8sError maps a Kubernetes API error to an HTTP status code and error code string.
func mapK8sError(err error) (int, string) {
	if apierrors.IsNotFound(err) {
		return http.StatusNotFound, "NOT_FOUND"
	}
	if apierrors.IsForbidden(err) {
		return http.StatusForbidden, "FORBIDDEN"
	}
	if apierrors.IsConflict(err) {
		return http.StatusConflict, "CONFLICT"
	}
	if apierrors.IsUnauthorized(err) {
		return http.StatusUnauthorized, "UNAUTHORIZED"
	}
	return http.StatusInternalServerError, "INTERNAL_ERROR"
}

// k8sErrorMessage returns text that is safe to show a client for a Kubernetes
// API error. Only the classes a caller can act on get a message; anything else
// is "internal error", because raw API-server text can name internal hosts,
// webhooks and other detail. Callers log the full error before calling this.
func k8sErrorMessage(err error) string {
	switch {
	case apierrors.IsNotFound(err):
		return "not found"
	case apierrors.IsAlreadyExists(err):
		return "already exists"
	case apierrors.IsConflict(err):
		return "conflict: the object changed, retry"
	case apierrors.IsForbidden(err):
		return "forbidden"
	case apierrors.IsUnauthorized(err):
		return "unauthorized"
	case apierrors.IsInvalid(err):
		return "rejected as invalid"
	default:
		return "internal error"
	}
}

// ExtractSubPathParam extracts a sub-path parameter after the resource ID.
// For example, "/api/v1/security-groups/abc123/rules/rule456" with prefix "/api/v1/security-groups/"
// and sub "rules/" returns "rule456".
func ExtractSubPathParam(path string, prefix string, sub string) string {
	trimmed := strings.TrimPrefix(path, prefix)
	idx := strings.Index(trimmed, sub)
	if idx == -1 {
		return ""
	}
	remainder := trimmed[idx+len(sub):]
	remainder = strings.TrimPrefix(remainder, "/")
	if slashIdx := strings.Index(remainder, "/"); slashIdx != -1 {
		return remainder[:slashIdx]
	}
	return remainder
}

// maxBodyBytes bounds every request body.
const maxBodyBytes = 1 << 20

// LimitBody rejects request bodies larger than maxBodyBytes. A declared
// length over the limit gets 413 at once; a body of unknown length is cut off
// at the limit while it is read.
func LimitBody(next http.Handler) http.Handler {
	limited := http.MaxBytesHandler(next, maxBodyBytes)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ContentLength > maxBodyBytes {
			WriteError(w, http.StatusRequestEntityTooLarge, "request body too large", "BODY_TOO_LARGE")
			return
		}
		limited.ServeHTTP(w, r)
	})
}

// LimitConcurrency lets at most max requests run at once. One more gets 503 and
// a hint to retry, so a burst of slow requests cannot use up the BFF's memory
// and connections. The health checks always run.
func LimitConcurrency(max int, next http.Handler) http.Handler {
	slots := make(chan struct{}, max)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" || r.URL.Path == "/readyz" {
			next.ServeHTTP(w, r)
			return
		}
		select {
		case slots <- struct{}{}:
			defer func() { <-slots }()
			next.ServeHTTP(w, r)
		default:
			w.Header().Set("Retry-After", "1")
			WriteError(w, http.StatusServiceUnavailable, "too many requests in progress", "BUSY")
		}
	})
}

// SecurityHeaders sets the response headers for a JSON API: nothing is cached,
// nothing may be framed or loaded as a page, and browsers keep to HTTPS.
func SecurityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Cache-Control", "no-store")
		h.Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
		h.Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
		h.Set("X-Content-Type-Options", "nosniff")
		next.ServeHTTP(w, r)
	})
}

var dnsLabel = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`)

// validName reports whether s is a DNS-1123 label, the form Kubernetes uses
// for object and namespace names. Anything else is kept out of metric queries.
func validName(s string) bool { return dnsLabel.MatchString(s) }

const (
	defaultQueryRange = time.Hour
	defaultQueryStep  = time.Minute
	maxQueryRange     = 7 * 24 * time.Hour
	minQueryStep      = 15 * time.Second
)

// clampRange parses the range and step query parameters (for example "1h",
// "30s", "7d"). Empty values take defaults, a range over seven days is an
// error, and a step under 15 seconds is raised to 15 seconds.
func clampRange(rangeStr, stepStr string) (time.Duration, time.Duration, error) {
	rng, err := parseQueryDuration(rangeStr, defaultQueryRange)
	if err != nil {
		return 0, 0, fmt.Errorf("range: %w", err)
	}
	if rng > maxQueryRange {
		return 0, 0, errors.New("range: must be at most 7d")
	}
	step, err := parseQueryDuration(stepStr, defaultQueryStep)
	if err != nil {
		return 0, 0, fmt.Errorf("step: %w", err)
	}
	return rng, max(step, minQueryStep), nil
}

// queryWindow reads the range and step query parameters and returns the
// Prometheus start, end and step for them, as Unix seconds and a seconds
// duration.
func queryWindow(r *http.Request) (start, end, step string, err error) {
	rng, st, err := clampRange(r.URL.Query().Get("range"), r.URL.Query().Get("step"))
	if err != nil {
		return "", "", "", err
	}
	now := time.Now()
	return strconv.FormatInt(now.Add(-rng).Unix(), 10), strconv.FormatInt(now.Unix(), 10),
		strconv.Itoa(int(st.Seconds())) + "s", nil
}

// parseQueryDuration parses a Prometheus-style duration: a whole number and
// one unit of s, m, h or d.
func parseQueryDuration(s string, def time.Duration) (time.Duration, error) {
	if s == "" {
		return def, nil
	}
	if len(s) < 2 {
		return 0, fmt.Errorf("invalid duration %q", s)
	}
	n, err := strconv.Atoi(s[:len(s)-1])
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("invalid duration %q", s)
	}
	switch s[len(s)-1] {
	case 's':
		return time.Duration(n) * time.Second, nil
	case 'm':
		return time.Duration(n) * time.Minute, nil
	case 'h':
		return time.Duration(n) * time.Hour, nil
	case 'd':
		return time.Duration(n) * 24 * time.Hour, nil
	}
	return 0, fmt.Errorf("invalid duration %q", s)
}

// writeK8sFailure answers a failed Kubernetes read or change. A refusal by
// Kubernetes (the caller lacks the right) is 403, a missing object or a
// namespace the caller may not see is 404, an expired or missing token is
// 401, and the text is fixed so API-server wording never reaches the client.
// A request the API server rejects as invalid is 422 with its reason, because
// that reason is about what the caller sent and they need it to fix it.
// Anything else is a server error with the handler's own message and code.
func writeK8sFailure(w http.ResponseWriter, r *http.Request, err error, msg, code string) {
	slog.ErrorContext(r.Context(), msg, "method", r.Method, "path", r.URL.Path, "error", err)
	switch {
	case apierrors.IsForbidden(err):
		WriteError(w, http.StatusForbidden, "you do not have the right to do this", "FORBIDDEN")
	case apierrors.IsUnauthorized(err):
		WriteError(w, http.StatusUnauthorized, "unauthorized", "UNAUTHORIZED")
	case apierrors.IsNotFound(err):
		WriteError(w, http.StatusNotFound, "not found", "NOT_FOUND")
	case apierrors.IsInvalid(err):
		WriteError(w, http.StatusUnprocessableEntity, err.Error(), "INVALID")
	default:
		WriteError(w, http.StatusInternalServerError, msg, code)
	}
}

// writeInternalError logs err and answers with a fixed message, so upstream
// error text (VPC SDK, Kubernetes) never reaches the client.
func writeInternalError(w http.ResponseWriter, r *http.Request, err error) {
	slog.ErrorContext(r.Context(), "request failed", "method", r.Method, "path", r.URL.Path, "error", err)
	WriteError(w, http.StatusInternalServerError, "internal error", "INTERNAL")
}
