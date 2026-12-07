package thanos

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestQueryInstant(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/query" {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		query := r.URL.Query().Get("query")
		if query == "" {
			t.Error("expected query parameter")
		}

		resp := QueryResult{
			Status: "success",
			Data: ResultData{
				ResultType: "vector",
				Result: []DataSeries{
					{
						Metric: map[string]string{"interface": "uplink"},
						Value:  []interface{}{1709332800.0, "12345"},
					},
				},
			},
		}
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer server.Close()

	client := NewClient(server.URL)
	result, err := client.QueryInstant(context.Background(), "router_interface_rx_bytes_total")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if result.Status != "success" {
		t.Errorf("status = %q, want 'success'", result.Status)
	}
	if len(result.Data.Result) != 1 {
		t.Fatalf("expected 1 result, got %d", len(result.Data.Result))
	}
	if result.Data.Result[0].Metric["interface"] != "uplink" {
		t.Errorf("metric interface = %q, want 'uplink'", result.Data.Result[0].Metric["interface"])
	}
}

func TestQueryRange(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/query_range" {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		if r.URL.Query().Get("start") == "" {
			t.Error("expected start parameter")
		}
		if r.URL.Query().Get("end") == "" {
			t.Error("expected end parameter")
		}
		if r.URL.Query().Get("step") == "" {
			t.Error("expected step parameter")
		}

		resp := QueryResult{
			Status: "success",
			Data: ResultData{
				ResultType: "matrix",
				Result: []DataSeries{
					{
						Metric: map[string]string{"interface": "net0"},
						Values: [][]interface{}{
							{1709332800.0, "100"},
							{1709332860.0, "200"},
						},
					},
				},
			},
		}
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer server.Close()

	client := NewClient(server.URL)
	result, err := client.QueryRange(context.Background(),
		"rate(router_interface_rx_bytes_total[1m])", "1709332800", "1709336400", "60s")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if result.Data.ResultType != "matrix" {
		t.Errorf("resultType = %q, want 'matrix'", result.Data.ResultType)
	}
	if len(result.Data.Result[0].Values) != 2 {
		t.Errorf("expected 2 values, got %d", len(result.Data.Result[0].Values))
	}
}

func TestQueryInstant_ServerError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte("internal error"))
	}))
	defer server.Close()

	client := NewClient(server.URL)
	_, err := client.QueryInstant(context.Background(), "up")
	if err == nil {
		t.Error("expected error for 500 response")
	}
}

func TestThanosClient_VerifiesTLS(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[]}}`))
	}))
	defer srv.Close()

	caFile := filepath.Join(t.TempDir(), "ca.crt")
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	if err := os.WriteFile(caFile, pemBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	withCA, err := NewClientWithCA(srv.URL, caFile)
	if err != nil {
		t.Fatal(err)
	}
	cfg := withCA.httpClient.Transport.(*http.Transport).TLSClientConfig
	if cfg.InsecureSkipVerify || cfg.RootCAs == nil {
		t.Fatalf("want verification with loaded roots, got %+v", cfg)
	}
	if _, err := withCA.QueryInstant(context.Background(), "up"); err != nil {
		t.Fatalf("server signed by the given CA must be trusted: %v", err)
	}

	if _, err := NewClient(srv.URL).QueryInstant(context.Background(), "up"); err == nil {
		t.Fatal("a server whose CA is not trusted must be rejected")
	}
	if _, err := NewClientWithCA(srv.URL, filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Fatal("a missing CA file must be an error")
	}
}

func TestQueryInstant_RefusesOversizedResponse(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		chunk := make([]byte, 1<<20)
		for i := 0; i < maxResponseBytes/len(chunk)+2; i++ {
			if _, err := w.Write(chunk); err != nil {
				return
			}
		}
	}))
	defer server.Close()

	if _, err := NewClient(server.URL).QueryInstant(context.Background(), "up"); err == nil {
		t.Error("expected an error for a response over the size limit")
	}
}
