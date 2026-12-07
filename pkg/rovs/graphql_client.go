package rovs

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const (
	defaultGraphQLEndpoint = "https://containers.cloud.ibm.com/graphql"
	defaultHTTPTimeout     = 60 * time.Second

	// maxAttempts is how many times one request is sent when the API answers
	// 429 (too many requests). Only 429 is retried: it means nothing was done.
	maxAttempts = 4
	// maxRetryWait caps one wait, whatever Retry-After says.
	maxRetryWait = 30 * time.Second
	// maxListPages caps a list at this many pages of listPageSize (5000 in all).
	// A longer list fails; it is never cut short.
	maxListPages = 200
	listPageSize = 25
)

var (
	errTooManyPages = fmt.Errorf("list is longer than %d pages", maxListPages)
	errCursorStuck  = fmt.Errorf("list cursor did not move")
)

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// retryWait is how long to wait after the attempt-th refusal (1-based): the
// server's Retry-After seconds when it gives them, else 1s, 2s, 4s; never more
// than maxRetryWait.
func retryWait(attempt int, retryAfter string) time.Duration {
	d := time.Duration(1<<uint(attempt-1)) * time.Second
	if secs, err := strconv.Atoi(strings.TrimSpace(retryAfter)); err == nil && secs > 0 {
		d = time.Duration(secs) * time.Second
	}
	if d > maxRetryWait {
		d = maxRetryWait
	}
	return d
}

type graphQLClient struct {
	clusterID   string
	endpoint    string
	tokenSource func(ctx context.Context) (string, error)
	http        *http.Client
	sleep       func(ctx context.Context, d time.Duration) error // waits between retries
}

// NewClient builds a ROVSClient backed by the containers GraphQL API.
// Falls back to a stub if no TokenSource is configured.
func NewClient(cfg ROVSClientConfig) (ROVSClient, error) {
	if cfg.TokenSource == nil {
		return NewStubClient(cfg.ClusterID), nil
	}
	endpoint := cfg.Endpoint
	if endpoint == "" {
		endpoint = defaultGraphQLEndpoint
	}
	httpClient := cfg.HTTPClient
	if httpClient == nil {
		httpClient = &http.Client{Timeout: defaultHTTPTimeout}
	}
	return &graphQLClient{
		clusterID:   cfg.ClusterID,
		endpoint:    endpoint,
		tokenSource: cfg.TokenSource,
		http:        httpClient,
		sleep:       sleepCtx,
	}, nil
}

type graphQLRequest struct {
	Query     string                 `json:"query"`
	Variables map[string]interface{} `json:"variables"`
}

