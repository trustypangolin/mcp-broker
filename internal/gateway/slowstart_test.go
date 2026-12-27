package gateway

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/trustypangolin/mcp-broker/internal/config"
	"github.com/trustypangolin/mcp-broker/internal/testutil/fakemcp"
)

// A connector that is slow to start must not hold up anything but calls to itself.
func TestSlowStartStallsNothingElse(t *testing.T) {
	running := filepath.Join(t.TempDir(), "running")
	h := newHarness(t, fakemcp.ModeCurrent, func(cfg *config.Config) {
		env := fakemcp.Env(fakemcp.ModeHang)
		env[fakemcp.EnvCalls] = running
		// No description, so list_connectors looks for its tools.
		cfg.Connectors["slow"] = config.Connector{Command: os.Args[0], Env: env, IdleUnload: time.Minute}
	})
	if out, isErr := h.callFake("get_echo", map[string]any{"text": "warm"}); isErr {
		t.Fatal(out)
	}

	ctx, cancel := context.WithCancel(context.Background())
	startDone := make(chan error, 1)
	go func() {
		_, err := h.gw.Discover(ctx, "slow", "owner")
		startDone <- err
	}()
	defer func() {
		cancel()
		if err := <-startDone; err == nil {
			t.Error("the hanging connector started")
		}
	}()
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(running); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the slow connector's process never ran")
		}
	}

	slow, _ := h.gw.conn("slow", "owner")
	tool := func(name string, args map[string]any) func() {
		return func() {
			res, err := h.session.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
			if err != nil || res.IsError {
				t.Errorf("%s: %v %+v", name, err, res)
			}
		}
	}
	// In this order: Tools is what used to take the gateway-wide lock with it.
	for _, c := range []struct {
		name string
		do   func()
	}{
		{"Tools", func() { h.gw.Tools("slow") }},
		{"idleSince", func() { slow.idleSince() }},
		{"Connectors", func() { h.gw.Connectors() }},
		{"list_connectors", tool("list_connectors", nil)},
		{"call_tool", tool("call_tool", map[string]any{"connector": "fake", "tool": "get_echo", "arguments": map[string]any{"text": "hi"}})},
	} {
		done := make(chan struct{})
		go func() { defer close(done); c.do() }()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Errorf("%s waited for the slow connector", c.name)
		}
	}
	select {
	case err := <-startDone:
		startDone <- err
		t.Errorf("the slow start ended early, so this proved nothing: %v", err)
	default:
	}
}

// Agents that ask for a connector while it is starting share that one start.
func TestConcurrentStartIsOneStart(t *testing.T) {
	h := newHarness(t, fakemcp.ModeCurrent, nil)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if l, err := h.gw.Discover(context.Background(), "fake", "owner"); err != nil || len(l.Tools) == 0 {
				t.Errorf("tools = %d, err = %v", len(l.Tools), err)
			}
		})
	}
	wg.Wait()
	b, err := os.ReadFile(h.audit)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(b), `"process_start"`); n != 1 {
		t.Errorf("%d process_start records, want 1:\n%s", n, b)
	}
}
