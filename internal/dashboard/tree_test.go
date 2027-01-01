package dashboard

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/trustypangolin/mcp-broker/internal/approval"
	"github.com/trustypangolin/mcp-broker/internal/config"
	"github.com/trustypangolin/mcp-broker/internal/gateway"
)

const treeBase = `agents:
  desktop: {role: owner, approvals: [dashboard]}
  code: {role: owner}
  lan: {role: viewer}
roles:
  owner:
    connectors: ["*"]
    classes: {read: allow, write: allow, destructive: approve}
  viewer: {connectors: ["!aws"], classes: {read: allow}}
policy:
  floors:
    - match: "aws/delete_*"
      action: approve
connectors:
  aws: {command: aws.exe}
  fake: {command: fake.exe}
audit: {path: audit.jsonl}
`

// toolsOf finds a connector's tools in a tree response.
func toolsOf(t *testing.T, out map[string]any, conn string) map[string]map[string]any {
	t.Helper()
	conns, _ := out["connectors"].([]any)
	for _, c := range conns {
		c := c.(map[string]any)
		if c["name"] == conn {
			m := map[string]map[string]any{}
			for _, tl := range c["tools"].([]any) {
				tl := tl.(map[string]any)
				m[tl["name"].(string)] = tl
			}
			return m
		}
	}
	t.Fatalf("no connector %s in %v", conn, out)
	return nil
}

// connectorOf finds a connector in a tree response.
func connectorOf(out map[string]any, conn string) map[string]any {
	for _, c := range out["connectors"].([]any) {
		if c := c.(map[string]any); c["name"] == conn {
			return c
		}
	}
	return nil
}

// Context estimates: per tool, per connector for the agent (denied tools are hidden from
// it, so they cost nothing), and the broker's own share.
func TestToolTreeContextCost(t *testing.T) {
	f := newFixture(t, treeBase)
	f.b.tools = map[string]gateway.ToolList{
		"aws": {Tools: []gateway.ToolMeta{
			{Name: "put_object", Bytes: 4000, SummaryBytes: 200},
			{Name: "list_regions", Bytes: 400, SummaryBytes: 80}}},
		"fake": {Tools: []gateway.ToolMeta{{Name: "old"}}}, // cached by an older broker
	}
	f.signIn()
	_, out := f.do("GET", "/ui/api/tree?agent=code", nil, nil)
	if out["broker_tokens"] != float64(1500) {
		t.Errorf("broker_tokens = %v", out["broker_tokens"])
	}
	aws := connectorOf(out, "aws")
	summary, full := aws["tokens"].(float64), aws["full_tokens"].(float64)
	// tokens is the default (summary) load; full_tokens a load with every schema.
	if aws["sized"] != true || summary < 70 || summary > 120 || full < 1100 || full > 1200 ||
		toolsOf(t, out, "aws")["put_object"]["tokens"] != float64(1000) {
		t.Errorf("aws = %v", aws)
	}
	if connectorOf(out, "fake")["sized"] != false {
		t.Error("a tool without a size should mark the connector unsized")
	}

	f.do("POST", "/ui/api/rules", map[string]any{"role": "owner", "connector": "aws", "tool": "put_object", "action": "deny"}, nil)
	_, out = f.do("GET", "/ui/api/tree?agent=code", nil, nil)
	aws = connectorOf(out, "aws")
	if s, fl := aws["tokens"].(float64), aws["full_tokens"].(float64); summary-s != 50 || full-fl != 1000 {
		t.Errorf("denying put_object: summary %v → %v (want 50 fewer), full %v → %v (want 1000 fewer)", summary, s, full, fl)
	}
}

