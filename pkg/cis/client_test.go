package cis

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
)

const crn = "crn:v1:bluemix:public:internet-svcs:global:a/acc:inst::"

func server(t *testing.T, h http.HandlerFunc) Client {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return New(Config{Endpoint: srv.URL, TokenSource: func(context.Context) (string, error) { return "t", nil }})
}

func TestListDNSRecords_FiltersByNameAndType(t *testing.T) {
	c := server(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.EscapedPath() != "/v1/"+url.PathEscape(crn)+"/zones/z1/dns_records" {
			t.Errorf("request %s %s", r.Method, r.URL.EscapedPath())
		}
		q := r.URL.Query()
		if q.Get("name") != "app.example.com" || q.Get("type") != "A" || r.Header.Get("Authorization") != "Bearer t" {
			t.Errorf("query %v, auth %q", q, r.Header.Get("Authorization"))
		}
		_, _ = io.WriteString(w, `{"success":true,"result":[{"id":"r1","name":"app.example.com","type":"A","content":"1.2.3.4","ttl":60}],"result_info":{"page":1,"total_pages":1}}`)
	})
	got, err := c.ListDNSRecords(context.Background(), crn, "z1", "app.example.com", "A")
	if err != nil || len(got) != 1 || got[0] != (Record{ID: "r1", Name: "app.example.com", Type: "A", Content: "1.2.3.4", TTL: 60}) {
		t.Fatalf("got %+v, %v", got, err)
	}
}

func TestListDNSRecords_FollowsPages(t *testing.T) {
	calls := 0
	c := server(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		n := 100 // CIS sends total_count, not total_pages: 101 records, 100 a page
		if r.URL.Query().Get("page") == "2" {
			n = 1
		}
		var recs []string
		for i := 0; i < n; i++ {
			recs = append(recs, `{"id":"r`+r.URL.Query().Get("page")+`","name":"a","type":"A","content":"x","ttl":60}`)
		}
		_, _ = io.WriteString(w, `{"success":true,"result":[`+strings.Join(recs, ",")+`],"result_info":{"page":1,"per_page":100,"count":`+strconv.Itoa(n)+`,"total_count":101}}`)
	})
	got, err := c.ListDNSRecords(context.Background(), crn, "z1", "a", "A")
	if err != nil || calls != 2 || len(got) != 101 || got[100].ID != "r2" {
		t.Fatalf("calls %d, records %d, %v", calls, len(got), err)
	}
}

func TestListAndUpdate_KeepProxied(t *testing.T) {
	var sent map[string]any
	c := server(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut {
			_ = json.NewDecoder(r.Body).Decode(&sent)
			_, _ = io.WriteString(w, `{"success":true,"result":{"id":"r1"}}`)
			return
		}
		_, _ = io.WriteString(w, `{"success":true,"result":[{"id":"r1","name":"a","type":"A","content":"x","ttl":1,"proxied":true}],"result_info":{"total_count":1}}`)
	})
	got, err := c.ListDNSRecords(context.Background(), crn, "z1", "a", "A")
	if err != nil || !got[0].Proxied {
		t.Fatalf("got %+v, %v", got, err)
	}
	if _, err := c.UpdateDNSRecord(context.Background(), crn, "z1", got[0]); err != nil || sent["proxied"] != true {
		t.Fatalf("update sent %v, %v", sent, err)
	}
}

func TestUpdateDNSRecord_SendsNameTypeContentTTL(t *testing.T) {
	c := server(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut || r.URL.EscapedPath() != "/v1/"+url.PathEscape(crn)+"/zones/z1/dns_records/r1" {
			t.Errorf("request %s %s", r.Method, r.URL.EscapedPath())
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if len(body) != 5 || body["proxied"] != false || body["name"] != "app.example.com" || body["type"] != "A" || body["content"] != "5.6.7.8" || body["ttl"] != float64(60) {
			t.Errorf("body %v", body)
		}
		_, _ = io.WriteString(w, `{"success":true,"result":{"id":"r1","name":"app.example.com","type":"A","content":"5.6.7.8","ttl":60}}`)
	})
	got, err := c.UpdateDNSRecord(context.Background(), crn, "z1", Record{ID: "r1", Name: "app.example.com", Type: "A", Content: "5.6.7.8", TTL: 60})
	if err != nil || got.Content != "5.6.7.8" {
		t.Fatalf("got %+v, %v", got, err)
	}
}

func TestAPIError_ReadsCISErrors(t *testing.T) {
	c := server(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"success":false,"errors":[{"code":1003,"message":"Invalid or missing zone id."}]}`)
	})
	_, err := c.ListDNSRecords(context.Background(), crn, "z1", "a", "A")
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != 400 || apiErr.Message != "Invalid or missing zone id." || IsTransient(err) {
		t.Fatalf("got %v", err)
	}
}

func TestIsTransient(t *testing.T) {
	for err, want := range map[error]bool{
		&APIError{StatusCode: 429}: true, &APIError{StatusCode: 503}: true, errors.New("dial tcp: refused"): true,
		&APIError{StatusCode: 400}: false, &APIError{StatusCode: 403}: false,
	} {
		if got := IsTransient(err); got != want {
			t.Errorf("IsTransient(%v) = %v, want %v", err, got, want)
		}
	}
}
