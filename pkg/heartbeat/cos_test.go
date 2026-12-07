package heartbeat

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func tokenOK(context.Context) (string, error) { return "tok", nil }

func TestCOS_PutAndGetUseTheBucketAndTheToken(t *testing.T) {
	var gotPath, gotAuth, gotMethod string
	var body []byte
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotAuth, gotMethod = r.URL.Path, r.Header.Get("Authorization"), r.Method
		if r.Method == http.MethodPut {
			body, _ = io.ReadAll(r.Body)
			return
		}
		_, _ = w.Write(body)
	}))
	defer srv.Close()
	s, err := NewCOS(COSConfig{Endpoint: srv.URL, Bucket: "hb", TokenSource: tokenOK, HTTPClient: srv.Client()})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Put(context.Background(), "heartbeat/prod.json", []byte("data")); err != nil {
		t.Fatal(err)
	}
	if gotMethod != http.MethodPut || gotPath != "/hb/heartbeat/prod.json" || gotAuth != "Bearer tok" {
		t.Errorf("put: %s %s auth %q", gotMethod, gotPath, gotAuth)
	}
	got, err := s.Get(context.Background(), "heartbeat/prod.json")
	if err != nil || string(got) != "data" {
		t.Fatalf("get: %q %v", got, err)
	}
}

func TestCOS_MissingObjectIsNotFound(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(404) }))
	defer srv.Close()
	s, _ := NewCOS(COSConfig{Endpoint: srv.URL, Bucket: "hb", TokenSource: tokenOK, HTTPClient: srv.Client()})
	if _, err := s.Get(context.Background(), "k"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
}

func TestCOS_ErrorStatusIsAnError(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(403) }))
	defer srv.Close()
	s, _ := NewCOS(COSConfig{Endpoint: srv.URL, Bucket: "hb", TokenSource: tokenOK, HTTPClient: srv.Client()})
	if err := s.Put(context.Background(), "k", []byte("x")); err == nil || !strings.Contains(err.Error(), "403") {
		t.Fatalf("err = %v, want one naming 403", err)
	}
}

func TestCOS_AnAnswerLargerThanTheCapIsRefused(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(make([]byte, maxObject+1))
	}))
	defer srv.Close()
	s, _ := NewCOS(COSConfig{Endpoint: srv.URL, Bucket: "hb", TokenSource: tokenOK, HTTPClient: srv.Client()})
	if _, err := s.Get(context.Background(), "k"); err == nil {
		t.Fatal("an oversize object was read")
	}
}

func TestNewCOS_RefusesWhatIsNotSafe(t *testing.T) {
	for _, c := range []COSConfig{
		{Endpoint: "http://s3.example.com", Bucket: "hb", TokenSource: tokenOK},
		{Endpoint: "https://s3.example.com", Bucket: "", TokenSource: tokenOK},
		{Endpoint: "https://s3.example.com", Bucket: "a/b", TokenSource: tokenOK},
		{Endpoint: "https://s3.example.com", Bucket: "hb"},
		{Endpoint: "", Bucket: "hb", TokenSource: tokenOK},
	} {
		if _, err := NewCOS(c); err == nil {
			t.Errorf("config %+v accepted", c)
		}
	}
}