func TestToolTree(t *testing.T) {
	f := newFixture(t, treeBase)
	f.b.tools = map[string]gateway.ToolList{"aws": {Tools: []gateway.ToolMeta{
		{Name: "run_script"}, {Name: "list_regions"}, {Name: "delete_stack"},
	}}}
	os.WriteFile(filepath.Join(filepath.Dir(f.b.path), "audit.jsonl"), []byte(
		`{"ts":"2026-11-04T01:00:00Z","kind":"tool_call","agent":"desktop","connector":"aws","tool":"run_script","decision":"approve","detail":"approved"}
{"ts":"2026-11-04T02:00:00Z","kind":"tool_call","agent":"desktop","connector":"aws","tool":"run_script","decision":"approve","detail":"approved"}
{"ts":"2026-11-04T03:00:00Z","kind":"tool_call","agent":"code","connector":"aws","tool":"run_script","decision":"approve","detail":"approved"}
`), 0o600)
	f.signIn()

	st, out := f.do("GET", "/ui/api/tree?agent=desktop", nil, nil)
	if st != 200 {
		t.Fatalf("tree: %d %v", st, out)
	}
	tools := toolsOf(t, out, "aws")
	rs := tools["run_script"]
	// run_script: history counts are desktop's own, not code's.
	if rs["approved"] != float64(2) || rs["asked"] != float64(2) {
		t.Fatalf("run_script history = %v", rs)
	}
	if tools["delete_stack"]["action"] != "approve" || tools["delete_stack"]["floor"] != "approve" {
		t.Fatalf("delete_stack = %v", tools["delete_stack"])
	}
	if a := out["agents"].([]any)[1].(map[string]any); a["name"] != "desktop" || fmt.Sprint(a["shares"]) != "[code]" {
		t.Fatalf("agents = %v", out["agents"])
	}

	// A tool rule changes the decision for the whole role; inherit removes it.
	if st, out := f.do("POST", "/ui/api/rules", map[string]any{"role": "owner", "connector": "aws", "tool": "list_regions", "action": "deny"}, nil); st != 200 {
		t.Fatalf("set rule: %d %v", st, out)
	}
	_, out = f.do("GET", "/ui/api/tree?agent=code", nil, nil)
	if lr := toolsOf(t, out, "aws")["list_regions"]; lr["action"] != "deny" || lr["rule"] != "deny" {
		t.Fatalf("after rule: %v", lr)
	}
	// Allow can't loosen a floor.
	f.do("POST", "/ui/api/rules", map[string]any{"role": "owner", "connector": "aws", "tool": "*", "action": "allow"}, nil)
	_, out = f.do("GET", "/ui/api/tree?agent=desktop", nil, nil)
	if ds := toolsOf(t, out, "aws")["delete_stack"]; ds["action"] != "approve" {
		t.Fatalf("floor loosened: %v", ds)
	}
	f.do("POST", "/ui/api/rules", map[string]any{"role": "owner", "connector": "aws", "tool": "list_regions", "action": ""}, nil)
	if rules := f.b.Config().Roles["owner"].Rules; len(rules) != 1 || rules[0].Match != "aws/*" {
		t.Fatalf("rules = %+v", rules)
	}

	for _, bad := range []map[string]any{
		{"role": "ghost", "connector": "aws", "tool": "x", "action": "allow"},
		{"role": "owner", "connector": "ghost", "tool": "x", "action": "allow"},
		{"role": "owner", "connector": "aws", "tool": "a*", "action": "allow"},
		{"role": "owner", "connector": "aws", "tool": "x", "action": "maybe"},
	} {
		if st, _ := f.do("POST", "/ui/api/rules", bad, nil); st == 200 {
			t.Errorf("accepted %v", bad)
		}
	}
	if st, out := f.do("POST", "/ui/api/tree/aws/load?agent=desktop", nil, nil); st != 200 || out["tools"] != float64(3) {
		t.Fatalf("load: %d %v", st, out)
	}
	if st, _ := f.do("POST", "/ui/api/tree/fake/load", nil, nil); st != http.StatusBadGateway {
		t.Fatalf("failed load: %d", st)
	}
	// The viewer sees no aws.
	_, out = f.do("GET", "/ui/api/tree?agent=lan", nil, nil)
	for _, c := range out["connectors"].([]any) {
		if c.(map[string]any)["name"] == "aws" {
			t.Fatal("lan sees aws")
		}
	}
}

