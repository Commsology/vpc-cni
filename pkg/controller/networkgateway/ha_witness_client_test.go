package networkgateway

import (
	"context"
	"net/http"
	"testing"
)

func TestHTTPMemberClient_PeerHealthAsksTheAgentAboutThePeer(t *testing.T) {
	var gotPath, gotQuery string
	c := agentServer(t, func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotQuery = r.URL.Path, r.URL.RawQuery
		_, _ = w.Write([]byte("reachable=true"))
	})
	ok, err := c.PeerHealth(context.Background(), "172.30.0.5", "172.30.0.4")
	if err != nil || !ok {
		t.Fatalf("reachable=true: ok %v err %v", ok, err)
	}
	if gotPath != "/peer-health" || gotQuery != "ip=172.30.0.4" {
		t.Errorf("request = %s?%s", gotPath, gotQuery)
	}
}

func TestHTTPMemberClient_PeerHealthFalseAndErrors(t *testing.T) {
	c := agentServer(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("reachable=false")) })
	if ok, err := c.PeerHealth(context.Background(), "a", "b"); err != nil || ok {
		t.Errorf("reachable=false: ok %v err %v", ok, err)
	}
	c = agentServer(t, func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "no", http.StatusNotFound) })
	if _, err := c.PeerHealth(context.Background(), "a", "b"); err == nil {
		t.Error("an agent that does not know the path (an old image) is an error, so the caller falls back")
	}
	c = agentServer(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("garbage")) })
	if _, err := c.PeerHealth(context.Background(), "a", "b"); err == nil {
		t.Error("an unreadable answer is an error")
	}
}
