package dashboard

import (
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/trustypangolin/mcp-broker/internal/approval"
	"github.com/trustypangolin/mcp-broker/internal/config"
	"github.com/trustypangolin/mcp-broker/internal/policy"
)

const agentLoginConfig = `agents:
  boss: {role: owner}
  lan: {role: viewer}
  far: {role: owner, match: {from: [10.9.9.0/24]}}
  app: {role: owner, match: {process: ["*no-such-program.exe"]}}
roles:
  owner: {connectors: ["*"], classes: {read: allow}}
  viewer: {connectors: ["*"], classes: {read: allow}, profiles: {status: allow}}
connectors:
  fake: {command: fake.exe}
profiles:
  app: {command: python.exe}
dashboard: {admin_roles: [owner]}
audit: {path: audit.jsonl}
`

// agentSignIn tries to sign in with a new token for agent and reports whether it worked.
func (f *fixture) agentSignIn(agent string) bool {
	f.t.Helper()
	tok, _, err := f.b.tokens.Create(agent, "test")
	if err != nil {
		f.t.Fatal(err)
	}
	resp, err := f.client.PostForm(f.url+"/ui/login", url.Values{"token": {tok}})
	if err != nil {
		f.t.Fatal(err)
	}
	resp.Body.Close()
	st, _ := f.do("GET", "/ui/api/status", nil, nil)
	return st == http.StatusOK
}

// Signing in takes an admin role and the same match conditions as /mcp.
func TestAgentSignInConditions(t *testing.T) {
	for agent, want := range map[string]bool{"boss": true, "lan": false, "far": false, "app": false} {
		if got := newFixture(t, agentLoginConfig).agentSignIn(agent); got != want {
			t.Errorf("%s signed in = %v, want %v", agent, got, want)
		}
	}
	f := newFixture(t, agentLoginConfig)
	resp, err := f.client.PostForm(f.url+"/ui/login", url.Values{"token": {""}})
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if st, _ := f.do("GET", "/ui/api/status", nil, nil); st != http.StatusUnauthorized {
		t.Errorf("empty token: status %d, want 401", st)
	}
}

func TestAgentCannotApproveItself(t *testing.T) {
	f := newFixture(t, agentLoginConfig)
	if !f.agentSignIn("boss") {
		t.Fatal("boss could not sign in")
	}
	ask := func(agent string) string {
		return f.b.q.Submit(approval.Plan{Kind: "tool.call", Agent: agent, Connector: "fake", Tool: "x",
			Channels: []config.Channel{config.ChanDashboard}}).ID
	}
	own := ask("boss")
	if st, _ := f.do("POST", "/ui/api/approvals/"+own, map[string]any{"approve": true}, nil); st != http.StatusForbidden {
		t.Errorf("approving its own call: %d, want 403", st)
	}
	if e, _ := f.b.q.Get(own); e.Status != approval.Pending {
		t.Errorf("own call is %s, want pending", e.Status)
	}
	if st, _ := f.do("POST", "/ui/api/approvals/"+ask("lan"), map[string]any{"approve": true}, nil); st != 200 {
		t.Errorf("approving another agent's call: %d, want 200", st)
	}
	log, _ := os.ReadFile(f.b.Config().Audit.Path)
	if !strings.Contains(string(log), `"actor":"boss"`) {
		t.Errorf("audit log does not name the agent that answered:\n%s", log)
	}
}

// Losing the admin role ends the session, so no profile definitions or approvals leak.
func TestAgentSessionEndsWithAdminRole(t *testing.T) {
	f := newFixture(t, agentLoginConfig)
	if !f.agentSignIn("boss") {
		t.Fatal("boss could not sign in")
	}
	text := strings.Replace(agentLoginConfig, "boss: {role: owner}", "boss: {role: viewer}", 1)
	if err := os.WriteFile(f.b.path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := f.b.Reload(); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"profiles", "approvals", "profiles/app/logs"} {
		if st, _ := f.do("GET", "/ui/api/"+p, nil, nil); st != http.StatusUnauthorized {
			t.Errorf("GET %s after demotion: %d, want 401", p, st)
		}
	}
}

// match.process added after sign-in ends the session, as it would end /mcp access.
func TestAgentSessionRechecksMatch(t *testing.T) {
	f := newFixture(t, agentLoginConfig)
	if !f.agentSignIn("boss") {
		t.Fatal("boss could not sign in")
	}
	text := strings.Replace(agentLoginConfig, "boss: {role: owner}", `boss: {role: owner, match: {process: ["*no-such-program.exe"]}}`, 1)
	if err := os.WriteFile(f.b.path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := f.b.Reload(); err != nil {
		t.Fatal(err)
	}
	if st, _ := f.do("GET", "/ui/api/status", nil, nil); st != http.StatusUnauthorized {
		t.Errorf("status after match.process was added: %d, want 401", st)
	}
}

// The edit dialog renames, then saves the rest: both must work for the agent's own entry.
func TestAgentRenamesItself(t *testing.T) {
	f := newFixture(t, agentLoginConfig)
	if !f.agentSignIn("boss") {
		t.Fatal("boss could not sign in")
	}
	own := f.b.q.Submit(approval.Plan{Kind: "tool.call", Agent: "boss", Connector: "fake", Tool: "x",
		Channels: []config.Channel{config.ChanDashboard}}).ID
	if st, out := f.do("POST", "/ui/api/agents/boss/rename", map[string]any{"name": "chief"}, nil); st != 200 {
		t.Fatalf("rename: %d %v", st, out)
	}
	if st, out := f.do("PUT", "/ui/api/agents/chief", map[string]any{"role": "owner", "icon": "claude"}, nil); st != 200 {
		t.Fatalf("save after rename: %d %v", st, out)
	}
	if st, _ := f.do("POST", "/ui/api/approvals/"+own, map[string]any{"approve": true}, nil); st != http.StatusForbidden {
		t.Errorf("approving its own call after a rename: %d, want 403", st)
	}
	if _, out := f.do("GET", "/ui/api/status", nil, nil); out["agent"] != "chief" {
		t.Errorf("signed in as %v, want chief", out["agent"])
	}
}

// Hiding or showing a runner must win over whatever rules the role already has.
func TestRoleProfileVisibilityOverWildcards(t *testing.T) {
	for _, c := range []struct{ status, rules string }{
		{"allow", `[]`},
		{"deny", `[]`},
		{"deny", `[{match: "profile/*/status", action: allow}]`},
		{"deny", `[{match: "*/*", action: allow}, {match: profile/app/status, action: allow}]`},
		{"allow", `[{match: "profile/*/*", action: deny}]`},
		{"allow", `[{match: "profile/app/*", action: deny}, {match: profile/app/start, action: approve}]`},
		{"approve", `[{match: "profile/app/*", action: allow}]`},
	} {
		f := newFixture(t, `roles:
  r: {connectors: [], profiles: {status: `+c.status+`}, rules: `+c.rules+`}
profiles:
  app: {command: python.exe}
audit: {path: audit.jsonl}
`)
		f.signIn()
		for _, want := range []bool{false, true, false, true} {
			if st, out := f.do("POST", "/ui/api/roles/r/profile", map[string]any{"profile": "app", "visible": want}, nil); st != 200 {
				t.Fatalf("%+v visible=%v: %d %v", c, want, st, out)
			}
			cfg := f.b.Config()
			if got := policy.New(cfg).ProfileForRole("r", cfg.Roles["r"], "app", "status", false).Visible; got != want {
				t.Errorf("%+v: visible = %v, want %v (rules %v)", c, got, want, cfg.Roles["r"].Rules)
			}
		}
	}
}