func TestApproveAlwaysAllow(t *testing.T) {
	f := newFixture(t, treeBase)
	f.signIn()
	e := f.b.q.Submit(approval.Plan{Kind: "tool.call", Agent: "desktop", Connector: "aws", Tool: "run_script",
		Summary: "x", Channels: []config.Channel{config.ChanDashboard}})
	if st, out := f.do("POST", "/ui/api/approvals/"+e.ID, map[string]any{"approve": true, "always": true}, nil); st != 200 {
		t.Fatalf("always: %d %v", st, out)
	}
	if got, _ := f.b.q.Get(e.ID); got.Status != approval.Approved {
		t.Fatalf("status = %v", got.Status)
	}
	rules := f.b.Config().Roles["owner"].Rules
	if len(rules) != 1 || rules[0] != (config.Rule{Match: "aws/run_script", Action: config.Allow}) {
		t.Fatalf("rules = %+v", rules)
	}
	// Always with a deny makes no sense.
	e = f.b.q.Submit(approval.Plan{Kind: "tool.call", Agent: "desktop", Connector: "aws", Tool: "x",
		Summary: "x", Channels: []config.Channel{config.ChanDashboard}})
	if st, _ := f.do("POST", "/ui/api/approvals/"+e.ID, map[string]any{"approve": false, "always": true}, nil); st != http.StatusForbidden {
		t.Fatalf("deny+always: %d", st)
	}
}

func TestClientConfig(t *testing.T) {
	f := newFixture(t, treeBase)
	f.signIn()
	st, out := f.do("GET", "/ui/api/agents/desktop/client-config?harness=codex", nil, nil)
	if st != 200 {
		t.Fatalf("codex: %d %v", st, out)
	}
	sn := out["snippet"].(map[string]any)
	if sn["format"] != "toml" || !strings.Contains(sn["text"].(string), "'--agent', 'desktop'") {
		t.Fatalf("snippet = %v", sn)
	}
	if st, _ := f.do("GET", "/ui/api/agents/desktop/client-config?harness=claude-desktop&http=1", nil, nil); st != http.StatusBadRequest {
		t.Fatalf("desktop over http: %d", st)
	}
	if st, _ := f.do("GET", "/ui/api/agents/ghost/client-config?harness=codex", nil, nil); st != http.StatusNotFound {
		t.Fatalf("unknown agent: %d", st)
	}
	if _, out := f.do("GET", "/ui/api/agents/desktop/client-config", nil, nil); len(out["harnesses"].([]any)) < 7 {
		t.Fatalf("harnesses = %v", out)
	}
}

func TestToolTreeByRole(t *testing.T) {
	f := newFixture(t, treeBase)
	f.b.tools = map[string]gateway.ToolList{
		"aws":  {Tools: []gateway.ToolMeta{{Name: "run_script"}, {Name: "list_regions"}}},
		"fake": {Tools: []gateway.ToolMeta{{Name: "get_echo"}}},
	}
	os.WriteFile(filepath.Join(filepath.Dir(f.b.path), "audit.jsonl"), []byte(
		`{"ts":"2026-11-04T01:00:00Z","kind":"tool_call","agent":"desktop","connector":"aws","tool":"run_script","decision":"approve","detail":"approved"}
{"ts":"2026-11-04T03:00:00Z","kind":"tool_call","agent":"code","connector":"aws","tool":"run_script","decision":"approve","detail":"approved"}
`), 0o600)
	f.signIn()

	st, out := f.do("GET", "/ui/api/tree?role=owner", nil, nil)
	if st != 200 || out["role"] != "owner" {
		t.Fatalf("tree by role: %d %v", st, out)
	}
	// History combines every agent using the role (desktop + code).
	rs := toolsOf(t, out, "aws")["run_script"]
	if rs["asked"] != float64(2) || rs["approved"] != float64(2) {
		t.Fatalf("owner run_script history = %v", rs)
	}
	// A role with no agents (anonymous) still returns cleanly with empty connectors.
	st, out = f.do("GET", "/ui/api/tree?role=anonymous", nil, nil)
	if st != 200 || out["role"] != "anonymous" || len(out["connectors"].([]any)) != 0 {
		t.Fatalf("anonymous tree: %d %v", st, out)
	}
}

