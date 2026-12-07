package vpc

import (
	"errors"
	"fmt"
	"testing"

	"github.com/IBM/go-sdk-core/v5/core"
)

func TestIsNotFoundError(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{"nil error", nil, false},
		{"not_found underscore", errors.New("VPC API error: not_found"), true},
		{"not found space", errors.New("resource not found"), true},
		{"failed to get the network interface", errors.New("failed to get the network interface"), true},
		{"VPN gateway could not be found", errors.New("VPC API ListVPNConnections(gw-1): The VPN gateway 'gw-1' could not be found."), true},
		{"unrelated error", errors.New("quota exceeded"), false},
		{"VPC API DeleteVNI not_found wrapped", errors.New("VPC API DeleteVNI(vni-123): not_found"), true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := IsNotFoundError(tt.err)
			if got != tt.want {
				t.Errorf("IsNotFoundError(%v) = %v, want %v", tt.err, got, tt.want)
			}
		})
	}
}

func TestIsClientError(t *testing.T) {
	problem := func(code int) error {
		return fmt.Errorf("listing tags: %w", &core.HTTPProblem{IBMProblem: &core.IBMProblem{Summary: "x"}, Response: &core.DetailedResponse{StatusCode: code}})
	}
	for code, want := range map[int]bool{400: true, 403: true, 404: true, 408: false, 429: false, 500: false, 503: false} {
		if got := IsClientError(problem(code)); got != want {
			t.Errorf("IsClientError(%d) = %v, want %v", code, got, want)
		}
	}
	if IsClientError(errors.New("dial tcp: timeout")) || IsClientError(nil) {
		t.Error("an error with no HTTP answer is not a client error")
	}
}