// do executes a GraphQL request and unmarshals `data` into out.
func (c *graphQLClient) do(ctx context.Context, query string, variables map[string]interface{}, out interface{}) error {
	token, err := c.tokenSource(ctx)
	if err != nil {
		return fmt.Errorf("obtain IAM token: %w", err)
	}
	payload, err := json.Marshal(graphQLRequest{Query: query, Variables: variables})
	if err != nil {
		return fmt.Errorf("marshal graphql request: %w", err)
	}
	var resp *http.Response
	for attempt := 1; ; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(payload))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+token)

		resp, err = c.http.Do(req)
		if err != nil {
			return fmt.Errorf("graphql POST: %w", err)
		}
		if resp.StatusCode != http.StatusTooManyRequests || attempt == maxAttempts {
			break
		}
		wait := retryWait(attempt, resp.Header.Get("Retry-After"))
		_ = resp.Body.Close()
		if err := c.sleep(ctx, wait); err != nil {
			return err
		}
	}
	defer func() { _ = resp.Body.Close() }()

	// Check HTTP status before attempting to decode — a 4xx/5xx body is often
	// not a GraphQL envelope (e.g. plain-text "Unauthorized").
	if resp.StatusCode >= 400 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		snippet := strings.TrimSpace(string(raw))
		return fmt.Errorf("graphql HTTP %d: %s", resp.StatusCode, snippet)
	}

	var envelope struct {
		Data   json.RawMessage `json:"data"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&envelope); err != nil {
		return fmt.Errorf("decode graphql response: %w", err)
	}
	if len(envelope.Errors) > 0 {
		msgs := make([]string, 0, len(envelope.Errors))
		for _, e := range envelope.Errors {
			msgs = append(msgs, e.Message)
		}
		return fmt.Errorf("graphql error: %s", strings.Join(msgs, "; "))
	}
	if out != nil {
		if err := json.Unmarshal(envelope.Data, out); err != nil {
			return fmt.Errorf("unmarshal graphql data: %w", err)
		}
	}
	return nil
}

const attachMutation = `
mutation($input: AddVirtualNetworkInterfaceToBareMetalNodeInput!) {
	addVirtualNetworkInterfaceToBareMetalNode(input: $input) {
		networkAttachment {
			attachedTo { id }
			virtualNetworkInterface { externalID name }
			... on BareMetalNetworkAttachmentByVLAN { vlanID }
		}
	}
}`

func (c *graphQLClient) AttachVNI(ctx context.Context, opts AttachOptions) (*NetworkAttachment, error) {
	input := map[string]interface{}{
		"virtualNetworkInterfaceID": opts.VNIID,
		"vlanID":                    opts.VLANID,
	}
	if opts.ClusterID != "" {
		input["cluster"] = opts.ClusterID
	} else {
		// The containers API names the pinned target "node"; sending "worker"
		// is rejected with "either cluster or node must be provided".
		input["node"] = opts.WorkerID
	}
	if opts.AutoDelete {
		input["autoDelete"] = true
	}
	var out struct {
		Add struct {
			NA struct {
				AttachedTo struct {
					ID string `json:"id"`
				} `json:"attachedTo"`
				VNI struct {
					ExternalID string `json:"externalID"`
					Name       string `json:"name"`
				} `json:"virtualNetworkInterface"`
				VLANID int64 `json:"vlanID"`
			} `json:"networkAttachment"`
		} `json:"addVirtualNetworkInterfaceToBareMetalNode"`
	}
	if err := c.do(ctx, attachMutation, map[string]interface{}{"input": input}, &out); err != nil {
		return nil, err
	}
	na := out.Add.NA
	return &NetworkAttachment{
		WorkerID:   na.AttachedTo.ID,
		VNIID:      na.VNI.ExternalID,
		Name:       na.VNI.Name,
		VLANID:     na.VLANID,
		CanFloat:   opts.ClusterID != "",
		AutoDelete: opts.AutoDelete,
	}, nil
}

const detachMutation = `
mutation($input: RemoveVirtualNetworkInterfaceFromNodeInput!) {
	removeVirtualNetworkInterfaceFromNode(input: $input) {
		cluster { id }
		node { id }
		virtualNetworkInterface { externalID name }
	}
}`

func (c *graphQLClient) DetachVNI(ctx context.Context, opts DetachOptions) error {
	input := map[string]interface{}{"virtualNetworkInterfaceID": opts.VNIID}
	if opts.ClusterID != "" {
		input["cluster"] = opts.ClusterID
	} else {
		// Same naming as the attach mutation: the pinned target is "node".
		input["node"] = opts.WorkerID
	}
	return c.do(ctx, detachMutation, map[string]interface{}{"input": input}, nil)
}

const listQuery = `
query($id: ID!, $after: String, $first: Int) {
	node(id: $id) {
		... on KubernetesCluster { networkAttachments(after: $after, first: $first) { ...na } }
		... on VPCBareMetalKubernetesNode { networkAttachments(after: $after, first: $first) { ...na } }
	}
}
fragment na on NetworkAttachmentConnection {
	pageInfo { hasNextPage endCursor }
	edges { node {
		attachedTo { id }
		virtualNetworkInterface { externalID name autoDelete macAddress primaryIPAddress }
		... on BareMetalNetworkAttachmentByVLAN { vlanID canFloat }
	} }
}`

// errNullNode is returned by list when the GraphQL node field is null,
// indicating an unknown cluster/worker ID or insufficient token access.
var errNullNode = fmt.Errorf("graphql node is null: unknown ID or insufficient token access")

func (c *graphQLClient) list(ctx context.Context, id string) ([]NetworkAttachment, error) {
	type naNode struct {
		AttachedTo struct {
			ID string `json:"id"`
		} `json:"attachedTo"`
		VNI struct {
			ExternalID       string `json:"externalID"`
			Name             string `json:"name"`
			AutoDelete       bool   `json:"autoDelete"`
			MACAddress       string `json:"macAddress"`
			PrimaryIPAddress string `json:"primaryIPAddress"`
		} `json:"virtualNetworkInterface"`
		VLANID   int64 `json:"vlanID"`
		CanFloat bool  `json:"canFloat"`
	}
	type pageOut struct {
		// Node is a pointer so we can distinguish JSON null (unknown ID) from
		// an existing node with zero edges.
		Node *struct {
			NA struct {
				PageInfo struct {
					HasNextPage bool    `json:"hasNextPage"`
					EndCursor   *string `json:"endCursor"`
				} `json:"pageInfo"`
				Edges []struct {
					Node naNode `json:"node"`
				} `json:"edges"`
			} `json:"networkAttachments"`
		} `json:"node"`
	}

	var result []NetworkAttachment
	var after *string
	for page := 1; ; page++ {
		var out pageOut
		vars := map[string]interface{}{"id": id, "after": after, "first": listPageSize}
		if err := c.do(ctx, listQuery, vars, &out); err != nil {
			return nil, err
		}
		if out.Node == nil {
			return nil, errNullNode
		}
		for _, e := range out.Node.NA.Edges {
			result = append(result, NetworkAttachment{
				WorkerID:    e.Node.AttachedTo.ID,
				VNIID:       e.Node.VNI.ExternalID,
				Name:        e.Node.VNI.Name,
				MACAddress:  e.Node.VNI.MACAddress,
				PrimaryIPv4: e.Node.VNI.PrimaryIPAddress,
				VLANID:      e.Node.VLANID,
				CanFloat:    e.Node.CanFloat,
				AutoDelete:  e.Node.VNI.AutoDelete,
			})
		}
		if !out.Node.NA.PageInfo.HasNextPage {
			break
		}
		next := out.Node.NA.PageInfo.EndCursor
		if next == nil || (after != nil && *next == *after) {
			return nil, errCursorStuck
		}
		if page == maxListPages {
			return nil, errTooManyPages
		}
		after = next
	}
	return result, nil
}

func (c *graphQLClient) ListAttachments(ctx context.Context, clusterID string) ([]NetworkAttachment, error) {
	return c.list(ctx, clusterID)
}

func (c *graphQLClient) ListAttachmentsByWorker(ctx context.Context, workerID string) ([]NetworkAttachment, error) {
	return c.list(ctx, workerID)
}

// probeQuery is a minimal GraphQL query used by IsAvailable.
// It fetches only __typename to confirm the node exists without paginating
// over networkAttachments.
const probeQuery = `query($id: ID!){ node(id: $id){ __typename } }`

func (c *graphQLClient) IsAvailable(ctx context.Context) bool {
	var out struct {
		Node *struct {
			Typename string `json:"__typename"`
		} `json:"node"`
	}
	err := c.do(ctx, probeQuery, map[string]interface{}{"id": c.clusterID}, &out)
	return err == nil && out.Node != nil
}
