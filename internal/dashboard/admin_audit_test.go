package dashboard

import (
	"bufio"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/trustypangolin/mcp-broker/internal/approval"
	"github.com/trustypangolin/mcp-broker/internal/audit"
	"github.com/trustypangolin/mcp-broker/internal/config"
	"github.com/trustypangolin/mcp-broker/internal/server"
)

const adminBase = `agents:
  vscode: {role: coder}
roles:
  coder: {connectors: ["*"], classes: {read: allow}}
connectors:
  fake: {command: fake.exe}
profiles:
  app: {command: app.exe}
audit: {path: audit.jsonl}
`

// adminLines reads the admin records from the fixture's audit log.
func (f *fixture) adminLines() []audit.Event {
	f.t.Helper()
	fh, err := os.Open(f.b.Config().Audit.Path)
	if err != nil {
		return nil
	}
	defer fh.Close()
	var out []audit.Event
	sc := bufio.NewScanner(fh)
	for sc.Scan() {
		var e audit.Event
		if json.Unmarshal(sc.Bytes(), &e) == nil && e.Kind == audit.KindAdmin {
			out = append(out, e)
		}
	}
	return out
}

// expectOne asserts that exactly one admin line was added since seen, and returns it.
func (f *fixture) expectOne(t *testing.T, step string, seen *int) audit.Event {
	t.Helper()
	lines := f.adminLines()
	// A streamed response can reach the client in full just before its line is written.
	for deadline := time.Now().Add(5 * time.Second); len(lines) <= *seen && time.Now().Before(deadline); lines = f.adminLines() {
		time.Sleep(5 * time.Millisecond)
	}
	added := lines[min(*seen, len(lines)):]
	*seen = len(lines)
	if len(added) != 1 {
		t.Errorf("%s: %d admin lines, want 1: %+v", step, len(added), added)
		return audit.Event{}
	}
	return added[0]
}

