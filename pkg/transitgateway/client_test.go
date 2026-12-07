package transitgateway

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"
)

// fakeAPI serves the routes given as "METHOD /path" and checks the version
// query and the bearer token on every request. body is the decoded request.
func fakeAPI(t *testing.T, routes map[string]func(body map[string]any) (int, string)) Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.URL.Query().Get("version"); got != "2020-03-31" {
			t.Errorf("%s %s: version = %q", r.Method, r.URL.Path, got)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer t" {
			t.Errorf("Authorization = %q", got)
		}
		h, ok := routes[r.Method+" "+r.URL.Path]
		if !ok {
			t.Errorf("unexpected call %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotImplemented)
			return
		}
		var body map[string]any
		if b, _ := io.ReadAll(r.Body); len(b) > 0 {
			if err := json.Unmarshal(b, &body); err != nil {
				t.Errorf("body is not JSON: %s", b)
			}
		}
		code, out := h(body)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_, _ = io.WriteString(w, out)
	}))
	t.Cleanup(srv.Close)
	return New(Config{Endpoint: srv.URL, TokenSource: func(context.Context) (string, error) { return "t", nil }})
}

func i64(v int64) *int64 { return &v }

func TestCreatePrefixFilter_SendsDenyWithLEAndBefore(t *testing.T) {
	var sent map[string]any
	c := fakeAPI(t, map[string]func(map[string]any) (int, string){
		"POST /transit_gateways/gw/connections/c1/prefix_filters": func(b map[string]any) (int, string) {
			sent = b
			return 201, `{"id":"f1","action":"deny","prefix":"10.254.10.0/24","le":32}`
		},
	})
	got, err := c.CreatePrefixFilter(context.Background(), "gw", "c1", PrefixFilter{Action: "deny", Prefix: "10.254.10.0/24", LE: i64(32)}, "f0")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"action": "deny", "prefix": "10.254.10.0/24", "le": float64(32), "before": "f0"}
	if !reflect.DeepEqual(sent, want) {
		t.Errorf("sent %v, want %v", sent, want)
	}
	if got.ID != "f1" || got.LE == nil || *got.LE != 32 {
		t.Errorf("got %+v", got)
	}
}

func TestCreatePrefixFilter_LastSendsNoBefore(t *testing.T) {
	var sent map[string]any
	c := fakeAPI(t, map[string]func(map[string]any) (int, string){
		"POST /transit_gateways/gw/connections/c1/prefix_filters": func(b map[string]any) (int, string) {
			sent = b
			return 201, `{"id":"f1","action":"deny","prefix":"10.254.10.0/24"}`
		},
	})
	if _, err := c.CreatePrefixFilter(context.Background(), "gw", "c1", PrefixFilter{Action: "deny", Prefix: "10.254.10.0/24"}, ""); err != nil {
		t.Fatal(err)
	}
	if _, ok := sent["before"]; ok {
		t.Errorf("sent before for a last filter: %v", sent)
	}
	if _, ok := sent["le"]; ok {
		t.Errorf("sent le that was not set: %v", sent)
	}
}

func TestListPrefixFilters_ReadsOrder(t *testing.T) {
	c := fakeAPI(t, map[string]func(map[string]any) (int, string){
		"GET /transit_gateways/gw/connections/c1/prefix_filters": func(map[string]any) (int, string) {
			return 200, `{"prefix_filters":[{"id":"f0","action":"permit","prefix":"10.0.0.0/8"},{"id":"f1","action":"deny","prefix":"10.254.10.0/24","le":32,"created_at":"2026-10-26T11:40:39.487Z"}]}`
		},
	})
	got, err := c.ListPrefixFilters(context.Background(), "gw", "c1")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].ID != "f0" || got[1].ID != "f1" || *got[1].LE != 32 || got[0].LE != nil {
		t.Errorf("got %+v", got)
	}
	if want := time.Date(2026, 10, 26, 11, 40, 39, 487000000, time.UTC); !got[1].CreatedAt.Equal(want) {
		t.Errorf("CreatedAt = %v, want %v", got[1].CreatedAt, want)
	}
}

func TestDeletePrefixFilter_NotFoundIsNotFound(t *testing.T) {
	c := fakeAPI(t, map[string]func(map[string]any) (int, string){
		"DELETE /transit_gateways/gw/connections/c1/prefix_filters/f1": func(map[string]any) (int, string) {
			return 404, `{"errors":[{"code":"not_found","message":"Prefix filter not found"}]}`
		},
	})
	err := c.DeletePrefixFilter(context.Background(), "gw", "c1", "f1")
	if !IsNotFound(err) {
		t.Errorf("IsNotFound(%v) = false", err)
	}
}

func TestAPIError_CarriesTheMessage(t *testing.T) {
	c := fakeAPI(t, map[string]func(map[string]any) (int, string){
		"POST /transit_gateways/gw/connections/c1/prefix_filters": func(map[string]any) (int, string) {
			return 412, `{"errors":[{"code":"precondition_failed","message":"This request would exceed the limit for connections with prefix filters on a gateway."}]}`
		},
	})
	_, err := c.CreatePrefixFilter(context.Background(), "gw", "c1", PrefixFilter{Action: "deny", Prefix: "10.254.10.0/24"}, "")
	if err == nil || IsNotFound(err) {
		t.Fatalf("err = %v", err)
	}
	if got := err.Error(); !containsAll(got, "412", "exceed the limit") {
		t.Errorf("error %q lacks the status or the message", got)
	}
}

