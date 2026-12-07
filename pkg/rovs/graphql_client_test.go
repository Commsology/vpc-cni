package rovs

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func staticToken(tok string) func(context.Context) (string, error) {
	return func(context.Context) (string, error) { return tok, nil }
}

func TestGraphQL_AttachVNI_SendsFloatingMutation(t *testing.T) {
	var gotBody map[string]any
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &gotBody)
		_, _ = io.WriteString(w, `{"data":{"addVirtualNetworkInterfaceToBareMetalNode":{"networkAttachment":{"attachedTo":{"id":"worker-1"},"virtualNetworkInterface":{"externalID":"vni-1","name":"vm-a"},"vlanID":250}}}}`)
	}))
	defer srv.Close()

	c, err := NewClient(ROVSClientConfig{ClusterID: "c-1", Endpoint: srv.URL, TokenSource: staticToken("tok-123")})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	att, err := c.AttachVNI(context.Background(), AttachOptions{ClusterID: "c-1", VNIID: "vni-1", VLANID: 250})
	if err != nil {
		t.Fatalf("AttachVNI: %v", err)
	}
	if att.VNIID != "vni-1" || att.VLANID != 250 || att.WorkerID != "worker-1" {
		t.Errorf("unexpected attachment: %+v", att)
	}
	if gotAuth != "Bearer tok-123" {
		t.Errorf("auth header = %q, want Bearer tok-123", gotAuth)
	}
	q, _ := gotBody["query"].(string)
	if !strings.Contains(q, "addVirtualNetworkInterfaceToBareMetalNode") {
		t.Errorf("query missing attach mutation: %s", q)
	}
	vars := gotBody["variables"].(map[string]any)["input"].(map[string]any)
	if vars["cluster"] != "c-1" || vars["virtualNetworkInterfaceID"] != "vni-1" {
		t.Errorf("bad variables: %+v", vars)
	}
	if _, hasWorker := vars["worker"]; hasWorker {
		t.Errorf("floating attach must not send worker: %+v", vars)
	}
}

func TestGraphQL_ListAttachments_ParsesEdges(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"data":{"node":{"networkAttachments":{"edges":[{"node":{"attachedTo":{"id":"worker-1"},"canFloat":true,"vlanID":250,"virtualNetworkInterface":{"externalID":"vni-1","name":"vm-a","macAddress":"02:00:00:00:00:01","primaryIPAddress":"10.0.0.5","autoDelete":false}}}],"pageInfo":{"hasNextPage":false,"endCursor":null}}}}}`)
	}))
	defer srv.Close()

	c, _ := NewClient(ROVSClientConfig{ClusterID: "c-1", Endpoint: srv.URL, TokenSource: staticToken("t")})
	atts, err := c.ListAttachments(context.Background(), "c-1")
	if err != nil {
		t.Fatalf("ListAttachments: %v", err)
	}
	if len(atts) != 1 || atts[0].MACAddress != "02:00:00:00:00:01" || atts[0].PrimaryIPv4 != "10.0.0.5" || !atts[0].CanFloat {
		t.Errorf("unexpected: %+v", atts)
	}
}

func TestGraphQL_DetachVNI_SendsMutation(t *testing.T) {
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &gotBody)
		_, _ = io.WriteString(w, `{"data":{"removeVirtualNetworkInterfaceFromNode":{"cluster":{"id":"c-1"},"node":{"id":"worker-1"},"virtualNetworkInterface":{"externalID":"vni-1","name":"vm-a"}}}}`)
	}))
	defer srv.Close()

	c, _ := NewClient(ROVSClientConfig{ClusterID: "c-1", Endpoint: srv.URL, TokenSource: staticToken("t")})
	if err := c.DetachVNI(context.Background(), DetachOptions{ClusterID: "c-1", VNIID: "vni-1"}); err != nil {
		t.Fatalf("DetachVNI: %v", err)
	}
	q := gotBody["query"].(string)
	if !strings.Contains(q, "removeVirtualNetworkInterfaceFromNode") {
		t.Errorf("query missing detach mutation: %s", q)
	}
}

func TestGraphQL_ReturnsErrorOnGraphQLErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"errors":[{"message":"vlan in use"}]}`)
	}))
	defer srv.Close()

	c, _ := NewClient(ROVSClientConfig{ClusterID: "c-1", Endpoint: srv.URL, TokenSource: staticToken("t")})
	_, err := c.AttachVNI(context.Background(), AttachOptions{ClusterID: "c-1", VNIID: "vni-1", VLANID: 250})
	if err == nil || !strings.Contains(err.Error(), "vlan in use") {
		t.Errorf("want GraphQL error surfaced, got %v", err)
	}
}

