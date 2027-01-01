package dashboard

import (
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestRenameAgentRoleConnector(t *testing.T) {
	f := newFixture(t, `agents:
  vscode: {role: coder}
roles:
  coder:
    connectors: ["fake"]
    classes: {read: allow}
    rules:
      - match: "fake/write_one"
        action: approve
policy:
  floors:
    - match: "fake/delete_*"
      action: deny
connectors:
  fake: {command: fake.exe}
audit: {path: audit.jsonl}
`)
	f.signIn()

	// Create a saved token for vscode, then rename vscode -> vs-code.
	st, tok := f.do("POST", "/ui/api/agents/vscode/tokens", map[string]any{"save": true}, nil)
	if st != 200 {
		t.Fatalf("create token: %d %v", st, tok)
	}
	if st, out := f.do("POST", "/ui/api/agents/vscode/rename", map[string]string{"name": "vs-code"}, nil); st != 200 {
		t.Fatalf("rename agent: %d %v", st, out)
	}
	if _, ok := f.b.Config().Agents["vs-code"]; !ok {
		t.Fatal("renamed agent missing")
	}
	if entry, ok := f.b.tokens.Lookup(tok["token"].(string)); !ok || entry.Agent != "vs-code" {
		t.Fatalf("token lookup after rename: ok=%v entry=%+v", ok, entry)
	}
	if _, err := os.Stat(f.b.Config().AgentTokenPath("vs-code")); err != nil {
		t.Fatalf("saved token file not renamed: %v", err)
	}

	// Rename role coder -> dev and verify agent follows.
	if st, out := f.do("POST", "/ui/api/roles/coder/rename", map[string]string{"name": "dev"}, nil); st != 200 {
		t.Fatalf("rename role: %d %v", st, out)
	}
	if f.b.Config().Agents["vs-code"].Role != "dev" {
		t.Fatalf("agent role not updated: %+v", f.b.Config().Agents["vs-code"])
	}
	if st, _ := f.do("POST", "/ui/api/roles/anonymous/rename", map[string]string{"name": "guest"}, nil); st != http.StatusConflict {
		t.Errorf("renaming anonymous: %d, want 409", st)
	}

	// Rename connector fake -> mock and verify role selectors, rules, floors, and oauth file move.
	oauthDir := filepath.Join(f.b.Config().Dir, "oauth")
	os.MkdirAll(oauthDir, 0o700)
	os.WriteFile(filepath.Join(oauthDir, "fake.json"), []byte(`{"token":{}}`), 0o600)
	if st, out := f.do("POST", "/ui/api/connectors/fake/rename", map[string]string{"name": "mock"}, nil); st != 200 {
		t.Fatalf("rename connector: %d %v", st, out)
	}
	if _, ok := f.b.Config().Connectors["mock"]; !ok {
		t.Fatal("renamed connector missing")
	}
	if !slices.Equal(f.b.Config().Roles["dev"].Connectors, []string{"mock"}) {
		t.Errorf("role connectors = %v", f.b.Config().Roles["dev"].Connectors)
	}
	if r := f.b.Config().Roles["dev"].Rules; len(r) != 1 || r[0].Match != "mock/write_one" {
		t.Errorf("role rules = %+v", r)
	}
	if fl := f.b.Config().Policy.Floors; len(fl) != 1 || fl[0].Match != "mock/delete_*" {
		t.Errorf("floors = %+v", fl)
	}
	if _, err := os.Stat(filepath.Join(oauthDir, "mock.json")); err != nil {
		t.Errorf("oauth file not renamed: %v", err)
	}
	if st, _ := f.do("POST", "/ui/api/connectors/mock/rename", map[string]string{"name": "profile"}, nil); st != http.StatusBadRequest {
		t.Errorf("rename to reserved 'profile': %d, want 400", st)
	}
}