func TestRouteReport_MapsRoutesByConnection(t *testing.T) {
	c := fakeAPI(t, map[string]func(map[string]any) (int, string){
		"GET /transit_gateways/gw/route_reports/r1": func(map[string]any) (int, string) {
			return 200, `{"id":"r1","status":"complete","created_at":"2026-10-26T14:22:02Z","connections":[{"id":"c1","name":"prod","routes":[{"prefix":"10.254.10.0/24"},{"prefix":"10.250.0.0/22"}]},{"id":"c2","name":"dr"}]}`
		},
		"POST /transit_gateways/gw/route_reports": func(map[string]any) (int, string) {
			return 202, `{"id":"r2","status":"pending","created_at":"2026-10-26T14:23:00Z"}`
		},
	})
	got, err := c.GetRouteReport(context.Background(), "gw", "r1")
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != "complete" || !reflect.DeepEqual(got.Routes["c1"], []string{"10.254.10.0/24", "10.250.0.0/22"}) || len(got.Routes["c2"]) != 0 {
		t.Errorf("got %+v", got)
	}
	if got.CreatedAt.IsZero() {
		t.Error("CreatedAt not read")
	}
	created, err := c.CreateRouteReport(context.Background(), "gw")
	if err != nil || created.ID != "r2" || created.Status != "pending" {
		t.Errorf("created %+v, %v", created, err)
	}
}

func TestGetConnection_ReadsStatusAndDefault(t *testing.T) {
	c := fakeAPI(t, map[string]func(map[string]any) (int, string){
		"GET /transit_gateways/gw/connections/c1": func(map[string]any) (int, string) {
			return 200, `{"id":"c1","name":"prod","network_type":"vpc","status":"attached","prefix_filters_default":"permit"}`
		},
		"GET /transit_gateways/gw": func(map[string]any) (int, string) {
			return 200, `{"id":"gw","name":"tgw-de","crn":"crn:v1:x","location":"eu-de","status":"available"}`
		},
	})
	got, err := c.GetConnection(context.Background(), "gw", "c1")
	if err != nil || got.Status != "attached" || got.DefaultFilter != "permit" || got.NetworkType != "vpc" {
		t.Errorf("got %+v, %v", got, err)
	}
	g, err := c.GetGateway(context.Background(), "gw")
	if err != nil || g.CRN != "crn:v1:x" || g.Location != "eu-de" {
		t.Errorf("gateway %+v, %v", g, err)
	}
}

func TestTokenError_FailsWithoutRequest(t *testing.T) {
	called := false
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true }))
	t.Cleanup(srv.Close)
	c := New(Config{Endpoint: srv.URL, TokenSource: func(context.Context) (string, error) { return "", errors.New("no key") }})
	if _, err := c.GetGateway(context.Background(), "gw"); err == nil {
		t.Error("want an error")
	}
	if called {
		t.Error("a request was made without a token")
	}
}

func containsAll(s string, parts ...string) bool {
	for _, p := range parts {
		if !strings.Contains(s, p) {
			return false
		}
	}
	return true
}

// A 429 was not processed, so it is safe to send again for any method.
func TestDo_RetriesTooManyRequests(t *testing.T) {
	calls := 0
	c := fakeAPI(t, map[string]func(map[string]any) (int, string){
		"POST /transit_gateways/gw/connections/c1/prefix_filters": func(map[string]any) (int, string) {
			calls++
			if calls < 3 {
				return 429, `{"errors":[{"message":"rate limited"}]}`
			}
			return 201, `{"id":"f1","action":"deny","prefix":"10.254.10.0/24","le":32}`
		},
	})
	c.(*client).retryWait = time.Millisecond
	if _, err := c.CreatePrefixFilter(context.Background(), "gw", "c1", PrefixFilter{Action: "deny", Prefix: "10.254.10.0/24", LE: i64(32)}, ""); err != nil {
		t.Fatalf("err = %v after %d calls", err, calls)
	}
	if calls != 3 {
		t.Errorf("calls = %d, want 3", calls)
	}
}

func TestDo_GivesUpOnTooManyRequests(t *testing.T) {
	calls := 0
	c := fakeAPI(t, map[string]func(map[string]any) (int, string){
		"GET /transit_gateways/gw": func(map[string]any) (int, string) { calls++; return 429, `{}` },
	})
	c.(*client).retryWait = time.Millisecond
	_, err := c.GetGateway(context.Background(), "gw")
	if !IsTransient(err) || calls != maxAttempts {
		t.Errorf("err = %v, calls = %d, want a transient error after %d", err, calls, maxAttempts)
	}
}

func TestGetConnection_ReadsNetworkID(t *testing.T) {
	c := fakeAPI(t, map[string]func(map[string]any) (int, string){
		"GET /transit_gateways/gw/connections/c1": func(map[string]any) (int, string) {
			return 200, `{"id":"c1","network_type":"vpc","network_id":"crn:v1:bluemix:public:is:eu-de:a/acc::vpc:r010-x","status":"attached"}`
		},
	})
	got, err := c.GetConnection(context.Background(), "gw", "c1")
	if err != nil || got.NetworkID != "crn:v1:bluemix:public:is:eu-de:a/acc::vpc:r010-x" {
		t.Errorf("got %+v, %v", got, err)
	}
}
