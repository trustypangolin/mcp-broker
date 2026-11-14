package gateway

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/trustypangolin/mcp-broker/internal/audit"
	"github.com/trustypangolin/mcp-broker/internal/config"
	"github.com/trustypangolin/mcp-broker/internal/testutil/fakemcp"
)

// syncBuf is a bytes.Buffer safe for the broker's concurrent log writes.
type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// auditHarness is a harness whose fake connector records each get_echo call in a file.
func auditHarness(t *testing.T, onError string) (*harness, func() string) {
	calls := filepath.Join(t.TempDir(), "calls.txt")
	h := newHarness(t, fakemcp.ModeCurrent, func(c *config.Config) {
		cn := c.Connectors["fake"]
		cn.Env[fakemcp.EnvCalls] = calls
		c.Connectors["fake"] = cn
		c.Audit.OnError = onError
	})
	return h, func() string { b, _ := os.ReadFile(calls); return string(b) }
}

// breakAudit makes the audit path unwritable and reopening it fail (a directory stands in
// its place), then has one event fail to write, as the broker's next event would.
func (h *harness) breakAudit() {
	h.t.Helper()
	h.aud.Close()
	if err := os.Remove(h.audit); err != nil {
		h.t.Fatal(err)
	}
	if err := os.Mkdir(h.audit, 0o700); err != nil {
		h.t.Fatal(err)
	}
	if h.aud.Write(audit.Event{Kind: audit.KindHealth}) == nil {
		h.t.Fatal("write to a closed log succeeded")
	}
}

func TestAuditFailureRefusesCalls(t *testing.T) {
	h, calls := auditHarness(t, "") // default: refuse
	if out, isErr := h.callFake("get_echo", map[string]any{"text": "one"}); isErr {
		t.Fatalf("healthy call: %s", out)
	}
	h.breakAudit()

	out, isErr := h.callFake("get_echo", map[string]any{"text": "two"})
	if !isErr || !strings.Contains(out, "audit log can't be written") {
		t.Fatalf("call with a broken audit log = %q, %v; want refused", out, isErr)
	}
	if got := calls(); got != "one\n" {
		t.Errorf("connector saw %q; the refused call must not reach it", got)
	}
	if hl := h.gw.AuditHealth(); hl.OK || !hl.Refuse || hl.Error == "" || hl.Since.IsZero() {
		t.Errorf("health = %+v", hl)
	}
	if !strings.Contains(h.logs.String(), "audit log can't be written") {
		t.Errorf("broker log has no refusal:\n%s", h.logs.String())
	}

	// Once the path can be written again, the next call reopens it and goes through.
	if err := os.Remove(h.audit); err != nil {
		t.Fatal(err)
	}
	if out, isErr := h.callFake("get_echo", map[string]any{"text": "three"}); isErr {
		t.Fatalf("call after recovery: %s", out)
	}
	if got := calls(); got != "one\nthree\n" {
		t.Errorf("connector saw %q", got)
	}
	data, _ := os.ReadFile(h.audit)
	if !strings.Contains(string(data), "audit log reopened") || len(h.toolCalls()) != 1 {
		t.Errorf("reopened log:\n%s", data)
	}
	if !h.gw.AuditHealth().OK {
		t.Error("health still failing after recovery")
	}
}

func TestAuditFailureContinue(t *testing.T) {
	h, calls := auditHarness(t, config.AuditContinue)
	h.callFake("get_echo", map[string]any{"text": "one"})
	h.breakAudit()

	if out, isErr := h.callFake("get_echo", map[string]any{"text": "two"}); isErr {
		t.Fatalf("on_error continue should run the call: %s", out)
	}
	if got := calls(); got != "one\ntwo\n" {
		t.Errorf("connector saw %q", got)
	}
	if !strings.Contains(h.logs.String(), "audit write failed") {
		t.Errorf("broker log has no audit error:\n%s", h.logs.String())
	}
	if hl := h.gw.AuditHealth(); hl.OK || hl.Refuse {
		t.Errorf("health = %+v", hl)
	}

	// continue still reopens the log once it can be written, rather than staying unaudited.
	if err := os.Remove(h.audit); err != nil {
		t.Fatal(err)
	}
	h.callFake("get_echo", map[string]any{"text": "three"})
	data, _ := os.ReadFile(h.audit)
	if !strings.Contains(string(data), "audit log reopened") || len(h.toolCalls()) != 1 || !h.gw.AuditHealth().OK {
		t.Errorf("continue did not recover:\n%s", data)
	}
}

// Loading a connector starts a process, so it is refused too, before anything runs.
func TestAuditFailureRefusesLoad(t *testing.T) {
	h, _ := auditHarness(t, "")
	h.breakAudit()
	for _, tool := range []string{"load_connector", "describe_tool"} {
		out, isErr := h.call(tool, map[string]any{"name": "fake", "connector": "fake", "tool": "get_echo"})
		if !isErr || !strings.Contains(out, "audit log can't be written") {
			t.Errorf("%s with a broken audit log = %q; want refused", tool, out)
		}
	}
	for _, c := range h.gw.Connectors() {
		if c.Loaded {
			t.Errorf("%s was started", c.Key)
		}
	}
}

// A profile start is refused before anyone is asked to approve it, and nothing starts.
func TestAuditFailureRefusesProfileActions(t *testing.T) {
	h := newHarness(t, "", withProfile(false))
	asked := false
	h.elicit = func(*mcp.ElicitParams) *mcp.ElicitResult {
		asked = true
		return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"approve": true}}
	}
	h.breakAudit()
	out, isErr := h.profile("start", nil)
	if !isErr || !strings.Contains(out, "audit log can't be written") {
		t.Fatalf("start with a broken audit log = %q, %v; want refused", out, isErr)
	}
	if asked || h.sup.Status("app").State != "stopped" {
		t.Errorf("asked=%v state=%s; want no prompt and nothing started", asked, h.sup.Status("app").State)
	}
}
