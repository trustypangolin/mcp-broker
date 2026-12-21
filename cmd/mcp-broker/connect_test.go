package main

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// startRelay runs the shim's relay against endpoint and returns the client's side of it.
func startRelay(t *testing.T, ctx context.Context, endpoint string) (mcp.Transport, *bytes.Buffer, <-chan error) {
	t.Helper()
	pv := &protocolVersion{}
	down, err := (&mcp.StreamableClientTransport{
		Endpoint:             endpoint,
		HTTPClient:           &http.Client{Transport: shimTransport{token: "t", pv: pv}},
		DisableStandaloneSSE: true,
	}).Connect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	client, shim := mcp.NewInMemoryTransports()
	up, err := shim.Connect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	done := make(chan error, 1)
	go func() { done <- relay(ctx, up, down, pv, &stderr) }()
	return client, &stderr, done
}

// A 2026-07-28 client probes with server/discover. The broker refuses it, and the shim has to
// pass the refusal on so the client falls back to initialize.
func TestRelayDiscoverFallback(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	s := mcp.NewServer(&mcp.Implementation{Name: "broker", Version: "1"}, &mcp.ServerOptions{
		SupportedProtocolVersions: []string{"2025-11-25", "2025-06-18"},
	})
	mcp.AddTool(s, &mcp.Tool{Name: "ping"}, func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, any, error) {
		return &mcp.CallToolResult{}, nil, nil
	})
	ts := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return s }, nil))
	defer ts.Close()

	tr, _, _ := startRelay(t, ctx, ts.URL)
	c := mcp.NewClient(&mcp.Implementation{Name: "client", Version: "1"}, nil)
	cs, err := c.Connect(ctx, tr, &mcp.ClientSessionOptions{ProtocolVersion: "2026-07-28"})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer cs.Close()
	if v := cs.InitializeResult().ProtocolVersion; v != "2025-11-25" {
		t.Errorf("negotiated %s, want 2025-11-25", v)
	}
	if _, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "ping"}); err != nil {
		t.Errorf("call after fallback: %v", err)
	}
}

// An unreachable broker still ends the shim with the reason on stderr.
func TestRelayBrokerDown(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	ts := httptest.NewServer(http.NotFoundHandler())
	url := ts.URL
	ts.Close()

	tr, stderr, done := startRelay(t, ctx, url)
	c := mcp.NewClient(&mcp.Implementation{Name: "client", Version: "1"}, nil)
	if _, err := c.Connect(ctx, tr, nil); err == nil {
		t.Fatal("connected to a broker that is down")
	}
	select {
	case err := <-done:
		if err == nil || !strings.Contains(stderr.String(), "to broker:") {
			t.Errorf("err %v, stderr %q", err, stderr.String())
		}
	case <-ctx.Done():
		t.Fatal("shim still running")
	}
}
