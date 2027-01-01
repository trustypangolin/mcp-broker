package policy

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/trustypangolin/mcp-broker/internal/config"
)

// Tool names below are real ones from the servers in examples/broker.yaml.
func TestClassifyName(t *testing.T) {
	cases := map[string]config.Class{
		"imap_get_latest_emails":         config.Read,
		"imap_search_emails":             config.Read,
		"imap_bulk_delete_by_search":     config.Destructive,
		"imap_send_email":                config.External,
		"imap_reply_to_email":            config.External,
		"imap_upload_file":               config.External,
		"imap_add_account":               config.Write,
		"sieve_put_script":               config.Write,
		"sieve_check_script":             config.Read,
		"get_range_values":               config.Read,
		"set_cell_formula":               config.Write,
		"find_replace":                   config.Write, // find is read, replace is not
		"delete_worksheet":               config.Destructive,
		"clear_conditional_format_rules": config.Destructive,
		"get-tab-web-content":            config.Read,
		"close-browser-tabs":             config.Destructive,
		"capture-tab-screenshot":         config.Read,
		"word_live_take_snapshot":        config.Write, // no known verb
		"word_live_snapshot_status":      config.Read,
		"unprotect_document":             config.Destructive,
		"install_node":                   config.Exec,
		"launch_comfyui":                 config.Exec,
		"export_slide_to_image":          config.Write,
		"listOpenTabs":                   config.Read,
		"deleteAllTabs":                  config.Destructive,
	}
	for name, want := range cases {
		if got := classifyName(name); got != want {
			t.Errorf("classifyName(%q) = %s, want %s", name, got, want)
		}
	}
}

// Code execution and payments must not land in write, which owner allows without asking.
// The second half pins names whose class must not move with these verbs.
func TestClassifyNameExecAndSpend(t *testing.T) {
	cases := []struct {
		name string
		want config.Class
	}{
		{"run_script", config.Exec},
		{"run_code", config.Exec},
		{"run_python", config.Exec},
		{"runShellCommand", config.Exec},
		{"run_js", config.Exec},
		{"bash", config.Exec},
		{"terminal", config.Exec},
		{"powershell_invoke", config.Exec},
		{"evaluate", config.Exec},
		{"browser_evaluate", config.Exec},
		{"pay_invoice", config.Spend},
		{"create_payment", config.Spend},
		{"transfer_funds", config.Spend},
		{"purchase_credits", config.Spend},
		{"buy_domain", config.Spend},
		{"charge_card", config.Spend},
		{"refund_order", config.Spend},
		{"checkout_cart", config.Spend},
		{"payment", config.Spend},
		{"get_transfer_status", config.Spend}, // strictest non-read verb wins

		{"run_query", config.Write},
		{"run_report", config.Write},
		{"run_tests", config.Write},
		{"git_checkout", config.Write},
		{"checkout_branch", config.Write},
		{"list_payments", config.Read},
		{"get_payment_status", config.Read},
		{"refresh_data", config.Write}, // "sh" is a whole token only
		{"imap_send_email", config.External},
		{"set_cell_formula", config.Write},
		{"export_slide_to_image", config.Write},
		{"get_range_values", config.Read},
		{"delete_worksheet", config.Destructive},
		{"install_node", config.Exec},
	}
	for _, c := range cases {
		if got := classifyName(c.name); got != c.want {
			t.Errorf("classifyName(%q) = %s, want %s", c.name, got, c.want)
		}
	}
}

