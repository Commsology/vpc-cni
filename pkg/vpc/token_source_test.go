package vpc

import (
	"testing"
)

func TestNewIAMTokenSource_ReturnsNonNilFunc(t *testing.T) {
	// NewIAMTokenSource must return a non-nil closure for any non-empty key.
	// We deliberately do NOT call the returned func — that would hit the IAM
	// network endpoint.
	fn := NewIAMTokenSource("dummy-api-key")
	if fn == nil {
		t.Fatal("expected non-nil token source func, got nil")
	}
}
