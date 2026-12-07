package rovs

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// limitedClient is a client against srv whose waits are recorded, not slept.
func limitedClient(srv *httptest.Server) (*graphQLClient, *[]time.Duration) {
	c, _ := NewClient(ROVSClientConfig{ClusterID: "c-1", Endpoint: srv.URL, TokenSource: staticToken("t")})
	g := c.(*graphQLClient)
	var waits []time.Duration
	g.sleep = func(ctx context.Context, d time.Duration) error {
		waits = append(waits, d)
		return ctx.Err()
	}
	return g, &waits
}

const onePageOK = `{"data":{"node":{"networkAttachments":{"pageInfo":{"hasNextPage":false,"endCursor":null},"edges":[]}}}}`

func TestGraphQL_RetriesOn429AndHonoursRetryAfter(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls < 3 {
			w.Header().Set("Retry-After", "2")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		_, _ = io.WriteString(w, onePageOK)
	}))
	defer srv.Close()
	c, waits := limitedClient(srv)

	if _, err := c.ListAttachments(context.Background(), "c-1"); err != nil {
		t.Fatalf("ListAttachments: %v", err)
	}
	if calls != 3 {
		t.Errorf("calls = %d, want 3 (two refused, one served)", calls)
	}
	if len(*waits) != 2 || (*waits)[0] != 2*time.Second || (*waits)[1] != 2*time.Second {
		t.Errorf("waits = %v, want two of 2s from Retry-After", *waits)
	}
}

func TestGraphQL_429WithoutRetryAfterBacksOffAndGivesUp(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer srv.Close()
	c, waits := limitedClient(srv)

	_, err := c.ListAttachments(context.Background(), "c-1")
	if err == nil || !strings.Contains(err.Error(), "429") {
		t.Fatalf("err = %v, want one naming 429", err)
	}
	if calls != maxAttempts {
		t.Errorf("calls = %d, want %d", calls, maxAttempts)
	}
	for i := 1; i < len(*waits); i++ {
		if (*waits)[i] <= (*waits)[i-1] {
			t.Errorf("waits do not grow: %v", *waits)
		}
	}
}

func TestGraphQL_RetryWaitIsCapped(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "3600")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer srv.Close()
	c, waits := limitedClient(srv)
	_, _ = c.ListAttachments(context.Background(), "c-1")
	for _, d := range *waits {
		if d > maxRetryWait {
			t.Errorf("wait %v is over the cap %v", d, maxRetryWait)
		}
	}
}

func TestGraphQL_CancelDuringRetryWaitStops(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer srv.Close()
	c, _ := limitedClient(srv)
	ctx, cancel := context.WithCancel(context.Background())
	c.sleep = func(ctx context.Context, d time.Duration) error { cancel(); return ctx.Err() }
	if _, err := c.ListAttachments(ctx, "c-1"); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

func TestGraphQL_Other4xxIsNotRetried(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.WriteHeader(http.StatusForbidden)
	}))
	defer srv.Close()
	c, _ := limitedClient(srv)
	if _, err := c.ListAttachments(context.Background(), "c-1"); err == nil {
		t.Fatal("expected an error")
	}
	if calls != 1 {
		t.Errorf("calls = %d, want 1", calls)
	}
}

func TestGraphQL_ListStopsAtThePageCap(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		_, _ = io.WriteString(w, fmt.Sprintf(`{"data":{"node":{"networkAttachments":{"pageInfo":{"hasNextPage":true,"endCursor":"c-%d"},"edges":[]}}}}`, calls))
	}))
	defer srv.Close()
	c, _ := limitedClient(srv)

	_, err := c.ListAttachments(context.Background(), "c-1")
	if !errors.Is(err, errTooManyPages) {
		t.Fatalf("err = %v, want errTooManyPages", err)
	}
	if calls != maxListPages {
		t.Errorf("calls = %d, want the cap %d", calls, maxListPages)
	}
}

func TestGraphQL_ListStopsWhenTheCursorDoesNotMove(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		_, _ = io.WriteString(w, `{"data":{"node":{"networkAttachments":{"pageInfo":{"hasNextPage":true,"endCursor":"same"},"edges":[]}}}}`)
	}))
	defer srv.Close()
	c, _ := limitedClient(srv)

	if _, err := c.ListAttachments(context.Background(), "c-1"); !errors.Is(err, errCursorStuck) {
		t.Fatalf("err = %v, want errCursorStuck", err)
	}
	if calls > 3 {
		t.Errorf("calls = %d, want it to stop within a few", calls)
	}
}