// Every mutating dashboard route writes exactly one admin line, naming the action and its
// target; dry runs write none.
func TestAdminActionsAudited(t *testing.T) {
	f := newFixture(t, adminBase)
	f.signIn()
	seen := 0
	if e := f.expectOne(t, "sign-in", &seen); e.Action != "login.ok" || e.Channel != server.ChanDashboard || e.Source == "" {
		t.Errorf("sign-in line: %+v", e)
	}

	var tokenID, tokenValue string
	e := f.b.q.Submit(approval.Plan{Kind: "tool.call", Agent: "vscode", Connector: "fake", Tool: "get_echo", Summary: "x",
		Channels: []config.Channel{config.ChanDashboard}})
	e2 := f.b.q.Submit(approval.Plan{Kind: "tool.call", Agent: "vscode", Connector: "fake", Tool: "get_other", Summary: "y",
		Channels: []config.Channel{config.ChanDashboard}})

	steps := []struct {
		method, path string
		body         func() any
		action       string
		target       string // "" skips the check
		ok           string // "ok", "failed", or "" for either
		detail       string // substring of detail, if set
	}{
		{"PUT", "/ui/api/agents/lan", func() any { return agentForm{Role: "coder"} }, "agent.put", "lan", "ok", ""},
		{"POST", "/ui/api/agents/lan/rename", func() any { return map[string]string{"name": "lan2"} }, "agent.rename", "lan", "ok", "lan → lan2"},
		{"POST", "/ui/api/agents/lan2/rename", func() any { return map[string]string{"name": "lan"} }, "agent.rename", "lan2", "ok", "lan2 → lan"},
		{"POST", "/ui/api/agents/lan/tokens", func() any { return map[string]any{} }, "token.create", "lan", "ok", "token "},
		{"DELETE", "/ui/api/tokens/{token}", nil, "token.revoke", "{token}", "ok", "agent lan"},
		{"PUT", "/ui/api/roles/fresh?new=1", func() any { return map[string]any{"visible": []string{"fake"}} }, "role.put", "fresh", "ok", ""},
		{"POST", "/ui/api/roles/fresh/rename", func() any { return map[string]string{"name": "fresh2"} }, "role.rename", "fresh", "ok", "fresh → fresh2"},
		{"POST", "/ui/api/roles/fresh2/profile", func() any { return map[string]any{"profile": "app", "visible": true} }, "role.profile", "fresh2", "ok", "app → visible"},
		{"DELETE", "/ui/api/roles/fresh2", nil, "role.delete", "fresh2", "ok", ""},
		{"PUT", "/ui/api/floors", func() any {
			return map[string]any{"floors": []config.Rule{{Match: "fake/delete_*", Action: config.Approve}}}
		}, "policy.floors", "", "ok", "1 floor"},
		{"PUT", "/ui/api/auth/admin-roles", func() any {
			return map[string]any{"admin_roles": []string{"coder"}}
		}, "policy.admin_roles", "", "ok", "coder"},
		{"PUT", "/ui/api/auth/server", func() any {
			return map[string]any{"listen": "127.0.0.1:8765", "allowed_sources": []string{"127.0.0.0/8", "::1/128"}, "firewall_profile": "private"}
		}, "auth.server", "", "ok", "listen=127.0.0.1:8765"},
		{"PUT", "/ui/api/auth/dashboard", func() any {
			return map[string]any{"admin_from": []string{"127.0.0.0/8", "::1/128"}}
		}, "auth.dashboard", "", "ok", "2 admin_from"},
		{"PUT", "/ui/api/settings/approvals", func() any { return approvalSettings{Timeout: 300, Wait: 50, CheckEvery: 20} }, "settings.approvals", "", "ok", ""},
		{"PUT", "/ui/api/connectors/fake-2?new=1", func() any { return config.ConnectorEntry{Command: "other.exe"} }, "connector.put", "fake-2", "ok", ""},
		{"POST", "/ui/api/connectors/fake-2/rename", func() any { return map[string]string{"name": "fake-3"} }, "connector.rename", "fake-2", "ok", "fake-2 → fake-3"},
		{"POST", "/ui/api/connectors/fake-3/rename", func() any { return map[string]string{"name": "fake-2"} }, "connector.rename", "fake-3", "ok", "fake-3 → fake-2"},
		{"POST", "/ui/api/groups", func() any {
			return map[string]any{"section": "connectors", "names": []string{"fake"}, "group": "Fakes"}
		}, "group.set", "Fakes", "ok", "fake"},
		{"PUT", "/ui/api/groups/Fakes", func() any { return map[string]any{"description": "x"} }, "group.describe", "Fakes", "ok", ""},
		{"POST", "/ui/api/templates", func() any {
			return map[string]any{"names": []string{"fake"}, "template": "fakes"}
		}, "template.set", "fakes", "ok", "fake"},
		{"POST", "/ui/api/rules", func() any {
			return map[string]any{"role": "coder", "template": "fakes", "tool": "get_echo", "action": "deny"}
		}, "rule.set", "coder", "ok", "template:fakes/get_echo → deny"},
		{"POST", "/ui/api/rules", func() any {
			return map[string]any{"role": "coder", "connector": "fake", "tool": "get_echo", "action": "deny"}
		}, "rule.set", "coder", "ok", "fake/get_echo → deny"},
		{"POST", "/ui/api/approvals/" + e.ID, func() any { return map[string]bool{"approve": true} }, "approval.approve", e.ID, "ok", ""},
		{"POST", "/ui/api/approvals/" + e2.ID, func() any { return map[string]bool{"approve": true, "always": true} }, "rule.set", "coder", "ok", "always allow, from approval " + e2.ID},
		{"POST", "/ui/api/import/apply", func() any {
			return map[string]any{"files": []map[string]string{{"name": ".mcp.json", "content": `{"mcpServers": {"notes": {"command": "notes.exe"}}}`}}}
		}, "config.import", "", "ok", "added notes"},
		{"POST", "/ui/api/reload", nil, "config.reload", "", "ok", ""},
		{"POST", "/ui/api/connectors/fake/unload", nil, "connector.unload", "fake", "", ""},
		{"POST", "/ui/api/connectors/fake/oauth/signin", nil, "connector.signin", "fake", "failed", ""},
		{"POST", "/ui/api/aws/nope/attach", func() any { return map[string]any{} }, "connector.attach_aws", "nope", "failed", ""},
		{"PUT", "/ui/api/profiles/app2?new=1", func() any { return config.ProfileEntry{Command: "app.exe"} }, "profile.put", "app2", "ok", ""},
		{"POST", "/ui/api/profiles/app/stop", nil, "profile.stop", "app", "", ""},
		{"DELETE", "/ui/api/profiles/app2", nil, "profile.delete", "app2", "ok", ""},
		{"POST", "/ui/api/skills?agent=vscode", nil, "skills.download", "", "ok", ""},
		{"POST", "/ui/api/tree/fake/load", nil, "connector.load", "fake", "failed", ""},
		{"DELETE", "/ui/api/connectors/fake-2", nil, "connector.delete", "fake-2", "ok", ""},
		{"DELETE", "/ui/api/agents/lan", nil, "agent.delete", "lan", "ok", ""},
		{"POST", "/ui/api/update", nil, "broker.update", "", "", "requested"}, // written before it runs
	}
	for _, s := range steps {
		path := strings.ReplaceAll(s.path, "{token}", tokenID)
		var body any
		if s.body != nil {
			body = s.body()
		}
		st, out := f.do(s.method, path, body, nil)
		if s.action == "token.create" {
			tokenID, _ = out["id"].(string)
			tokenValue, _ = out["token"].(string)
		}
		step := s.method + " " + path
		got := f.expectOne(t, step, &seen)
		if got.Action != s.action {
			t.Errorf("%s: action %q, want %q", step, got.Action, s.action)
		}
		if want := strings.ReplaceAll(s.target, "{token}", tokenID); s.target != "" && got.Target != want {
			t.Errorf("%s: target %q, want %q", step, got.Target, want)
		}
		if s.ok == "ok" && (got.Outcome != audit.OutcomeRan || st >= 400) {
			t.Errorf("%s: HTTP %d, outcome %q; want success (%v)", step, st, got.Outcome, out)
		}
		if s.ok == "failed" && got.Outcome != audit.OutcomeFailed {
			t.Errorf("%s: outcome %q, want failed (HTTP %d)", step, got.Outcome, st)
		}
		if !strings.Contains(got.Detail, s.detail) {
			t.Errorf("%s: detail %q, want it to contain %q", step, got.Detail, s.detail)
		}
		if got.Channel != server.ChanDashboard || got.Source == "" {
			t.Errorf("%s: channel %q source %q", step, got.Channel, got.Source)
		}
	}

	// Config edits and dry runs.
	_, cur := f.do("GET", "/ui/api/config", nil, nil)
	text, _ := cur["text"].(string)
	f.do("POST", "/ui/api/config/check", map[string]string{"text": text}, nil)
	f.do("POST", "/ui/api/import/plan", map[string]any{"files": []map[string]string{}}, nil)
	if n := len(f.adminLines()); n != seen {
		t.Errorf("dry runs wrote %d admin lines", n-seen)
	}
	f.do("PUT", "/ui/api/config", map[string]string{"text": text + "# edit\n", "hash": cur["hash"].(string)}, nil)
	if got := f.expectOne(t, "PUT config", &seen); got.Action != "config.put" || got.Outcome != audit.OutcomeRan {
		t.Errorf("config.put line: %+v", got)
	}

	// Requests refused before the handler (no session, foreign origin) are not admin actions.
	f.do("POST", "/ui/api/reload", nil, map[string]string{"Origin": "http://evil.example"})
	if n := len(f.adminLines()); n != seen {
		t.Error("a cross-site request wrote an admin line")
	}

	data, _ := os.ReadFile(f.b.Config().Audit.Path)
	if tokenValue == "" || strings.Contains(string(data), tokenValue) {
		t.Error("token value in the audit log (or no token was created)")
	}

	// Sign-out.
	f.do("POST", "/ui/logout", nil, nil)
	if got := f.expectOne(t, "logout", &seen); got.Action != "logout" {
		t.Errorf("logout line: %+v", got)
	}
}

