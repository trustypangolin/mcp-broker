package config

import (
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/trustypangolin/mcp-broker/internal/redact"
)

func TestExampleConfigLoads(t *testing.T) {
	cfg, err := Load(filepath.Join("..", "..", "examples", "broker.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.Listen != "0.0.0.0:8765" {
		t.Errorf("listen = %q", cfg.Server.Listen)
	}
	if cfg.Approvals.Timeout != 120*time.Second {
		t.Errorf("timeout = %v", cfg.Approvals.Timeout)
	}
	if got := cfg.Roles["owner"].Classes["destructive"]; got != Approve {
		t.Errorf("owner destructive = %q", got)
	}
	if cfg.Connectors["comfy"].ToolClasses["partner_generate"] != Spend {
		t.Error("comfy partner_generate should be spend")
	}
	if !filepath.IsAbs(cfg.Audit.Path) {
		t.Errorf("audit path not resolved: %q", cfg.Audit.Path)
	}

	viewer := cfg.Roles["viewer"]
	if viewer.Sees("imap", cfg.Connectors["imap"]) {
		t.Error("viewer must not see mail")
	}
	if !viewer.Sees("excel-live", cfg.Connectors["excel-live"]) {
		t.Error("viewer should see excel-live")
	}
	if cfg.Roles["sandbox"].Sees("browser-control", cfg.Connectors["browser-control"]) {
		t.Error("sandbox must not see the browser")
	}
	if cfg.Roles[AnonymousRole].Sees("excel-live", Connector{}) {
		t.Error("anonymous must see nothing")
	}
}

func TestEmptyConfigDefaults(t *testing.T) {
	cfg, err := Parse(nil, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.Listen != "127.0.0.1:8765" {
		t.Errorf("default listen = %q, want loopback", cfg.Server.Listen)
	}
	if !ContainsAddr(cfg.Server.AllowedSources, netip.MustParseAddr("127.0.0.1")) ||
		ContainsAddr(cfg.Server.AllowedSources, netip.MustParseAddr("192.168.1.5")) {
		t.Error("default allowed_sources should be loopback only")
	}
	if _, ok := cfg.Roles[AnonymousRole]; !ok {
		t.Error("anonymous role missing")
	}
	if cfg.Audit.OnError != AuditRefuse {
		t.Errorf("default audit.on_error = %q, want refuse", cfg.Audit.OnError)
	}
}

func TestValidateReportsEverything(t *testing.T) {
	bad := `
server:
  listen: nope
audit:
  on_error: ignore
agents:
  anonymous: {role: owner}
  vscode: {role: missing}
roles:
  owner:
    connectors: [ghost, "tag:nothing"]
    classes: {reading: allow}
    profiles: {launch: allow}
    rules:
      - {match: notool, action: allow}
connectors:
  a: {}
  b: {command: x, url: "http://h/mcp"}
  c:
    url: http://h/mcp
    headers: {Authorization: "Bearer literal"}
  d:
    command: x
    env: {API_KEY: hunter2hunter2}
  e:
    command: x
    oauth: {client_id: abc}
  f:
    url: http://h/mcp
    oauth: {client_secret: hunter3hunter3, redirect_url: "http://localhost:1/cb"}
    headers: {Authorization: "Bearer ${T}"}
`
	_, err := Parse([]byte(bad), t.TempDir())
	if err == nil {
		t.Fatal("expected errors")
	}
	for _, want := range []string{
		"server.listen",
		`audit.on_error: "ignore" is not refuse or continue`,
		"agents.anonymous",
		`agents.vscode.role: unknown role "missing"`,
		`unknown class "reading"`,
		`unknown profile action "launch"`,
		"rules[0].match",
		"connectors.a: needs command",
		"connectors.b: set command or url",
		"connectors.c.headers.Authorization",
		"connectors.d.env.API_KEY",
		"connectors.e: oauth only applies to remote connectors",
		"connectors.f.oauth.client_secret: needs client_id",
		"connectors.f.oauth.redirect_url",
		"connectors.f: set oauth or an Authorization header",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error missing %q:\n%v", want, err)
		}
	}
	if strings.Contains(err.Error(), "hunter2") || strings.Contains(err.Error(), "hunter3") || strings.Contains(err.Error(), "literal") {
		t.Error("validation error leaked a secret value")
	}
}

func TestOAuthSettings(t *testing.T) {
	cfg, err := Parse([]byte(`
connectors:
  atlassian: {url: https://mcp.atlassian.com/v1/mcp}
  dcr: {url: https://h/mcp, oauth: {scopes: [read]}}
  xero: {url: https://h/mcp, oauth: {client_id: abc}}
  static: {url: https://h/mcp, headers: {authorization: "Bearer ${T}"}}
  local: {command: x}
`), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]struct {
		oauth, implicit bool
		client          string
	}{
		"atlassian": {true, true, ""},
		"dcr":       {true, false, ""},
		"xero":      {true, false, "abc"},
		"static":    {false, false, ""},
		"local":     {false, false, ""},
	} {
		o, implicit := cfg.Connectors[name].OAuthSettings()
		if (o != nil) != want.oauth || implicit != want.implicit || (o != nil && o.ClientID != want.client) {
			t.Errorf("%s: oauth %+v implicit %v, want %+v", name, o, implicit, want)
		}
	}
}

func TestUnknownFieldRejected(t *testing.T) {
	_, err := Parse([]byte("server:\n  lisen: 0.0.0.0:1\n"), t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "lisen") {
		t.Fatalf("typo not rejected: %v", err)
	}
}

func TestBadActionRejected(t *testing.T) {
	_, err := Parse([]byte("policy:\n  floors:\n    - {match: a/b, action: maybe}\n"), t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "maybe") {
		t.Fatalf("bad action not rejected: %v", err)
	}
}

func TestStricter(t *testing.T) {
	if Stricter(Allow, Approve) != Approve || Stricter(Deny, Allow) != Deny || Stricter(Approve, Allow) != Approve {
		t.Error("Stricter ordering wrong")
	}
}

func TestReadEnvFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), ".env")
	os.WriteFile(p, []byte("# comment\n\nexport A=1\nB = \"two words\"\nC='x=y'\n"), 0o600)
	env, err := ReadEnvFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if env["A"] != "1" || env["B"] != "two words" || env["C"] != "x=y" {
		t.Errorf("env = %v", env)
	}

	os.WriteFile(p, []byte("novalue\n"), 0o600)
	if _, err := ReadEnvFile(p); err == nil {
		t.Error("expected parse error")
	}
}

