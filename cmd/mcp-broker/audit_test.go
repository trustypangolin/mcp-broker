package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/trustypangolin/mcp-broker/internal/audit"
)

func cliConfig(t *testing.T, extra string) string {
	t.Helper()
	dir := t.TempDir()
	p := filepath.Join(dir, "broker.yaml")
	text := "agents:\n  vscode: {role: owner}\nroles:\n  owner: {connectors: [\"*\"], classes: {read: allow}}\naudit: {path: audit.jsonl" + extra + "}\n"
	if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// token create and revoke change tokens.yaml without a broker, so they record themselves.
func TestTokenCommandsAudited(t *testing.T) {
	cfg := cliConfig(t, "")
	var out, errb bytes.Buffer
	if err := run([]string{"token", "create", "vscode", "--config", cfg}, &out, &errb); err != nil {
		t.Fatalf("create: %v %s", err, errb.String())
	}
	tok := strings.TrimSpace(out.String())
	if err := run([]string{"token", "revoke", "vscode", "--config", cfg}, &out, &errb); err != nil {
		t.Fatalf("revoke: %v %s", err, errb.String())
	}
	data, _ := os.ReadFile(filepath.Join(filepath.Dir(cfg), "audit.jsonl"))
	if tok == "" || strings.Contains(string(data), tok) {
		t.Fatal("token value in the audit log, or none created")
	}
	var got []string
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var e audit.Event
		if json.Unmarshal([]byte(line), &e) == nil && e.Kind == audit.KindAdmin {
			got = append(got, e.Action+" "+e.Target+" "+e.Channel+" "+e.Outcome)
		}
	}
	if want := "token.create vscode cli ran|token.revoke vscode cli ran"; strings.Join(got, "|") != want {
		t.Errorf("admin lines %q, want %q", got, want)
	}
}

// With audit.on_error refuse, a log that can't be opened stops the command before it
// changes anything.
func TestTokenCreateRefusedWithoutAudit(t *testing.T) {
	cfg := cliConfig(t, "")
	os.Mkdir(filepath.Join(filepath.Dir(cfg), "audit.jsonl"), 0o700) // a directory can't be appended to
	var out, errb bytes.Buffer
	if err := run([]string{"token", "create", "vscode", "--config", cfg}, &out, &errb); err == nil {
		t.Fatal("token create ran with no audit log")
	}
	out.Reset()
	run([]string{"token", "list", "--config", cfg}, &out, &errb)
	if strings.Contains(out.String(), "vscode") {
		t.Errorf("a token was created anyway:\n%s", out.String())
	}

	cfg = cliConfig(t, ", on_error: continue")
	os.Mkdir(filepath.Join(filepath.Dir(cfg), "audit.jsonl"), 0o700)
	if err := run([]string{"token", "create", "vscode", "--config", cfg}, &out, &errb); err != nil {
		t.Fatalf("on_error continue: %v", err)
	}
}