// Wrong admin tokens are recorded, but at most once a minute per source, so they can't
// fill the log.
func TestFailedSignInAuditedOnce(t *testing.T) {
	f := newFixture(t, adminBase)
	for range 3 {
		resp, err := f.client.PostForm(f.url+"/ui/login", url.Values{"token": {"zz-bad-token"}})
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
	}
	lines := f.adminLines()
	if len(lines) != 1 || lines[0].Action != "login.failed" || lines[0].Outcome != audit.OutcomeRefused {
		t.Fatalf("admin lines: %+v", lines)
	}
	data, _ := os.ReadFile(f.b.Config().Audit.Path)
	if strings.Contains(string(data), "zz-bad-token") {
		t.Error("the attempted token reached the log")
	}

	// The CLI's login-code request is recorded as channel cli.
	st, _ := f.do("POST", "/ui/api/login-code", nil, map[string]string{"Authorization": "Bearer admintoken", server.ClientHeader: server.ChanCLI})
	seen := 1
	if got := f.expectOne(t, "login code", &seen); st != 200 || got.Action != "login.code_issued" || got.Channel != server.ChanCLI {
		t.Errorf("login code: %d %+v", st, got)
	}
}

// With the audit log failing, changes are refused rather than made unrecorded.
func TestAdminActionsRefusedWhileAuditFails(t *testing.T) {
	f := newFixture(t, adminBase)
	f.signIn()
	path := f.b.Config().Audit.Path
	f.b.aud.Close()
	os.Remove(path)
	os.Mkdir(path, 0o700)
	f.b.aud.Write(audit.Event{Kind: audit.KindHealth}) // fails: the next admin action must see it
	st, _ := f.do("PUT", "/ui/api/agents/lan", agentForm{Role: "coder"}, nil)
	if st != http.StatusServiceUnavailable {
		t.Fatalf("PUT agent with a broken audit log: %d, want 503", st)
	}
	if _, ok := f.b.Config().Agents["lan"]; ok {
		t.Error("the agent was added anyway")
	}
}
