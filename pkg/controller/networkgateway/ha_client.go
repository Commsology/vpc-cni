package networkgateway

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// httpMemberClient is the MemberClient the operator runs with: plain HTTP to the
// agent on the pod IP (router/bin/gw-agent). A NetworkPolicy lets only the
// operator reach it.
type httpMemberClient struct {
	http *http.Client
	// baseURL gives the agent's URL for a pod IP; tests point it at a server.
	baseURL func(podIP string) string
}

// NewHTTPMemberClient returns a MemberClient that talks to the agents over the pod network.
func NewHTTPMemberClient() MemberClient {
	return &httpMemberClient{http: &http.Client{
		Timeout: 2 * time.Second,
		// An answer from the agent's address is never a reason to talk to another host.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

func (c *httpMemberClient) base(podIP string) string {
	if c.baseURL != nil {
		return c.baseURL(podIP)
	}
	return "http://" + net.JoinHostPort(podIP, strconv.Itoa(agentPort))
}

// maxLeaseBytes matches the agent's own cap on a lease file.
const maxLeaseBytes = 1 << 20

func (c *httpMemberClient) do(ctx context.Context, method, rawURL, body string) (int, string, error) {
	code, b, err := c.doLimited(ctx, method, rawURL, body, 4096)
	return code, strings.TrimSpace(b), err
}

// doLimited returns the body untouched, and an error if it is longer than limit:
// a silently cut copy of a lease file would replace a good file with half of one.
func (c *httpMemberClient) doLimited(ctx context.Context, method, rawURL, body string, limit int64) (int, string, error) {
	req, err := http.NewRequestWithContext(ctx, method, rawURL, strings.NewReader(body))
	if err != nil {
		return 0, "", err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, "", err
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return resp.StatusCode, "", err
	}
	if int64(len(b)) > limit {
		if limit == 4096 {
			b = b[:limit] // an error message too long to show whole is shown cut
		} else {
			return resp.StatusCode, "", fmt.Errorf("reply from %s is longer than %d bytes", rawURL, limit)
		}
	}
	return resp.StatusCode, string(b), nil
}

// healthTimeout bounds one health probe. It is shorter than the default
// heartbeat (one second): a probe of a dead member must end before the next
// tick, or that tick is skipped and each miss takes two or three seconds. The
// agent answers /healthz from memory, and a member is only counted down after
// several misses in a row.
const healthTimeout = 800 * time.Millisecond

func (c *httpMemberClient) Health(ctx context.Context, podIP string) error {
	ctx, cancel := context.WithTimeout(ctx, healthTimeout)
	defer cancel()
	code, body, err := c.do(ctx, http.MethodGet, c.base(podIP)+"/healthz", "")
	if err != nil {
		return err
	}
	if code != http.StatusOK {
		return fmt.Errorf("member %s not ready: %d %s", podIP, code, body)
	}
	return nil
}

func (c *httpMemberClient) SetRole(ctx context.Context, podIP, role string, epoch int64) (bool, error) {
	form := url.Values{"role": {role}, "epoch": {strconv.FormatInt(epoch, 10)}}.Encode()
	code, body, err := c.do(ctx, http.MethodPost, c.base(podIP)+"/role", form)
	if err != nil {
		return false, err
	}
	switch code {
	case http.StatusOK:
		return true, nil
	case http.StatusConflict:
		return false, nil
	default:
		return false, fmt.Errorf("member %s refused role %s: %d %s", podIP, role, code, body)
	}
}

func (c *httpMemberClient) Role(ctx context.Context, podIP string) (string, int64, error) {
	code, body, err := c.do(ctx, http.MethodGet, c.base(podIP)+"/role", "")
	if err != nil {
		return "", 0, err
	}
	if code != http.StatusOK {
		return "", 0, fmt.Errorf("member %s: %d %s", podIP, code, body)
	}
	vals, err := url.ParseQuery(body)
	if err != nil {
		return "", 0, err
	}
	epoch, err := strconv.ParseInt(vals.Get("epoch"), 10, 64)
	if err != nil {
		return "", 0, fmt.Errorf("member %s: unreadable epoch %q", podIP, vals.Get("epoch"))
	}
	return vals.Get("role"), epoch, nil
}

func (c *httpMemberClient) SetPeer(ctx context.Context, podIP, peerIP string) error {
	code, body, err := c.do(ctx, http.MethodPost, c.base(podIP)+"/peer", url.Values{"ip": {peerIP}}.Encode())
	if err != nil {
		return err
	}
	if code != http.StatusOK {
		return fmt.Errorf("member %s refused peer %s: %d %s", podIP, peerIP, code, body)
	}
	return nil
}

func (c *httpMemberClient) Leases(ctx context.Context, podIP, iface string) (string, bool, error) {
	code, body, err := c.doLimited(ctx, http.MethodGet, c.base(podIP)+"/leases/"+url.PathEscape(iface), "", maxLeaseBytes)
	if err != nil {
		return "", false, err
	}
	switch code {
	case http.StatusOK:
		return body, true, nil
	case http.StatusNotFound:
		return "", false, nil
	default:
		return "", false, fmt.Errorf("member %s leases %s: %d %s", podIP, iface, code, body)
	}
}

func (c *httpMemberClient) PutLeases(ctx context.Context, podIP, iface, data string) error {
	code, body, err := c.do(ctx, http.MethodPost, c.base(podIP)+"/leases/"+url.PathEscape(iface), data)
	if err != nil {
		return err
	}
	if code != http.StatusOK {
		return fmt.Errorf("member %s refused leases %s: %d %s", podIP, iface, code, body)
	}
	return nil
}

// peerHealthTimeout bounds one witness question. The agent itself waits 0.4 s
// for its connection, so this leaves room for the answer to come back.
const peerHealthTimeout = 600 * time.Millisecond

// PeerHealth asks the agent at askIP whether it gets a status reply from the
// member at peerIP right now (GET /peer-health).
func (c *httpMemberClient) PeerHealth(ctx context.Context, askIP, peerIP string) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, peerHealthTimeout)
	defer cancel()
	code, body, err := c.do(ctx, http.MethodGet, c.base(askIP)+"/peer-health?"+url.Values{"ip": {peerIP}}.Encode(), "")
	if err != nil {
		return false, err
	}
	if code != http.StatusOK {
		return false, fmt.Errorf("member %s peer-health: %d %s", askIP, code, body)
	}
	switch body {
	case "reachable=true":
		return true, nil
	case "reachable=false":
		return false, nil
	}
	return false, fmt.Errorf("member %s peer-health: unreadable answer %q", askIP, body)
}
