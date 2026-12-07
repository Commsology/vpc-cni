package networkgateway

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func agentServer(t *testing.T, handler http.HandlerFunc) *httpMemberClient {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return &httpMemberClient{http: &http.Client{Timeout: time.Second}, baseURL: func(string) string { return srv.URL }}
}

func TestHTTPMemberClient_HealthIsNilOnlyOn200(t *testing.T) {
	ok := agentServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" {
			t.Errorf("path = %s", r.URL.Path)
		}
		w.WriteHeader(200)
	})
	if err := ok.Health(context.Background(), "1.2.3.4"); err != nil {
		t.Errorf("200 means healthy, got %v", err)
	}
	bad := agentServer(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(503) })
	if err := bad.Health(context.Background(), "1.2.3.4"); err == nil {
		t.Error("503 means not ready")
	}
}

func TestHTTPMemberClient_SetRoleSendsTheOrderAndReadsTheAnswer(t *testing.T) {
	var body string
	status := 200
	c := agentServer(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		body = string(b)
		if r.Method != http.MethodPost || r.URL.Path != "/role" {
			t.Errorf("request = %s %s", r.Method, r.URL.Path)
		}
		w.WriteHeader(status)
	})
	accepted, err := c.SetRole(context.Background(), "1.2.3.4", "active", 7)
	if err != nil || !accepted {
		t.Fatalf("accepted = %v, err = %v", accepted, err)
	}
	if !strings.Contains(body, "role=active") || !strings.Contains(body, "epoch=7") {
		t.Errorf("body = %q", body)
	}
	status = 409
	if accepted, err := c.SetRole(context.Background(), "1.2.3.4", "active", 3); err != nil || accepted {
		t.Errorf("409 is a refusal, not an error: accepted %v err %v", accepted, err)
	}
	status = 500
	if _, err := c.SetRole(context.Background(), "1.2.3.4", "active", 3); err == nil {
		t.Error("a 500 is an error")
	}
}

func TestHTTPMemberClient_RoleParsesTheReply(t *testing.T) {
	c := agentServer(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("role=standby&epoch=4")) })
	role, epoch, err := c.Role(context.Background(), "1.2.3.4")
	if err != nil || role != "standby" || epoch != 4 {
		t.Errorf("role %q epoch %d err %v", role, epoch, err)
	}
}

func TestHTTPMemberClient_DoesNotFollowRedirects(t *testing.T) {
	elsewhere := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(200) }))
	defer elsewhere.Close()
	c := agentServer(t, func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, elsewhere.URL, http.StatusFound) })
	c.http.CheckRedirect = nil // the production constructor sets it; agentServer builds a bare client
	prod := NewHTTPMemberClient().(*httpMemberClient)
	prod.baseURL = c.baseURL
	if err := prod.Health(context.Background(), "1.2.3.4"); err == nil {
		t.Error("a redirect from the agent address must not be followed to another host")
	}
}

func TestHTTPMemberClient_LeasesAreNotTruncatedOrTrimmed(t *testing.T) {
	lease := strings.Repeat("1700000000 aa:bb:cc:dd:ee:01 10.99.0.50 vm1 *\n", 400) // about 18 KB
	c := agentServer(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(lease)) })
	got, found, err := c.Leases(context.Background(), "1.2.3.4", "net2")
	if err != nil || !found || got != lease {
		t.Errorf("a lease file of %d bytes comes back whole: found %v err %v got %d bytes", len(lease), found, err, len(got))
	}
}

func TestHTTPMemberClient_ALeaseFileOverTheLimitIsAnErrorNotACutCopy(t *testing.T) {
	big := strings.Repeat("x", (1<<20)+10)
	c := agentServer(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(big)) })
	if _, _, err := c.Leases(context.Background(), "1.2.3.4", "net2"); err == nil {
		t.Error("a copy cut at the limit would replace a good file with half of one")
	}
}

// An epoch that does not fit an int64 used to be read as the maximum value, which
// the operator then copied into status; the next role change wrapped negative and
// no member accepted it again (review of the HA branch).
func TestHTTPMemberClient_RoleRefusesAnEpochItCannotRead(t *testing.T) {
	c := agentServer(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("role=active&epoch=99999999999999999999"))
	})
	if _, epoch, err := c.Role(context.Background(), "1.2.3.4"); err == nil {
		t.Errorf("an unreadable epoch must be an error, got epoch %d", epoch)
	}
}

// Issue #140, run 4: with a 2 s probe timeout the beat on a dead member lasted
// just over 2 s, so every second tick was skipped and three misses took about 9 s.
// A probe of a stalled agent must give up inside one heartbeat.
func TestHTTPMemberClient_HealthGivesUpWithinAHeartbeat(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		select {
		case <-release:
		case <-time.After(3 * time.Second):
		}
	}))
	t.Cleanup(func() { close(release); srv.Close() })
	c := &httpMemberClient{http: &http.Client{Timeout: 3 * time.Second}, baseURL: func(string) string { return srv.URL }}
	start := time.Now()
	err := c.Health(context.Background(), "1.2.3.4")
	if err == nil {
		t.Fatal("a stalled agent is not healthy")
	}
	if took := time.Since(start); took > time.Second {
		t.Errorf("probe took %v, want under 1 s so a beat ends before the next tick", took)
	}
	if !isTransportFailure(err) {
		t.Errorf("a timed-out probe is a transport failure: %v", err)
	}
}