func TestProfilePluginLinkAndPolicies(t *testing.T) {
	f := newFixture(t, `agents:
  desktop: {role: owner}
  lan: {role: viewer}
roles:
  owner:
    connectors: ["*"]
    classes: {read: allow}
    profiles: {status: allow, logs: allow, start: approve, stop: allow}
  viewer:
    connectors: ["fake"]
    classes: {read: allow}
    profiles: {status: allow}
connectors:
  comfy: {command: comfy-mcp.exe}
  fake: {command: fake.exe}
profiles:
  comfy-main:
    command: python.exe
    connector: comfy
audit: {path: audit.jsonl}
`)
	f.signIn()

	// viewer cannot see comfy, so comfy-main is blocked by plugin even with profiles.status: allow.
	st, out := f.do("GET", "/ui/api/tree?role=viewer", nil, nil)
	if st != 200 {
		t.Fatalf("viewer tree: %d %v", st, out)
	}
	vp := out["profiles"].([]any)[0].(map[string]any)
	if vp["visible"] != false || vp["blocked_by_plugin"] != true {
		t.Fatalf("viewer linked profile = %v", vp)
	}
	if st, _ := f.do("POST", "/ui/api/roles/viewer/profile", map[string]any{"profile": "comfy-main", "visible": true}, nil); st != http.StatusConflict {
		t.Errorf("enabling blocked profile on viewer: %d, want 409", st)
	}

	// owner sees comfy-main, can hide and re-show it, and set per-action rules.
	_, out = f.do("GET", "/ui/api/tree?role=owner", nil, nil)
	op := out["profiles"].([]any)[0].(map[string]any)
	if op["visible"] != true || op["blocked_by_plugin"] != nil {
		t.Fatalf("owner linked profile = %v", op)
	}
	if st, _ := f.do("POST", "/ui/api/roles/owner/profile", map[string]any{"profile": "comfy-main", "visible": false}, nil); st != 200 {
		t.Fatalf("hide profile: %d", st)
	}
	_, out = f.do("GET", "/ui/api/tree?role=owner", nil, nil)
	if out["profiles"].([]any)[0].(map[string]any)["visible"] != false {
		t.Fatalf("profile still visible after hide")
	}
	if st, _ := f.do("POST", "/ui/api/roles/owner/profile", map[string]any{"profile": "comfy-main", "visible": true}, nil); st != 200 {
		t.Fatalf("re-show profile: %d", st)
	}
	if st, out := f.do("POST", "/ui/api/rules", map[string]any{"role": "owner", "profile": "comfy-main", "tool": "start", "action": "allow"}, nil); st != 200 {
		t.Fatalf("set profile action rule: %d %v", st, out)
	}
	_, out = f.do("GET", "/ui/api/tree?role=owner", nil, nil)
	actions := out["profiles"].([]any)[0].(map[string]any)["actions"].([]any)
	var startAct map[string]any
	for _, a := range actions {
		if m := a.(map[string]any); m["name"] == "start" {
			startAct = m
		}
	}
	if startAct["action"] != "allow" || startAct["rule"] != "allow" {
		t.Fatalf("start action after rule = %v", startAct)
	}

	// Renaming connector comfy -> comfyui updates the profile link automatically.
	if st, out := f.do("POST", "/ui/api/connectors/comfy/rename", map[string]string{"name": "comfyui"}, nil); st != 200 {
		t.Fatalf("rename comfy: %d %v", st, out)
	}
	if got := f.b.Config().Profiles["comfy-main"].Connector; got != "comfyui" {
		t.Fatalf("profile connector after rename = %q, want comfyui", got)
	}
}

