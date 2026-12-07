package vpc

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"testing"
	"time"
)

func TestVPCClient_HasTimeout(t *testing.T) {
	c, err := NewClient(ClientConfig{APIKey: "key", Region: "eu-de"})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	svc := c.(*vpcClient).service.Service

	if got := svc.GetHTTPClient().Timeout; got != 60*time.Second {
		t.Errorf("HTTP client timeout = %v, want 60s: a stalled VPC call must not hold a reconcile forever", got)
	}
	if svc.Client == svc.GetHTTPClient() {
		t.Error("SDK retries are not enabled: 429 and 5xx responses are not retried")
	}
}

func TestRetryPolicy(t *testing.T) {
	respFor := func(method string, status int) *http.Response {
		return &http.Response{StatusCode: status, Request: &http.Request{Method: method}}
	}
	transportErr := func(method string) error {
		// The HTTP client wraps transport errors in *url.Error.
		return &url.Error{Op: method, Err: &unsafeToRetryError{err: errors.New("connection reset")}}
	}
	plainErr := &url.Error{Op: "GET", Err: errors.New("connection reset")}

	cases := []struct {
		name string
		resp *http.Response
		err  error
		want bool
	}{
		{"POST 429 is retried", respFor("POST", 429), nil, true},
		{"POST 500 is not retried", respFor("POST", 500), nil, false},
		{"POST 503 is not retried", respFor("POST", 503), nil, false},
		{"POST transport error is not retried", nil, transportErr("POST"), false},
		{"POST 201 is not retried", respFor("POST", 201), nil, false},
		{"GET 429 is retried", respFor("GET", 429), nil, true},
		{"GET 503 is retried", respFor("GET", 503), nil, true},
		{"GET transport error is retried", nil, plainErr, true},
		{"GET 200 is not retried", respFor("GET", 200), nil, false},
		{"GET 404 is not retried", respFor("GET", 404), nil, false},
		{"PUT 500 is retried", respFor("PUT", 500), nil, true},
		{"PATCH 503 is retried", respFor("PATCH", 503), nil, true},
		{"DELETE 502 is retried", respFor("DELETE", 502), nil, true},
		{"DELETE transport error is retried", nil, plainErr, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := sdkRetryPolicy(context.Background(), tc.resp, tc.err)
			if err != nil {
				t.Fatalf("policy error: %v", err)
			}
			if got != tc.want {
				t.Errorf("retry = %v, want %v", got, tc.want)
			}
		})
	}
}
