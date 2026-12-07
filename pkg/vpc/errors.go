package vpc

import (
	"errors"
	"net/http"
	"strings"

	"github.com/IBM/go-sdk-core/v5/core"
)

// IsNotFoundError returns true when err represents a "not found" response
// from the VPC API. It matches the known error substrings used across the
// VPC client to avoid duplicated inline string matching.
func IsNotFoundError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "not_found") ||
		strings.Contains(msg, "not found") ||
		strings.Contains(msg, "could not be found") ||
		strings.Contains(msg, "failed to get the network interface")
}

// IsConflictError reports whether err is an HTTP 409 from the VPC API. A
// load balancer answers 409 while it is updating; callers try again later.
func IsConflictError(err error) bool {
	var p *core.HTTPProblem
	return errors.As(err, &p) && p.Response != nil && p.Response.StatusCode == http.StatusConflict
}

// IsClientError reports whether err is an HTTP 4xx other than 408 or 429: the
// API refused the request, and the same request will be refused again.
func IsClientError(err error) bool {
	var p *core.HTTPProblem
	if !errors.As(err, &p) || p.Response == nil {
		return false
	}
	code := p.Response.StatusCode
	return code >= 400 && code < 500 && code != http.StatusRequestTimeout && code != http.StatusTooManyRequests
}