func TestGraphQL_AttachVNI_PinnedSendsNode(t *testing.T) {
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &gotBody)
		_, _ = io.WriteString(w, `{"data":{"addVirtualNetworkInterfaceToBareMetalNode":{"networkAttachment":{"attachedTo":{"id":"worker-7"},"virtualNetworkInterface":{"externalID":"vni-2","name":"vm-b"},"vlanID":300}}}}`)
	}))
	defer srv.Close()

	c, err := NewClient(ROVSClientConfig{ClusterID: "", Endpoint: srv.URL, TokenSource: staticToken("tok-pinned")})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	att, err := c.AttachVNI(context.Background(), AttachOptions{WorkerID: "worker-7", VNIID: "vni-2", VLANID: 300})
	if err != nil {
		t.Fatalf("AttachVNI: %v", err)
	}
	if att.VNIID != "vni-2" || att.WorkerID != "worker-7" || att.VLANID != 300 {
		t.Errorf("unexpected attachment: %+v", att)
	}
	vars := gotBody["variables"].(map[string]any)["input"].(map[string]any)
	// The containers API names this field "node", verified live: sending
	// "worker" returns "either cluster or node must be provided".
	if vars["node"] != "worker-7" {
		t.Errorf("expected node=worker-7, got %+v", vars)
	}
	if _, hasCluster := vars["cluster"]; hasCluster {
		t.Errorf("pinned attach must not send cluster key: %+v", vars)
	}
}

func TestGraphQL_Do_SurfacesHTTPStatus(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, "Unauthorized")
	}))
	defer srv.Close()

	c, _ := NewClient(ROVSClientConfig{ClusterID: "c-1", Endpoint: srv.URL, TokenSource: staticToken("bad-token")})
	_, err := c.AttachVNI(context.Background(), AttachOptions{ClusterID: "c-1", VNIID: "vni-1", VLANID: 250})
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if !strings.Contains(err.Error(), "401") {
		t.Errorf("error should contain HTTP status 401, got: %v", err)
	}
	if strings.Contains(err.Error(), "decode") {
		t.Errorf("error should not mention decode for HTTP error, got: %v", err)
	}
}

