package dnssvcs

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func newTest(t *testing.T, h http.HandlerFunc) Client {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return New(Config{Endpoint: srv.URL, TokenSource: func(context.Context) (string, error) { return "tok", nil }})
}

const base = "/v1/instances/inst1/dnszones/zone1/resource_records"

func TestListRecords_PagesAndFilters(t *testing.T) {
	var offsets []string
	c := newTest(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != base {
			t.Errorf("request %s %s", r.Method, r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer tok" {
			t.Errorf("no bearer token")
		}
		q := r.URL.Query()
		if q.Get("type") != "A" {
			t.Errorf("type = %q", q.Get("type"))
		}
		offsets = append(offsets, q.Get("offset"))
		recs := []map[string]any{{"id": "A:1", "name": "a.z", "type": "A", "ttl": 60, "rdata": map[string]any{"ip": "10.0.0.1"}}}
		total := 2
		if q.Get("offset") != "0" {
			recs = []map[string]any{{"id": "A:2", "name": "b.z", "type": "A", "ttl": 60, "rdata": map[string]any{"ip": "10.0.0.2"}}}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"resource_records": recs, "total_count": total, "limit": 1, "offset": 0})
	})
	c.(*client).pageSize = 1
	got, err := c.ListRecords(context.Background(), "inst1", "zone1", "A")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Content != "10.0.0.1" || got[1].ID != "A:2" || len(offsets) != 2 {
		t.Errorf("got %+v offsets %v", got, offsets)
	}
}

func TestListRecords_TXTContent(t *testing.T) {
	c := newTest(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"resource_records":[{"id":"TXT:1","name":"_o.h.z","type":"TXT","ttl":60,"rdata":{"text":"owner-x"}}],"total_count":1}`)
	})
	got, err := c.ListRecords(context.Background(), "inst1", "zone1", "TXT")
	if err != nil || len(got) != 1 || got[0].Content != "owner-x" {
		t.Fatalf("got %+v err %v", got, err)
	}
}

func TestCreateRecord_BodyShape(t *testing.T) {
	var body map[string]any
	c := newTest(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != base {
			t.Errorf("request %s %s", r.Method, r.URL.Path)
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		_, _ = io.WriteString(w, `{"id":"A:9","name":"vm1.z","type":"A","ttl":60,"rdata":{"ip":"10.0.0.9"}}`)
	})
	rec, err := c.CreateRecord(context.Background(), "inst1", "zone1", Record{Name: "vm1", Type: "A", Content: "10.0.0.9", TTL: 60})
	if err != nil || rec.ID != "A:9" {
		t.Fatalf("rec %+v err %v", rec, err)
	}
	rdata := body["rdata"].(map[string]any)
	if body["name"] != "vm1" || body["type"] != "A" || body["ttl"].(float64) != 60 || rdata["ip"] != "10.0.0.9" {
		t.Errorf("body %v", body)
	}
}

func TestCreateRecord_TXTUsesTextField(t *testing.T) {
	var body map[string]any
	c := newTest(t, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&body)
		_, _ = io.WriteString(w, `{"id":"TXT:1","name":"_o.vm1.z","type":"TXT","ttl":60,"rdata":{"text":"x"}}`)
	})
	if _, err := c.CreateRecord(context.Background(), "inst1", "zone1", Record{Name: "_o.vm1", Type: "TXT", Content: "x", TTL: 60}); err != nil {
		t.Fatal(err)
	}
	if body["rdata"].(map[string]any)["text"] != "x" {
		t.Errorf("body %v", body)
	}
}

func TestUpdateRecord_Put(t *testing.T) {
	c := newTest(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut || r.URL.Path != base+"/A:9" {
			t.Errorf("request %s %s", r.Method, r.URL.Path)
		}
		_, _ = io.WriteString(w, `{"id":"A:9","name":"vm1.z","type":"A","ttl":60,"rdata":{"ip":"10.0.0.10"}}`)
	})
	rec, err := c.UpdateRecord(context.Background(), "inst1", "zone1", Record{ID: "A:9", Name: "vm1", Type: "A", Content: "10.0.0.10", TTL: 60})
	if err != nil || rec.Content != "10.0.0.10" {
		t.Fatalf("rec %+v err %v", rec, err)
	}
}

func TestDeleteRecord_NotFoundIsSuccess(t *testing.T) {
	c := newTest(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodDelete || r.URL.Path != base+"/A:9" {
			t.Errorf("request %s %s", r.Method, r.URL.Path)
		}
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"errors":[{"code":"not_found","message":"gone"}]}`)
	})
	if err := c.DeleteRecord(context.Background(), "inst1", "zone1", "A:9"); err != nil {
		t.Errorf("a record already gone is a success: %v", err)
	}
}

func TestAPIError_AndTransient(t *testing.T) {
	c := newTest(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `{"errors":[{"code":"forbidden","message":"no access"}]}`)
	})
	_, err := c.ListRecords(context.Background(), "inst1", "zone1", "A")
	if err == nil || err.Error() != "DNS Services API 403: no access" || IsTransient(err) {
		t.Errorf("err = %v transient %v", err, IsTransient(err))
	}
	if !IsTransient(&APIError{StatusCode: 429}) || !IsTransient(&APIError{StatusCode: 503}) {
		t.Errorf("429 and 5xx are transient")
	}
}
