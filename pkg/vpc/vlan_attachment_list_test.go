package vpc

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/IBM/go-sdk-core/v5/core"
	"github.com/IBM/vpc-go-sdk/vpcv1"
)

func vpcServiceClient(t *testing.T, h http.HandlerFunc) *vpcClient {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	svc, err := vpcv1.NewVpcV1(&vpcv1.VpcV1Options{URL: srv.URL, Authenticator: &core.NoAuthAuthenticator{}})
	if err != nil {
		t.Fatal(err)
	}
	return &vpcClient{service: svc, limiter: NewRateLimiter(1)}
}

func TestListVLANAttachments_FollowsNextPage(t *testing.T) {
	var starts []string
	c := vpcServiceClient(t, func(w http.ResponseWriter, r *http.Request) {
		start := r.URL.Query().Get("start")
		starts = append(starts, start)
		page := map[string]any{
			"first": map[string]string{"href": "http://x/bare_metal_servers/bm-1/network_attachments?limit=1"},
			"limit": 1, "total_count": 2,
		}
		if start == "" {
			page["network_attachments"] = []map[string]any{{"id": "vla-1", "name": "n1", "interface_type": "vlan", "vlan": 100}}
			page["next"] = map[string]string{"href": "http://x/bare_metal_servers/bm-1/network_attachments?limit=1&start=tok2"}
		} else {
			page["network_attachments"] = []map[string]any{{"id": "vla-2", "name": "n2", "interface_type": "vlan", "vlan": 200}}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(page)
	})

	atts, err := c.ListVLANAttachments(context.Background(), "bm-1")
	if err != nil {
		t.Fatalf("ListVLANAttachments() error = %v", err)
	}
	if len(atts) != 2 || atts[0].ID != "vla-1" || atts[1].ID != "vla-2" {
		t.Errorf("attachments = %+v, want vla-1 then vla-2", atts)
	}
	if len(starts) != 2 || starts[1] != "tok2" {
		t.Errorf("start params = %q, want [\"\" \"tok2\"]", starts)
	}
}