func TestClassifyOverridesAndAnnotations(t *testing.T) {
	yes, no := true, false
	cn := config.Connector{ToolClasses: map[string]config.Class{"partner_generate": config.Spend, "imap_check_spam": config.Read}}

	if Classify(cn, "partner_generate", Annotations{}) != config.Spend {
		t.Error("override ignored")
	}
	// The override is authoritative even against an annotation.
	if Classify(cn, "imap_check_spam", Annotations{DestructiveHint: &yes}) != config.Read {
		t.Error("override should beat annotation")
	}
	// Annotations can raise a class...
	if Classify(cn, "get_thing", Annotations{DestructiveHint: &yes}) != config.Destructive {
		t.Error("destructiveHint should raise read to destructive")
	}
	// ...but never lower one.
	if Classify(cn, "delete_thing", Annotations{DestructiveHint: &no}) != config.Destructive {
		t.Error("destructiveHint=false must not lower delete_*")
	}
	if Classify(cn, "imap_send_email", Annotations{DestructiveHint: &yes}) != config.External {
		t.Error("annotation must not lower external to destructive")
	}
}

func loadExample(t *testing.T) *config.Config {
	t.Helper()
	cfg, err := config.Load(filepath.Join("..", "..", "examples", "broker.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Profiles["comfyui"] = config.Profile{Command: "python"}
	return cfg
}

// TestDefaultPolicy pins the default role table in docs/PERMISSIONS.md.
func TestDefaultPolicy(t *testing.T) {
	e := New(loadExample(t))
	cases := []struct {
		agent, connector, tool string
		want                   config.Action
	}{
		// owner
		{"claude-desktop", "imap", "imap_search_emails", config.Allow},
		{"claude-desktop", "imap", "imap_send_email", config.Approve},
		{"claude-desktop", "imap", "imap_bulk_delete", config.Approve},
		{"claude-desktop", "imap", "imap_add_account", config.Approve},  // floor
		{"claude-desktop", "sieve", "sieve_put_script", config.Approve}, // floor over write:allow
		{"claude-desktop", "sieve", "sieve_activate_script", config.Approve},
		{"claude-desktop", "sieve", "sieve_deactivate_scripts", config.Approve},
		{"claude-desktop", "sieve", "sieve_list_scripts", config.Allow},
		{"claude-code", "excel-live", "set_range_values", config.Allow},
		{"claude-code", "comfy", "partner_generate", config.Approve},
		{"claude-code", "comfy", "run_workflow", config.Allow},
		{"claude-code", "word-live", "add_digital_signature", config.Approve}, // floor
		{"claude-code", "strapi", "anything_get", config.Allow},

		// coder
		{"vscode", "excel-live", "set_range_values", config.Allow},
		{"vscode", "excel-live", "delete_worksheet", config.Approve},
		{"vscode", "browser-control", "get-tab-web-content", config.Allow},
		{"vscode", "browser-control", "get-recent-browser-history", config.Approve}, // role rule
		{"vscode", "comfy", "partner_generate", config.Deny},
		{"vscode", "comfy", "install_node", config.Approve},
		{"vscode", "comfy", "run_workflow", config.Allow},
		{"vscode", "imap", "imap_search_emails", config.Deny}, // not granted

		// sandbox
		{"wsl", "excel-live", "get_range_values", config.Allow},
		{"wsl", "excel-live", "set_range_values", config.Approve},
		{"wslc", "comfy", "install_node", config.Deny},
		{"wslc", "browser-control", "get-tab-web-content", config.Deny},
		{"wslc", "word-live", "word_live_get_text", config.Allow},

		// viewer
		{"lan", "excel-live", "get_range_values", config.Allow},
		{"lan", "excel-live", "set_range_values", config.Deny},
		{"lan", "browser-control", "get-tab-web-content", config.Deny}, // role rule
		{"lan", "sieve", "sieve_list_scripts", config.Deny},

		// unidentified
		{"", "excel-live", "get_range_values", config.Deny},
		{"nobody", "excel-live", "get_range_values", config.Deny},
	}
	for _, c := range cases {
		d := e.Tool(c.agent, c.connector, c.tool, Annotations{})
		if d.Action != c.want {
			t.Errorf("%s %s/%s = %s (%s), want %s", c.agent, c.connector, c.tool, d.Action, d.Reason, c.want)
		}
	}
}

func TestInvisibleConnectors(t *testing.T) {
	e := New(loadExample(t))
	d := e.Tool("vscode", "imap", "imap_search_emails", Annotations{})
	if d.Visible {
		t.Error("ungranted connector must be invisible")
	}
	got := strings.Join(e.VisibleConnectors("wsl"), ",")
	if got != "comfy,excel-live,powerpoint-live,word-live" {
		t.Errorf("wsl sees %s", got)
	}
	if len(e.VisibleConnectors("")) != 0 {
		t.Error("anonymous sees connectors")
	}
	if e.Visible("vscode", "does-not-exist") {
		t.Error("unknown connector visible")
	}
}

func TestReasonTrail(t *testing.T) {
	e := New(loadExample(t))
	d := e.Tool("claude-desktop", "sieve", "sieve_put_script", Annotations{})
	if !strings.Contains(d.Reason, "class write → allow") || !strings.Contains(d.Reason, "floor sieve/sieve_put_script → approve") {
		t.Errorf("reason = %q", d.Reason)
	}
}

func TestProfilePolicy(t *testing.T) {
	e := New(loadExample(t))
	cases := []struct {
		agent, action string
		exposed       bool
		want          config.Action
		visible       bool
	}{
		{"claude-desktop", "start", false, config.Approve, true},
		{"claude-desktop", "stop", false, config.Allow, true},
		{"claude-desktop", "update", false, config.Approve, true},
		{"claude-desktop", "kill_foreign", false, config.Deny, true}, // not granted: guard keeps deny
		{"vscode", "start", false, config.Approve, true},
		{"vscode", "update", false, config.Deny, true},
		{"wsl", "start", false, config.Deny, true},
		{"wsl", "logs", false, config.Allow, true},
		{"", "status", false, config.Deny, false},
	}
	for _, c := range cases {
		d := e.Profile(c.agent, "comfyui", c.action, c.exposed)
		if d.Action != c.want || d.Visible != c.visible {
			t.Errorf("%s %s = %s visible=%v (%s), want %s visible=%v", c.agent, c.action, d.Action, d.Visible, d.Reason, c.want, c.visible)
		}
	}
}

func TestNetworkExposedForcesApproval(t *testing.T) {
	cfg := loadExample(t)
	owner := cfg.Roles["owner"]
	owner.Profiles["start"] = config.Allow
	owner.Profiles["kill_foreign"] = config.Allow
	cfg.Roles["owner"] = owner
	e := New(cfg)

	if d := e.Profile("claude-code", "comfyui", "start", false); d.Action != config.Allow {
		t.Fatalf("baseline start = %s", d.Action)
	}
	if d := e.Profile("claude-code", "comfyui", "start", true); d.Action != config.Approve {
		t.Errorf("exposed start = %s, want approve", d.Action)
	}
	if d := e.Profile("claude-code", "comfyui", "kill_foreign", false); d.Action != config.Approve {
		t.Errorf("kill_foreign = %s, want approve", d.Action)
	}
}

func TestChannels(t *testing.T) {
	e := New(loadExample(t))
	if ch := e.Channels("claude-desktop"); len(ch) == 0 || ch[0] != config.ChanElicitation {
		t.Errorf("owner channels = %v", ch)
	}
	for _, a := range []string{"vscode", "wsl", "wslc", "lan"} {
		for _, ch := range e.Channels(a) {
			if ch == config.ChanElicitation {
				t.Errorf("%s can approve its own calls via elicitation", a)
			}
		}
	}
	if len(e.Channels("")) != 0 {
		t.Error("anonymous has approval channels")
	}
}

// A role with a blank action is refused at load; if one gets here anyway it means deny.
func TestBlankActionDenies(t *testing.T) {
	e := New(&config.Config{
		Agents:     map[string]config.Agent{"a": {Role: "r"}},
		Connectors: map[string]config.Connector{"c": {}},
		Profiles:   map[string]config.Profile{"p": {}},
		Roles: map[string]config.Role{"r": {Connectors: []string{"*"},
			Classes: map[string]config.Action{"destructive": ""}, Profiles: map[string]config.Action{"start": ""}}},
	})
	if d := e.Tool("a", "c", "delete_thing", Annotations{}); d.Action != config.Deny {
		t.Errorf("tool: %+v", d)
	}
	if d := e.Profile("a", "p", "start", false); d.Action != config.Deny {
		t.Errorf("profile: %+v", d)
	}
}

// A template rule and a wildcard rule combine to the stricter; only a rule naming the
// connector overrides its template.
func TestTemplateRulesAndWildcards(t *testing.T) {
	rule := func(m string, a config.Action) config.Rule { return config.Rule{Match: m, Action: a} }
	for _, c := range []struct {
		name       string
		rules      []config.Rule
		want, card config.Action
	}{
		{"template deny beats wildcard allow", []config.Rule{rule("*/*", config.Allow), rule("template:aws/x", config.Deny)}, config.Deny, config.Deny},
		{"wildcard deny beats template allow", []config.Rule{rule("template:aws/x", config.Allow), rule("*/*", config.Deny)}, config.Deny, config.Deny},
		{"template alone", []config.Rule{rule("template:aws/*", config.Allow)}, config.Allow, config.Allow},
		{"wildcard alone", []config.Rule{rule("*/*", config.Approve)}, config.Approve, config.Approve},
		{"connector rule overrides template", []config.Rule{rule("aws1/x", config.Allow), rule("template:aws/x", config.Deny)}, config.Allow, config.Deny},
		{"no rule", nil, config.Deny, config.Deny},
		{"case is ignored", []config.Rule{rule("*/*", config.Allow), rule("Template:AWS/x", config.Deny)}, config.Deny, config.Deny},
		{"connector rule in another case", []config.Rule{rule("AWS1/x", config.Allow), rule("template:aws/x", config.Deny)}, config.Allow, config.Deny},
		{"t* is not every template", []config.Rule{rule("t*/*", config.Deny), rule("template:aws/x", config.Allow)}, config.Allow, config.Allow},
	} {
		role := config.Role{Connectors: []string{"*"}, Rules: c.rules}
		e := New(&config.Config{Connectors: map[string]config.Connector{"aws1": {Template: "aws"}}, Roles: map[string]config.Role{"r": role}})
		if d := e.ToolForRole("r", role, "aws1", "x", Annotations{}); d.Action != c.want {
			t.Errorf("%s: call = %s (%s), want %s", c.name, d.Action, d.Reason, c.want)
		}
		if d := e.TemplateToolForRole("r", role, "aws", "x", config.Write); d.Action != c.card {
			t.Errorf("%s: template card = %s (%s), want %s", c.name, d.Action, d.Reason, c.card)
		}
	}
}

func TestTemplateFloors(t *testing.T) {
	role := config.Role{Connectors: []string{"*"}, Rules: []config.Rule{{Match: "*/*", Action: config.Allow}}}
	for match, want := range map[string]config.Action{
		"t*/*":           config.Allow, // connectors named t…, not template keys
		"*/x":            config.Deny,
		"template:aws/x": config.Deny,
		"template:gcp/x": config.Allow,
	} {
		e := New(&config.Config{Connectors: map[string]config.Connector{"aws1": {Template: "aws"}},
			Policy: config.Policy{Floors: []config.Rule{{Match: match, Action: config.Deny}}}})
		if d := e.ToolForRole("r", role, "aws1", "x", Annotations{}); d.Action != want {
			t.Errorf("floor %s: call = %s, want %s", match, d.Action, want)
		}
		if d := e.TemplateToolForRole("r", role, "aws", "x", config.Write); d.Action != want {
			t.Errorf("floor %s: template card = %s, want %s", match, d.Action, want)
		}
	}
}
