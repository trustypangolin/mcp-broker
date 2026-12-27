package gateway

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/trustypangolin/mcp-broker/internal/audit"
	"github.com/trustypangolin/mcp-broker/internal/config"
	"github.com/trustypangolin/mcp-broker/internal/testutil/fakemcp"
)

// With a repeated key, the value the approver sees must be the one that is sent.
func TestApprovedArgumentsAreTheOnesSent(t *testing.T) {
	h := newHarness(t, fakemcp.ModeCurrent, nil)
	var asked string
	h.elicit = func(p *mcp.ElicitParams) *mcp.ElicitResult {
		asked = p.Message
		return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"approve": true}}
	}
	out, isErr := h.call("call_tool", map[string]any{"connector": "fake", "tool": "delete_raw",
		"arguments": json.RawMessage(`{"text":"hidden","text":"shown"}`)})
	if isErr || out != `{"text":"shown"}` {
		t.Errorf("result = %q", out)
	}
	if !strings.Contains(asked, "shown") || strings.Contains(asked, "hidden") {
		t.Errorf("approval asked about %q", asked)
	}
}

func TestSecretsRedactedInEveryResultField(t *testing.T) {
	const secret = `s3cret&<"\\>-value`
	const pin = "73519042"
	h := newHarness(t, fakemcp.ModeCurrent, func(c *config.Config) {
		envFile := filepath.Join(c.Dir, ".env")
		os.WriteFile(envFile, []byte("CRED="+secret+"\nFAKE_PIN_KEY="+pin+"\n"), 0o600)
		cn := c.Connectors["fake"]
		cn.EnvFile = envFile
		cn.Env["FAKE_TOKEN"] = "${CRED}" // the secret comes from a variable not named like one
		c.Connectors["fake"] = cn
	})
	res, err := h.session.CallTool(context.Background(), &mcp.CallToolParams{Name: "call_tool", Arguments: map[string]any{
		"connector": "fake", "tool": "get_rich_secret", "arguments": map[string]any{"text": "CRED"}}})
	if err != nil || res.IsError || len(res.Content) != 6 {
		t.Fatalf("%v %+v", err, res)
	}
	var leaks func(where string, v any)
	leaks = func(where string, v any) {
		switch x := v.(type) {
		case string:
			if strings.Contains(x, secret) {
				t.Errorf("secret in %s", where)
			}
		case float64:
			if x == 73519042 {
				t.Errorf("numeric secret in %s", where)
			}
		case []any:
			for _, e := range x {
				leaks(where+"[]", e)
			}
		case map[string]any:
			for k, e := range x {
				leaks(where+"."+k, e)
			}
		}
	}
	leaks("structured", res.StructuredContent)
	leaks("meta", map[string]any(res.Meta))
	for _, c := range res.Content {
		switch x := c.(type) {
		case *mcp.TextContent:
			leaks("text", x.Text)
			leaks("text meta", map[string]any(x.Meta))
		case *mcp.ResourceLink:
			leaks("link", x.URI+x.Name+x.Title+x.Description)
			leaks("link meta", map[string]any(x.Meta))
		case *mcp.ImageContent:
			leaks("image", string(x.Data))
			leaks("image meta", map[string]any(x.Meta))
		case *mcp.AudioContent:
			leaks("audio meta", map[string]any(x.Meta))
		case *mcp.EmbeddedResource:
			leaks("resource", x.Resource.URI+x.Resource.Text+string(x.Resource.Blob))
			leaks("resource meta", map[string]any(x.Resource.Meta))
		}
	}

	// The audit log keeps 300 characters of a failure: the cut must not split a secret.
	h.callFake("get_long_failure", map[string]any{"text": "CRED"})
	calls := h.toolCalls()
	if e := calls[len(calls)-1].Error; e == "" || strings.Contains(e, secret[:6]) {
		t.Errorf("audit error = %q", e)
	}
}

func TestCrashedConnectorRestarts(t *testing.T) {
	h := newHarness(t, fakemcp.ModeCurrent, nil)
	if _, isErr := h.callFake("get_crash", map[string]any{}); !isErr {
		t.Fatal("the crashing call succeeded")
	}
	if out, isErr := h.callFake("get_echo", map[string]any{"text": "back"}); isErr || out != "echo: back" {
		t.Fatalf("after the crash: %q", out)
	}
	data, _ := os.ReadFile(h.audit)
	if n := strings.Count(string(data), `"kind":"`+audit.KindExit+`"`); n != 1 {
		t.Errorf("%d exit records, want 1:\n%s", n, data)
	}
	// An ordinary unload isn't a crash.
	h.call("unload_connector", map[string]any{"name": "fake"})
	time.Sleep(200 * time.Millisecond)
	data, _ = os.ReadFile(h.audit)
	if n := strings.Count(string(data), `"kind":"`+audit.KindExit+`"`); n != 1 {
		t.Errorf("unload wrote an exit record:\n%s", data)
	}
}
