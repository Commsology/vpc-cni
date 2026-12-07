package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/IBM/rovs-vpc-cni-lite/cmd/bff/internal/thanos"
)

func TestObservabilitySummary_NoThanos(t *testing.T) {
	h := NewObservabilityHandler(nil, allowAllMetrics{})
	req := httptest.NewRequest(http.MethodGet, "/api/v1/observability/summary", nil)
	w := httptest.NewRecorder()

	h.GetSummary(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("want 200, got %d", w.Code)
	}
	var got ObservabilitySummary
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got.ThanosAvailable {
		t.Fatalf("want thanosAvailable=false when no thanos client")
	}
}

// fakeThanos returns an httptest server + a thanos.Client pointed at it. The
// server records queries and returns a fixed instant scalar and range series so
// the handler's query strings and shaping can be asserted.
func fakeThanos(t *testing.T, recorded *[]string) (*httptest.Server, *thanos.Client) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query().Get("query")
		*recorded = append(*recorded, q)
		if strings.Contains(r.URL.Path, "query_range") {
			// range: one series with two samples value 100
			_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"matrix","result":[{"metric":{},"values":[[1,"100"],[2,"100"]]}]}}`))
			return
		}
		// instant: single scalar 5
		_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[{"metric":{},"value":[1,"5"]}]}}`))
	}))
	return srv, thanos.NewClient(srv.URL)
}

func TestObservabilitySummary_Throughput(t *testing.T) {
	var recorded []string
	srv, client := fakeThanos(t, &recorded)
	defer srv.Close()

	h := NewObservabilityHandler(client, allowAllMetrics{})
	req := httptest.NewRequest(http.MethodGet, "/api/v1/observability/summary?range=1h&step=1m", nil)
	w := httptest.NewRecorder()
	h.GetSummary(w, req)

	var got ObservabilitySummary
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !got.ThanosAvailable {
		t.Fatalf("want thanosAvailable=true")
	}
	if got.Throughput.RxBps != 5 || got.Throughput.TxBps != 5 {
		t.Fatalf("want rx/tx bps 5, got %+v", got.Throughput)
	}
	if len(got.Throughput.RxSeries) != 2 {
		t.Fatalf("want 2 rx series points, got %d", len(got.Throughput.RxSeries))
	}
	if got.ErrorRate.RxPerSec != 5 {
		t.Fatalf("want error rx/sec 5, got %v", got.ErrorRate.RxPerSec)
	}
	joined := strings.Join(recorded, " | ")
	for _, want := range []string{
		"sum(rate(router_interface_rx_bytes_total[5m]))",
		"sum(rate(router_interface_tx_bytes_total[5m]))",
		"sum(rate(router_interface_rx_errors_total[5m]))",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected query %q issued; got: %s", want, joined)
		}
	}
	_ = url.Values{}
	_ = context.Background()
}

func TestObservabilitySummary_ConntrackDHCPSorted(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query().Get("query")
		switch {
		case strings.Contains(q, "router_conntrack_entries"):
			_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[
				{"metric":{"pod":"vng-gw-a"},"value":[1,"20"]},
				{"metric":{"pod":"vng-gw-b"},"value":[1,"90"]}]}}`))
		case strings.Contains(q, "router_conntrack_max"):
			_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[
				{"metric":{"pod":"vng-gw-a"},"value":[1,"100"]},
				{"metric":{"pod":"vng-gw-b"},"value":[1,"100"]}]}}`))
		case strings.Contains(q, "router_dhcp_active_leases"):
			_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[
				{"metric":{"interface":"localnet-1"},"value":[1,"30"]}]}}`))
		case strings.Contains(q, "router_dhcp_pool_size"):
			_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[
				{"metric":{"interface":"localnet-1"},"value":[1,"100"]}]}}`))
		case strings.Contains(q, "router_process_running"):
			_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[{"metric":{},"value":[1,"2"]}]}}`))
		default:
			_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[{"metric":{},"value":[1,"0"]}]}}`))
		}
	}))
	defer srv.Close()

	h := NewObservabilityHandler(thanos.NewClient(srv.URL), allowAllMetrics{})
	req := httptest.NewRequest(http.MethodGet, "/api/v1/observability/summary", nil)
	w := httptest.NewRecorder()
	h.GetSummary(w, req)

	var got ObservabilitySummary
	_ = json.Unmarshal(w.Body.Bytes(), &got)

	if len(got.Conntrack) != 2 || got.Conntrack[0].Gateway != "gw-b" {
		t.Fatalf("want conntrack worst-first (gw-b at 0.9 first), got %+v", got.Conntrack)
	}
	if got.Conntrack[0].Pct < 0.89 || got.Conntrack[0].Pct > 0.91 {
		t.Fatalf("want gw-b pct ~0.9, got %v", got.Conntrack[0].Pct)
	}
	if len(got.DHCP) != 1 || got.DHCP[0].Network != "localnet-1" || got.DHCP[0].UtilizationPct < 0.29 {
		t.Fatalf("want dhcp localnet-1 util ~0.3, got %+v", got.DHCP)
	}
	if got.GatewaysReporting != 2 {
		t.Fatalf("want gatewaysReporting 2, got %d", got.GatewaysReporting)
	}
}

// TestObservabilitySummary_PartialFailureArraysNotNull verifies that when the
// conntrack/dhcp queries fail, those fields serialise as JSON [] (not null), so
// the frontend — which treats them as always-present arrays — never crashes.
func TestObservabilitySummary_PartialFailureArraysNotNull(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query().Get("query")
		if strings.Contains(q, "router_conntrack") || strings.Contains(q, "router_dhcp") {
			http.Error(w, "boom", http.StatusInternalServerError)
			return
		}
		_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[{"metric":{},"value":[1,"1"]}]}}`))
	}))
	defer srv.Close()

	h := NewObservabilityHandler(thanos.NewClient(srv.URL), allowAllMetrics{})
	req := httptest.NewRequest(http.MethodGet, "/api/v1/observability/summary", nil)
	w := httptest.NewRecorder()
	h.GetSummary(w, req)

	body := w.Body.String()
	if !strings.Contains(body, `"conntrack":[]`) {
		t.Fatalf("want conntrack serialised as [] on query failure, got: %s", body)
	}
	if !strings.Contains(body, `"dhcp":[]`) {
		t.Fatalf("want dhcp serialised as [] on query failure, got: %s", body)
	}
}
