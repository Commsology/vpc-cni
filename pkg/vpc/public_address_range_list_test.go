package vpc

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/IBM/go-sdk-core/v5/core"
	"github.com/IBM/vpc-go-sdk/vpcv1"
)

func TestListAllPublicAddressRanges_FollowsNextAndHasNoVPCFilter(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("vpc.id") != "" {
			t.Errorf("the account-wide list must not filter by VPC, got %q", q.Get("vpc.id"))
		}
		w.Header().Set("Content-Type", "application/json")
		if q.Get("start") == "p2" {
			_, _ = fmt.Fprint(w, `{"public_address_ranges":[{"id":"par-2","cidr":"10.0.0.16/28"}]}`)
			return
		}
		_, _ = fmt.Fprintf(w, `{"public_address_ranges":[{"id":"par-1","cidr":"10.0.0.0/28"}],"next":{"href":"%s/public_address_ranges?start=p2&limit=1"}}`, srv.URL)
	}))
	defer srv.Close()
	svc, err := vpcv1.NewVpcV1(&vpcv1.VpcV1Options{URL: srv.URL, Authenticator: &core.NoAuthAuthenticator{}})
	if err != nil {
		t.Fatal(err)
	}
	c := &vpcClient{service: svc, limiter: NewRateLimiter(2)}

	got, err := c.ListAllPublicAddressRanges(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].ID != "par-1" || got[1].ID != "par-2" {
		t.Errorf("want both pages in order, got %+v", got)
	}
}