func TestTemplatePolicies(t *testing.T) {
	f := newFixture(t, `agents:
  desktop: {role: owner}
roles:
  owner:
    connectors: ["*"]
    classes: {read: allow, write: approve, exec: approve}
connectors:
  aws-shared: {command: aws.exe, group: AWS}
  aws-admin: {command: aws.exe, group: AWS}
  other: {command: other.exe}
audit: {path: audit.jsonl}
`)
	f.b.tools = map[string]gateway.ToolList{
		"aws-shared": {Tools: []gateway.ToolMeta{{Name: "run_script"}, {Name: "list_regions"}}},
		"aws-admin":  {Tools: []gateway.ToolMeta{{Name: "run_script"}, {Name: "list_regions"}}},
		"other":      {Tools: []gateway.ToolMeta{{Name: "run_script"}}},
	}
	f.signIn()

	// Assign template "aws" to both AWS connectors via POST /ui/api/templates.
	if st, out := f.do("POST", "/ui/api/templates", map[string]any{
		"names":    []string{"aws-shared", "aws-admin"},
		"template": "aws",
	}, nil); st != 200 {
		t.Fatalf("set template: %d %v", st, out)
	}

	// GET /ui/api/tree?role=owner returns the "aws" template with the union of tools.
	st, out := f.do("GET", "/ui/api/tree?role=owner", nil, nil)
	if st != 200 {
		t.Fatalf("tree: %d %v", st, out)
	}
	tmpls, _ := out["templates"].([]any)
	if len(tmpls) != 1 || tmpls[0].(map[string]any)["name"] != "aws" {
		t.Fatalf("templates = %v", out["templates"])
	}
	if connectorOf(out, "aws-shared")["template"] != "aws" || connectorOf(out, "aws-admin")["template"] != "aws" {
		t.Fatalf("connectors missing template: %v", out["connectors"])
	}

	// Setting template:aws/run_script -> allow applies to both aws-shared and aws-admin, not other.
	if st, out := f.do("POST", "/ui/api/rules", map[string]any{
		"role": "owner", "template": "aws", "tool": "run_script", "action": "allow",
	}, nil); st != 200 {
		t.Fatalf("set template rule: %d %v", st, out)
	}
	_, out = f.do("GET", "/ui/api/tree?role=owner", nil, nil)
	if got := toolsOf(t, out, "aws-shared")["run_script"]["action"]; got != "allow" {
		t.Fatalf("aws-shared run_script = %v, want allow", got)
	}
	if got := toolsOf(t, out, "aws-admin")["run_script"]["action"]; got != "allow" {
		t.Fatalf("aws-admin run_script = %v, want allow", got)
	}
	if got := toolsOf(t, out, "other")["run_script"]["action"]; got != "approve" {
		t.Fatalf("other run_script = %v, want approve", got)
	}

	// A per-plugin rule on aws-admin overrides the template rule for aws-admin only.
	if st, out := f.do("POST", "/ui/api/rules", map[string]any{
		"role": "owner", "connector": "aws-admin", "tool": "run_script", "action": "deny",
	}, nil); st != 200 {
		t.Fatalf("set connector override: %d %v", st, out)
	}
	_, out = f.do("GET", "/ui/api/tree?role=owner", nil, nil)
	if got := toolsOf(t, out, "aws-admin")["run_script"]["action"]; got != "deny" {
		t.Fatalf("aws-admin run_script after override = %v, want deny", got)
	}
	if got := toolsOf(t, out, "aws-shared")["run_script"]["action"]; got != "allow" {
		t.Fatalf("aws-shared run_script after aws-admin override = %v, want allow", got)
	}
}
