package vpc

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/IBM/go-sdk-core/v5/core"
	"github.com/IBM/platform-services-go-sdk/globaltaggingv1"
)

func taggingClient(t *testing.T, h http.HandlerFunc) *vpcClient {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	g, err := globaltaggingv1.NewGlobalTaggingV1(&globaltaggingv1.GlobalTaggingV1Options{
		URL:           srv.URL,
		Authenticator: &core.NoAuthAuthenticator{},
	})
	if err != nil {
		t.Fatal(err)
	}
	return &vpcClient{tagger: g}
}

func writeTags(w http.ResponseWriter, names ...string) {
	items := []map[string]string{}
	for _, n := range names {
		items = append(items, map[string]string{"name": n})
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"items": items})
}

func TestListAttachedTags_PassesAttachedToAndUserType(t *testing.T) {
	c := taggingClient(t, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("attached_to") != "crn:v1:x" || q.Get("tag_type") != "user" {
			t.Errorf("query = %v", q)
		}
		writeTags(w, "a:b")
	})
	got, err := c.ListAttachedTags(context.Background(), "crn:v1:x")
	if err != nil || len(got) != 1 || got[0] != "a:b" {
		t.Fatalf("got %v, %v", got, err)
	}
}

func TestListAttachedTags_Paginates(t *testing.T) {
	calls := 0
	c := taggingClient(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.URL.Query().Get("offset") == "1000" {
			writeTags(w, "last")
			return
		}
		names := make([]string, 1000)
		for i := range names {
			names[i] = "t"
		}
		writeTags(w, names...)
	})
	got, err := c.ListAttachedTags(context.Background(), "crn:v1:x")
	if err != nil || len(got) != 1001 || calls != 2 {
		t.Fatalf("len=%d calls=%d err=%v", len(got), calls, err)
	}
}

func TestListAttachedTags_NoTaggerIsError(t *testing.T) {
	_, err := (&vpcClient{}).ListAttachedTags(context.Background(), "crn")
	if err == nil || !strings.Contains(err.Error(), "tagging is not configured") {
		t.Fatalf("err = %v", err)
	}
}

func TestAttachTags_NoTaggerIsError(t *testing.T) {
	err := (&vpcClient{}).AttachTags(context.Background(), "crn", []string{"a:b"})
	if err == nil || !strings.Contains(err.Error(), "tagging is not configured") {
		t.Fatalf("err = %v", err)
	}
}

func TestAttachTags_ReturnsError(t *testing.T) {
	c := taggingClient(t, func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"errors":[{"message":"forbidden"}]}`, http.StatusForbidden)
	})
	if err := c.AttachTags(context.Background(), "crn:v1:x", []string{"a:b"}); err == nil {
		t.Fatal("want error on 403")
	}
}

func TestListAttachedTags_EmptyCRNIsError(t *testing.T) {
	c := taggingClient(t, func(w http.ResponseWriter, r *http.Request) {
		t.Error("no request may be sent without a CRN")
	})
	if _, err := c.ListAttachedTags(context.Background(), ""); err == nil {
		t.Fatal("want error")
	}
}

func TestAttachTags_EmptyCRNIsError(t *testing.T) {
	c := taggingClient(t, func(w http.ResponseWriter, r *http.Request) {
		t.Error("no request may be sent without a CRN")
	})
	if err := c.AttachTags(context.Background(), "", []string{"a:b"}); err == nil {
		t.Fatal("want error")
	}
}

func TestTagResource_EmptyCRNSkipsSilently(t *testing.T) {
	c := taggingClient(t, func(w http.ResponseWriter, r *http.Request) {
		t.Error("no request may be sent without a CRN")
	})
	c.tagResource(context.Background(), "", []string{"a:b"})
}

func detachServer(t *testing.T, attached []string, detached *[][]string) http.HandlerFunc {
	t.Helper()
	return func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet:
			writeTags(w, attached...)
		case strings.HasSuffix(r.URL.Path, "/tags/detach"):
			var body struct {
				TagNames []string `json:"tag_names"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			*detached = append(*detached, body.TagNames)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"results":[]}`))
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
	}
}

func TestDetachTenantTag_RemovesOnlyThatTenantsTag(t *testing.T) {
	var detached [][]string
	c := taggingClient(t, detachServer(t, []string{"rovs-operator:true", "rovs-cluster:abc", "rovs-tenant:a", "team:blue"}, &detached))
	if err := c.DetachTenantTag(context.Background(), "crn:v1:x", "a"); err != nil {
		t.Fatal(err)
	}
	if len(detached) != 1 || len(detached[0]) != 1 || detached[0][0] != "rovs-tenant:a" {
		t.Fatalf("detached %v, want only rovs-tenant:a", detached)
	}
}

func TestDetachTenantTag_AbsentTagSendsNothing(t *testing.T) {
	var detached [][]string
	c := taggingClient(t, detachServer(t, []string{"rovs-tenant:b", "team:blue"}, &detached))
	if err := c.DetachTenantTag(context.Background(), "crn:v1:x", "a"); err != nil {
		t.Fatal(err)
	}
	if len(detached) != 0 {
		t.Fatalf("detached %v, want no call", detached)
	}
}

func TestDetachTenantTag_NoTaggerIsError(t *testing.T) {
	err := (&vpcClient{}).DetachTenantTag(context.Background(), "crn", "a")
	if err == nil || !strings.Contains(err.Error(), "tagging is not configured") {
		t.Fatalf("err = %v", err)
	}
}

func TestDetachTenantTag_EmptyCRNIsError(t *testing.T) {
	c := taggingClient(t, func(w http.ResponseWriter, r *http.Request) {
		t.Error("no request may be sent without a CRN")
	})
	if err := c.DetachTenantTag(context.Background(), "", "a"); err == nil {
		t.Fatal("want error")
	}
}

func TestDetachTenantTag_ReturnsError(t *testing.T) {
	c := taggingClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			writeTags(w, "rovs-tenant:a")
			return
		}
		http.Error(w, `{"errors":[{"message":"forbidden"}]}`, http.StatusForbidden)
	})
	if err := c.DetachTenantTag(context.Background(), "crn:v1:x", "a"); err == nil {
		t.Fatal("want error on 403")
	}
}
