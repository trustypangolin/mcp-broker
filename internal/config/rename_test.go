package config

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

const renameSample = `# top comment
agents:
  # keep agent comment
  vscode:
    role: coder
  other:
    role: owner
roles:
  owner:
    connectors: ["*"]
    classes: {read: allow}
  coder:
    connectors: ["*", "!imap", "notes"]
    classes: {read: allow}
    rules:
      - match: "notes/write_page"
        action: approve
      - match: "notes-extra/read"
        action: allow
policy:
  floors:
    - match: "notes/delete_*"
      action: approve
    - match: "imap/imap_remove_account"
      action: deny
connectors:
  notes:
    command: notes.exe
  notes-extra:
    command: extra.exe
  imap:
    command: imap.exe
`

func TestRenameAgent(t *testing.T) {
	out, err := RenameAgent([]byte(renameSample), "vscode", "vs-code")
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := Parse(out, t.TempDir())
	if err != nil {
		t.Fatalf("parse: %v\n%s", err, out)
	}
	if _, ok := cfg.Agents["vscode"]; ok {
		t.Fatal("old agent still present")
	}
	if cfg.Agents["vs-code"].Role != "coder" {
		t.Fatalf("renamed agent = %+v", cfg.Agents["vs-code"])
	}
	if !strings.Contains(string(out), "# keep agent comment") {
		t.Errorf("lost comment:\n%s", out)
	}
	if _, err := RenameAgent([]byte(renameSample), "vscode", "other"); err == nil {
		t.Error("duplicate target accepted")
	}
}

func TestRenameRole(t *testing.T) {
	out, err := RenameRole([]byte(renameSample), "coder", "dev")
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := Parse(out, t.TempDir())
	if err != nil {
		t.Fatalf("parse: %v\n%s", err, out)
	}
	if _, ok := cfg.Roles["coder"]; ok {
		t.Fatal("old role still present")
	}
	if cfg.Agents["vscode"].Role != "dev" || cfg.Agents["other"].Role != "owner" {
		t.Fatalf("agent roles: %+v", cfg.Agents)
	}
	if len(cfg.Roles["dev"].Rules) != 2 {
		t.Fatalf("role rules lost: %+v", cfg.Roles["dev"])
	}
}

func TestRenameConnector(t *testing.T) {
	out, err := RenameConnector([]byte(renameSample), "notes", "obsidian")
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := Parse(out, t.TempDir())
	if err != nil {
		t.Fatalf("parse: %v\n%s", err, out)
	}
	if _, ok := cfg.Connectors["notes"]; ok {
		t.Fatal("old connector still present")
	}
	if cfg.Connectors["obsidian"].Command != "notes.exe" {
		t.Fatalf("renamed connector: %+v", cfg.Connectors["obsidian"])
	}
	if !slices.Equal(cfg.Roles["coder"].Connectors, []string{"*", "!imap", "obsidian"}) {
		t.Fatalf("role connectors: %v", cfg.Roles["coder"].Connectors)
	}
	if got := cfg.Roles["coder"].Rules; got[0].Match != "obsidian/write_page" || got[1].Match != "notes-extra/read" {
		t.Fatalf("role rules: %+v", got)
	}
	if got := cfg.Policy.Floors; got[0].Match != "obsidian/delete_*" || got[1].Match != "imap/imap_remove_account" {
		t.Fatalf("floors: %+v", got)
	}

	// Negated selector is rewritten too.
	out, err = RenameConnector(out, "imap", "mail")
	if err != nil {
		t.Fatal(err)
	}
	cfg, err = Parse(out, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(cfg.Roles["coder"].Connectors, []string{"*", "!mail", "obsidian"}) || cfg.Policy.Floors[1].Match != "mail/imap_remove_account" {
		t.Fatalf("imap rename: connectors=%v floors=%+v", cfg.Roles["coder"].Connectors, cfg.Policy.Floors)
	}
}

// A pattern that covers the connector under only one of its names would silently start or
// stop applying, so the rename is refused and names it.
func TestRenameConnectorRefusesMovedPatterns(t *testing.T) {
	const sample = `roles:
  r:
    connectors: ["*", %s]
    rules:
      - {match: %s, action: deny}
policy:
  floors:
    - {match: %s, action: deny}
connectors:
  imap: {command: imap.exe}
`
	for _, c := range []struct{ sel, rule, floor, want string }{
		{`"!imap*"`, `"*/x"`, `"*/y"`, `roles.r.connectors "!imap*"`},
		{`"!mail"`, `"*/x"`, `"*/y"`, `roles.r.connectors "!mail"`}, // left over from a removed connector
		{`"!other"`, `"ima?/x"`, `"*/y"`, `roles.r.rules "ima?/x"`},
		{`"!other"`, `"*/x"`, `"imap*/delete_*"`, `policy.floors "imap*/delete_*"`},
		{`"!other"`, `"*/x"`, `"mail/y"`, `policy.floors "mail/y"`},
		{`"!tag:imap"`, `"*/*delete*"`, `"imap/delete_*"`, ""},
	} {
		_, err := RenameConnector(fmt.Appendf(nil, sample, c.sel, c.rule, c.floor), "imap", "mail")
		if c.want == "" {
			if err != nil {
				t.Errorf("%+v: %v", c, err)
			}
		} else if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%+v: err = %v", c, err)
		}
	}
}