func TestGraphQL_IsAvailable_FalseOnNullNode(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"data":{"node":null}}`)
	}))
	defer srv.Close()

	c, _ := NewClient(ROVSClientConfig{ClusterID: "unknown-cluster", Endpoint: srv.URL, TokenSource: staticToken("t")})
	if c.IsAvailable(context.Background()) {
		t.Error("IsAvailable should return false when node is null")
	}
}

func TestGraphQL_IsAvailable_TrueOnNode(t *testing.T) {
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &gotBody)
		_, _ = io.WriteString(w, `{"data":{"node":{"__typename":"KubernetesCluster"}}}`)
	}))
	defer srv.Close()

	c, _ := NewClient(ROVSClientConfig{ClusterID: "c-1", Endpoint: srv.URL, TokenSource: staticToken("t")})
	if !c.IsAvailable(context.Background()) {
		t.Error("IsAvailable should return true when node is non-null")
	}
	q, _ := gotBody["query"].(string)
	if strings.Contains(q, "networkAttachments") {
		t.Errorf("IsAvailable probe must not query networkAttachments, got: %s", q)
	}
}

func TestGraphQL_ListAttachments_Paginates(t *testing.T) {
	callCount := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		callCount++
		var body map[string]any
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		vars := body["variables"].(map[string]any)
		after := vars["after"]
		if after == nil {
			// First page: return one edge and signal more pages.
			_, _ = io.WriteString(w, `{"data":{"node":{"networkAttachments":{"pageInfo":{"hasNextPage":true,"endCursor":"cursor-1"},"edges":[{"node":{"attachedTo":{"id":"worker-1"},"canFloat":true,"vlanID":100,"virtualNetworkInterface":{"externalID":"vni-1","name":"vm-a","macAddress":"02:00:00:00:00:01","primaryIPAddress":"10.0.0.1","autoDelete":false}}}]}}}}`)
		} else {
			// Second page: return one edge and no more pages.
			_, _ = io.WriteString(w, `{"data":{"node":{"networkAttachments":{"pageInfo":{"hasNextPage":false,"endCursor":null},"edges":[{"node":{"attachedTo":{"id":"worker-2"},"canFloat":false,"vlanID":200,"virtualNetworkInterface":{"externalID":"vni-2","name":"vm-b","macAddress":"02:00:00:00:00:02","primaryIPAddress":"10.0.0.2","autoDelete":true}}}]}}}}`)
		}
	}))
	defer srv.Close()

	c, _ := NewClient(ROVSClientConfig{ClusterID: "c-1", Endpoint: srv.URL, TokenSource: staticToken("t")})
	atts, err := c.ListAttachments(context.Background(), "c-1")
	if err != nil {
		t.Fatalf("ListAttachments: %v", err)
	}
	if callCount != 2 {
		t.Errorf("expected 2 HTTP requests (one per page), got %d", callCount)
	}
	if len(atts) != 2 {
		t.Fatalf("expected 2 attachments across pages, got %d", len(atts))
	}
	if atts[0].VNIID != "vni-1" || atts[0].VLANID != 100 {
		t.Errorf("page 1 attachment wrong: %+v", atts[0])
	}
	if atts[1].VNIID != "vni-2" || atts[1].VLANID != 200 {
		t.Errorf("page 2 attachment wrong: %+v", atts[1])
	}
}

// The containers API refuses a query that counts more than 1000 nodes. The list
// query names two connections, so a page of 100 counted 2000 and every list
// failed live. A page of 25 stays far under the limit.
func TestGraphQL_ListAttachments_PageSizeStaysUnderNodeLimit(t *testing.T) {
	var first float64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		first, _ = body["variables"].(map[string]any)["first"].(float64)
		_, _ = io.WriteString(w, `{"data":{"node":{"networkAttachments":{"pageInfo":{"hasNextPage":false,"endCursor":null},"edges":[]}}}}`)
	}))
	defer srv.Close()

	c, _ := NewClient(ROVSClientConfig{ClusterID: "c-1", Endpoint: srv.URL, TokenSource: staticToken("t")})
	if _, err := c.ListAttachments(context.Background(), "c-1"); err != nil {
		t.Fatalf("ListAttachments: %v", err)
	}
	if first < 1 || first > 25 {
		t.Errorf("page size must be 1..25 to stay under the 1000-node query limit, got %v", first)
	}
}

// A worker-pinned attach must send the node under the key the containers API
// expects. Sending "worker" is rejected live with "Invalid request: either
// cluster or node must be provided", which reads as a missing argument rather
// than a wrong field name.
func TestGraphQL_AttachVNI_PinnedUsesNodeField(t *testing.T) {
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &gotBody)
		_, _ = io.WriteString(w, `{"data":{"addVirtualNetworkInterfaceToBareMetalNode":{"networkAttachment":{"attachedTo":{"id":"worker-9"},"virtualNetworkInterface":{"externalID":"vni-1","name":"gw"},"vlanID":311}}}}`)
	}))
	defer srv.Close()

	c, err := NewClient(ROVSClientConfig{ClusterID: "c-1", Endpoint: srv.URL, TokenSource: staticToken("tok-123")})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	if _, err := c.AttachVNI(context.Background(), AttachOptions{
		WorkerID: "worker-9", VNIID: "vni-1", VLANID: 311,
	}); err != nil {
		t.Fatalf("AttachVNI: %v", err)
	}

	vars := gotBody["variables"].(map[string]any)["input"].(map[string]any)
	if vars["node"] != "worker-9" {
		t.Errorf("input.node = %v, want worker-9 (the API rejects the request without it)", vars["node"])
	}
	if _, hasCluster := vars["cluster"]; hasCluster {
		t.Errorf("pinned attach must not send cluster: %+v", vars)
	}
}

func TestGraphQLClient_HasTimeout(t *testing.T) {
	c, err := NewClient(ROVSClientConfig{ClusterID: "c-1", TokenSource: staticToken("tok")})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	h := c.(*graphQLClient).http
	if h == http.DefaultClient {
		t.Error("client uses http.DefaultClient, which has no timeout")
	}
	if h.Timeout != 60*time.Second {
		t.Errorf("HTTP client timeout = %v, want 60s", h.Timeout)
	}
}
