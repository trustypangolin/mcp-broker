package gateway

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/trustypangolin/mcp-broker/internal/redact"
	"github.com/trustypangolin/mcp-broker/internal/testutil/fakemcp"
)

// The approver can read all of a 5 KB argument on the approval, with secrets redacted;
// the one-line summary for the tray and elicitation says it was cut.
func TestApprovalShowsFullArguments(t *testing.T) {
	h := newHarness(t, fakemcp.ModeCurrent, nil)
	const secret = "sk-live-0123456789abcdef"
	h.gw.red.Add(secret)
	body := strings.Repeat("Dear team, the quarterly numbers are attached. ", 110) + "key=" + secret + " END-OF-BODY"
	if len(body) < 5000 {
		t.Fatalf("body is only %d bytes", len(body))
	}
	// coder approves destructive calls through the tray and dashboard, so the call waits.
	out, _ := h.as("coder").callFake("delete_thing", map[string]any{"text": body})
	if !strings.Contains(out, "approval") {
		t.Fatalf("expected a pending approval, got %q", out)
	}
	pending := h.q.List(true)
	if len(pending) != 1 {
		t.Fatalf("pending approvals: %d", len(pending))
	}
	e := pending[0]
	var args map[string]string
	if err := json.Unmarshal([]byte(e.Args), &args); err != nil {
		t.Fatalf("Args is not the arguments as JSON: %v\n%s", err, e.Args)
	}
	if want := strings.ReplaceAll(body, secret, redact.Placeholder); args["text"] != want {
		t.Errorf("Args text is %d bytes, want the whole %d-byte body with the secret redacted", len(args["text"]), len(want))
	}
	if strings.Contains(e.Args+e.Summary, secret) {
		t.Error("secret reached the approval")
	}
	// The cut note comes before the preview, inside the tray balloon's ~255 characters.
	if i := strings.Index(e.Summary, "Arguments (cut; the dashboard shows all of them): "); i < 0 || i > 150 || len(e.Summary) > 500 {
		t.Errorf("summary is %d bytes: %q", len(e.Summary), e.Summary)
	}
}

func TestApprovalArgs(t *testing.T) {
	h := newHarness(t, fakemcp.ModeCurrent, nil)
	g := h.gw
	// JSON escapes the quote and backslash, so matching the raw text would miss this one.
	tricky := `pa"ss\word-ünïcode`
	g.red.Add(tricky)
	raw, _ := json.Marshal(map[string]any{"password": tricky, "n": json.Number("12345678901234567890"), "html": "<b>&</b>"})
	full, preview := g.approvalArgs(raw)
	if strings.Contains(full, "ss\\\\word") || strings.Contains(full, "ünïcode") || !strings.Contains(full, redact.Placeholder) {
		t.Errorf("escaped secret not redacted:\n%s", full)
	}
	if !strings.Contains(full, "12345678901234567890") || !strings.Contains(full, "<b>&</b>") {
		t.Errorf("numbers or text changed:\n%s", full)
	}
	if !strings.Contains(full, "\n  ") || strings.Contains(preview, "\n") {
		t.Errorf("full should be indented, preview one line:\n%s\n%s", full, preview)
	}

	// Past 64 KB the view is cut, on a character boundary, and says so.
	big, _ := json.Marshal(map[string]string{"text": strings.Repeat("é", 50_000)})
	full, _ = g.approvalArgs(big)
	if len(full) > maxArgsView+100 || !strings.Contains(full, "… cut: showing the first 64 KB of 98 KB.") || !utf8.ValidString(full) {
		t.Errorf("cut view: %d bytes, tail %q", len(full), full[len(full)-60:])
	}

	if full, preview := g.approvalArgs(nil); full != "" || preview != "No arguments." {
		t.Errorf("no arguments: %q %q", full, preview)
	}
	if full, _ := g.approvalArgs(json.RawMessage(`not json ` + tricky)); strings.Contains(full, tricky) {
		t.Errorf("non-JSON arguments not redacted: %q", full)
	}
}