func TestExpand(t *testing.T) {
	vars := map[string]string{"V": "1.2.3", "ROOT": `G:\Ai`}
	cases := map[string]string{
		"reset --hard ${V}": "reset --hard 1.2.3",
		`${ROOT}\venv`:      `G:\Ai\venv`,
		"cost $$5":          "cost $5",
		"plain $HOME":       "plain $HOME",
		"trailing $":        "trailing $",
	}
	for in, want := range cases {
		got, err := Expand(in, vars)
		if err != nil || got != want {
			t.Errorf("Expand(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	if _, err := Expand("${MISSING}", vars); err == nil {
		t.Error("undefined variable should fail")
	}
	if _, err := Expand("${OPEN", vars); err == nil {
		t.Error("unterminated should fail")
	}
}

func TestResolveRedactsSecrets(t *testing.T) {
	dir := t.TempDir()
	envFile := filepath.Join(dir, ".env")
	os.WriteFile(envFile, []byte("FAL_KEY=fal-secret-value\nCOMFYUI_VERSION=v0.3.40\nSTRAPI_TOKEN=strapi-tok-123\n"), 0o600)

	red := redact.New()
	p := Profile{
		Command: "python",
		Args:    []string{"main.py", "--version", "${COMFYUI_VERSION}"},
		EnvFile: envFile,
		Env:     map[string]string{"VIRTUAL_ENV": `G:\venv`},
	}
	r, err := p.Resolve(red)
	if err != nil {
		t.Fatal(err)
	}
	if r.Args[2] != "v0.3.40" {
		t.Errorf("args not expanded: %v", r.Args)
	}
	keys := strings.Join(r.EnvKeys(), ",")
	if keys != "COMFYUI_VERSION,FAL_KEY (redacted),STRAPI_TOKEN (redacted),VIRTUAL_ENV" {
		t.Errorf("EnvKeys = %s", keys)
	}
	if got := red.String("error: fal-secret-value rejected"); strings.Contains(got, "fal-secret") {
		t.Errorf("secret not redacted: %q", got)
	}

	c := Connector{URL: "https://h/mcp", EnvFile: envFile, Headers: map[string]string{"Authorization": "Bearer ${STRAPI_TOKEN}"}}
	rc, err := c.Resolve(red)
	if err != nil {
		t.Fatal(err)
	}
	if rc.Headers["Authorization"] != "Bearer strapi-tok-123" {
		t.Errorf("header = %q", rc.Headers["Authorization"])
	}
	if strings.Contains(red.String("sent strapi-tok-123"), "strapi-tok") {
		t.Error("header token not redacted")
	}

	c = Connector{URL: "https://h/mcp", EnvFile: envFile, OAuth: &OAuth{ClientID: "cid", ClientSecret: "${FAL_KEY}", Scopes: []string{"read"}}}
	if rc, err = c.Resolve(red); err != nil {
		t.Fatal(err)
	}
	if rc.OAuth.ClientSecret != "fal-secret-value" || c.OAuth.ClientSecret != "${FAL_KEY}" {
		t.Errorf("oauth secret: resolved %q, config %q", rc.OAuth.ClientSecret, c.OAuth.ClientSecret)
	}
	if e := c.Entry(); e.OAuth == nil || e.OAuth.ClientID != "cid" {
		t.Error("Entry dropped oauth, so a dashboard save would lose it")
	}
}

func TestRoleSeesLastMatchWins(t *testing.T) {
	r := Role{Connectors: []string{"tag:office", "!word-live", "comfy*"}}
	office := Connector{Tags: []string{"office"}}
	if !r.Sees("excel-live", office) || r.Sees("word-live", office) || !r.Sees("comfy", Connector{}) || r.Sees("imap", Connector{Tags: []string{"mail"}}) {
		t.Error("selector evaluation wrong")
	}
}

func TestDanglingSelectorsAreWarnings(t *testing.T) {
	cfg, err := Parse([]byte(`
agents: {a: {role: r}}
roles:
  r: {connectors: [ghost, "tag:nothing", "*"]}
connectors:
  x: {command: x}
`), t.TempDir())
	if err != nil {
		t.Fatalf("a role naming a removed connector must still load: %v", err)
	}
	var got []string
	for _, i := range cfg.Check() {
		if i.Warning && i.Where == "roles.r.connectors" {
			got = append(got, i.Msg)
		}
	}
	if len(got) != 2 {
		t.Fatalf("warnings: %v", got)
	}
}

func TestGroupsAndAliases(t *testing.T) {
	cfg, err := Parse([]byte(`
agents: {a: {role: r}}
roles:
  r: {connectors: ["*"]}
groups:
  AWS: {description: One per account}
  Gone: {description: nobody here}
connectors:
  aws-x: {command: x, group: AWS, aliases: ["123456789012", BBAD], description: AWS account 123456789012}
  notes: {command: n, description: Imported from claude-code}
  bare: {command: b}
`), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Groups["AWS"].Description != "One per account" || len(cfg.Connectors["aws-x"].Aliases) != 2 {
		t.Fatalf("parsed: %+v %+v", cfg.Groups, cfg.Connectors["aws-x"])
	}
	if e := cfg.Connectors["aws-x"].Entry(); len(e.Aliases) != 2 {
		t.Error("Entry drops aliases, so a dashboard save would too")
	}
	warn := map[string]bool{}
	for _, i := range cfg.Check() {
		if i.Warning {
			warn[i.Where] = true
		}
	}
	if !warn["connectors.notes.description"] || !warn["connectors.bare.description"] || warn["connectors.aws-x.description"] || !warn["groups.Gone"] || warn["groups.AWS"] {
		t.Errorf("warnings: %v", warn)
	}

	_, err = Parse([]byte(`
groups:
  G: {description: "`+strings.Repeat("x", 301)+`"}
connectors:
  c: {command: c, aliases: [""]}
`), t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "groups.G.description") || !strings.Contains(err.Error(), "connectors.c.aliases") {
		t.Errorf("bad groups and aliases: %v", err)
	}
}

func TestStarterIsValid(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "broker.yaml")
	if err := WriteStarter(path); err != nil {
		t.Fatal(err)
	}
	if err := WriteStarter(path); err == nil {
		t.Fatal("starter overwrote an existing config")
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.Listen != "127.0.0.1:8765" || len(cfg.Agents) == 0 || len(cfg.Connectors) != 0 {
		t.Fatalf("starter: listen %s, %d agents, %d connectors", cfg.Server.Listen, len(cfg.Agents), len(cfg.Connectors))
	}
	for _, i := range cfg.Check() {
		if !i.Warning {
			t.Errorf("starter check error: %s", i)
		}
	}
}

func TestBlankActionRejected(t *testing.T) {
	_, err := Parse([]byte("roles:\n  r:\n    connectors: [\"*\"]\n    classes:\n      destructive:\n    profiles: {start: null}\n"), "")
	if err == nil || !strings.Contains(err.Error(), "roles.r.classes.destructive") || !strings.Contains(err.Error(), "roles.r.profiles.start") {
		t.Errorf("err = %v", err)
	}
}

func TestResolveReferences(t *testing.T) {
	envFile := filepath.Join(t.TempDir(), ".env")
	os.WriteFile(envFile, []byte("API_KEY=from-the-file\nCRED=plainly-named\nROOT=/srv\nRAW=pa$$word\n"), 0o600)
	red := redact.New()
	r, err := Connector{Command: "x", EnvFile: envFile, Env: map[string]string{
		"API_KEY": "${API_KEY}", // the env_file value of the same name
		"TOKEN":   "${CRED}",    // secret by its own name only
		"BASE":    "${ROOT}/app",
		"DIR":     "${BASE}/data", // a reference to a reference
	}, Args: []string{"--key=${API_KEY}", "${DIR}", "${RAW}"}}.Resolve(red)
	if err != nil {
		t.Fatal(err)
	}
	for k, want := range map[string]string{"API_KEY": "from-the-file", "TOKEN": "plainly-named", "DIR": "/srv/app/data"} {
		if r.Env[k] != want {
			t.Errorf("%s = %q, want %q", k, r.Env[k], want)
		}
	}
	if got := strings.Join(r.Args, " "); got != "--key=from-the-file /srv/app/data pa$$word" {
		t.Errorf("args = %s", got)
	}
	if got := red.String("plainly-named"); got != redact.Placeholder {
		t.Errorf("a secret from a plainly named variable is not redacted: %s", got)
	}

	if got := red.String("set ${API_KEY}"); got != "set ${API_KEY}" {
		t.Errorf("the reference itself is redacted: %s", got)
	}

	for _, env := range []map[string]string{
		{"OTHER_KEY": "${OTHER_KEY}"},   // no env_file value to stand for
		{"A": "${B}", "B": "${A}"},      // a loop
		{"A": "${B}/x", "B": "${NONE}"}, // undefined further down
	} {
		if r, err := (Connector{Command: "x", EnvFile: envFile, Env: env}).Resolve(redact.New()); err == nil {
			t.Errorf("%v resolved to %v", env, r.Env)
		}
	}
}

func TestEmptyUpdateStepRejected(t *testing.T) {
	for _, steps := range []string{"[[]]", "[[git, pull], []]", `[[""]]`} {
		_, err := Parse([]byte("profiles:\n  p: {command: x, update: "+steps+"}\n"), "")
		if err == nil || !strings.Contains(err.Error(), "profiles.p.update[") {
			t.Errorf("update %s: %v", steps, err)
		}
	}
}
