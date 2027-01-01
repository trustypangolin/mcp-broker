package dashboard

import (
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/trustypangolin/mcp-broker/internal/config"
)

const rolesBase = `# my broker
approvals:
  timeout: 120s   # keep this comment
  notify: [tray]
agents:
  vscode: {role: viewer}
roles:
  viewer:
    connectors: ["*", "!tag:mail"]   # everything but mail
    classes: {read: allow}
    rules:
      - {match: "excel/get_*", action: allow}
  spare: {connectors: []}
connectors:
  excel: {command: excel.exe, group: Office}
  word: {command: word.exe, group: Office}
  imap: {command: imap.exe, tags: [mail]}
audit: {path: audit.jsonl}
`

func TestRolesPage(t *testing.T) {
	f := newFixture(t, rolesBase)
	f.signIn()

	st, out := f.do("GET", "/ui/api/roles", nil, nil)
	if st != 200 {
		t.Fatalf("list roles: %d %v", st, out)
	}
	roles := out["roles"].([]any)
	var viewer map[string]any
	for _, r := range roles {
		if m := r.(map[string]any); m["name"] == "viewer" {
			viewer = m
		}
	}
	if viewer == nil || len(viewer["visible"].([]any)) != 2 || viewer["agents"].([]any)[0] != "vscode" {
		t.Fatalf("viewer role view wrong: %v", viewer)
	}

	// Untick word: the hand-written selectors stay, an exception is added.
	if st, out := f.do("PUT", "/ui/api/roles/viewer", map[string]any{"visible": []string{"excel"}, "classes": map[string]string{"read": "allow", "write": "approve"}}, nil); st != 200 {
		t.Fatalf("put role: %d %v", st, out)
	}
	r := f.b.Config().Roles["viewer"]
	if !slices.Equal(r.Connectors, []string{"*", "!tag:mail", "!word"}) || r.Classes["write"] != config.Approve || len(r.Rules) != 1 {
		t.Fatalf("role after save: %+v", r)
	}
	data, _ := os.ReadFile(f.b.path)
	if !strings.Contains(string(data), "# everything but mail") || !strings.Contains(string(data), "excel/get_*") {
		t.Errorf("save lost a comment or the rules:\n%s", data)
	}

	// The whole Office group on again for a role with nothing: a group selector.
	if st, out := f.do("PUT", "/ui/api/roles/spare", map[string]any{"visible": []string{"excel", "word"}}, nil); st != 200 {
		t.Fatalf("put spare: %d %v", st, out)
	}
	if got := f.b.Config().Roles["spare"].Connectors; !slices.Equal(got, []string{"group:Office"}) {
		t.Errorf("spare selectors %q", got)
	}

	if st, _ := f.do("PUT", "/ui/api/roles/spare?new=1", map[string]any{}, nil); st != http.StatusConflict {
		t.Errorf("creating an existing role: %d", st)
	}
	if st, _ := f.do("PUT", "/ui/api/roles/fresh?new=1", map[string]any{"visible": []string{}}, nil); st != 200 {
		t.Errorf("creating a role: %d", st)
	}
	if st, _ := f.do("PUT", "/ui/api/roles/viewer", map[string]any{"classes": map[string]string{"nope": "allow"}}, nil); st != http.StatusBadRequest {
		t.Errorf("unknown class accepted: %d", st)
	}
	if st, _ := f.do("DELETE", "/ui/api/roles/viewer", nil, nil); st != http.StatusConflict {
		t.Errorf("deleting a role in use: %d", st)
	}
	if st, _ := f.do("DELETE", "/ui/api/roles/anonymous", nil, nil); st != http.StatusNotFound && st != http.StatusConflict {
		t.Errorf("deleting anonymous: %d", st)
	}
	if st, _ := f.do("DELETE", "/ui/api/roles/fresh", nil, nil); st != 200 {
		t.Errorf("deleting an unused role: %d", st)
	}
	if _, ok := f.b.Config().Roles["fresh"]; ok {
		t.Error("fresh is still there")
	}
}

func TestApprovalSettings(t *testing.T) {
	f := newFixture(t, rolesBase)
	f.signIn()
	st, out := f.do("GET", "/ui/api/settings/approvals", nil, nil)
	if s := out["settings"].(map[string]any); st != 200 || s["timeout"] != 120.0 || s["wait"] != 25.0 || s["check_every"] != 15.0 || s["remind"] != 0.0 {
		t.Fatalf("settings: %d %v", st, out)
	}
	if st, out := f.do("PUT", "/ui/api/settings/approvals", approvalSettings{Timeout: 300, Wait: 50, CheckEvery: 20, Remind: 60}, nil); st != 200 {
		t.Fatalf("put settings: %d %v", st, out)
	}
	a := f.b.Config().Approvals
	if a.Timeout != 5*time.Minute || a.Wait != 50*time.Second || a.CheckEvery != 20*time.Second || a.Remind != time.Minute || len(a.Notify) != 1 {
		t.Errorf("approvals after save: %+v", a)
	}
	data, _ := os.ReadFile(f.b.path)
	if !strings.Contains(string(data), "timeout: 5m") || !strings.Contains(string(data), "# keep this comment") {
		t.Errorf("approvals written as:\n%s", data)
	}
	// Reminders off removes the key.
	f.do("PUT", "/ui/api/settings/approvals", approvalSettings{Timeout: 300, Wait: 50, CheckEvery: 20}, nil)
	if data, _ := os.ReadFile(f.b.path); strings.Contains(string(data), "remind") {
		t.Errorf("remind 0 left the key:\n%s", data)
	}
	if st, _ := f.do("PUT", "/ui/api/settings/approvals", approvalSettings{Timeout: 30, Wait: 10, CheckEvery: 60}, nil); st != http.StatusBadRequest {
		t.Errorf("check_every beyond the timeout accepted: %d", st)
	}
}

func TestGlobalFloors(t *testing.T) {
	f := newFixture(t, rolesBase+"policy:\n  floors:\n    - match: \"imap/imap_*account*\"\n      action: approve\n")
	f.signIn()

	st, out := f.do("GET", "/ui/api/floors", nil, nil)
	floors, _ := out["floors"].([]any)
	if st != 200 || len(floors) != 1 || floors[0].(map[string]any)["match"] != "imap/imap_*account*" {
		t.Fatalf("get floors: %d %v", st, out)
	}

	// Update and add a second floor.
	st, out = f.do("PUT", "/ui/api/floors", map[string]any{"floors": []config.Rule{
		{Match: "imap/imap_remove_account", Action: config.Approve},
		{Match: "*/*delete*", Action: config.Deny},
	}}, nil)
	if st != 200 || len(f.b.Config().Policy.Floors) != 2 || f.b.Config().Policy.Floors[1].Action != config.Deny {
		t.Fatalf("put floors: %d %v (%+v)", st, out, f.b.Config().Policy.Floors)
	}

	// Invalid patterns or actions are refused.
	for _, bad := range [][]config.Rule{
		{{Match: "no-slash", Action: config.Approve}},
		{{Match: "imap/list", Action: config.Allow}},
	} {
		if st, _ := f.do("PUT", "/ui/api/floors", map[string]any{"floors": bad}, nil); st != http.StatusBadRequest {
			t.Errorf("bad floor %+v: %d, want 400", bad, st)
		}
	}

	// Clearing all floors removes the list cleanly.
	if st, out := f.do("PUT", "/ui/api/floors", map[string]any{"floors": []config.Rule{}}, nil); st != 200 || len(f.b.Config().Policy.Floors) != 0 {
		t.Fatalf("clear floors: %d %v", st, out)
	}
}

func TestAgentAndRoleIcons(t *testing.T) {
	f := newFixture(t, rolesBase)
	f.signIn()

	// Role icon can be set without touching connectors/classes, and preserved on subsequent edits.
	if st, out := f.do("PUT", "/ui/api/roles/owner", map[string]any{"icon": "shield"}, nil); st != 200 {
		t.Fatalf("set role icon: %d %v", st, out)
	}
	if f.b.Config().Roles["owner"].Icon != "shield" {
		t.Fatalf("role icon = %q", f.b.Config().Roles["owner"].Icon)
	}
	if st, _ := f.do("PUT", "/ui/api/roles/owner", map[string]any{"classes": map[string]string{"read": "allow"}}, nil); st != 200 {
		t.Fatalf("edit role classes: %d", st)
	}
	if f.b.Config().Roles["owner"].Icon != "shield" {
		t.Fatalf("role icon lost on partial save: %q", f.b.Config().Roles["owner"].Icon)
	}
	if st, _ := f.do("PUT", "/ui/api/roles/owner", map[string]any{"icon": ""}, nil); st != 200 || f.b.Config().Roles["owner"].Icon != "" {
		t.Fatalf("clear role icon: %d (%q)", st, f.b.Config().Roles["owner"].Icon)
	}
	if st, _ := f.do("PUT", "/ui/api/roles/owner", map[string]any{"icon": "bad icon!"}, nil); st != http.StatusBadRequest {
		t.Errorf("invalid role icon accepted: %d", st)
	}

	// Agent icon round-trips through PUT and GET /ui/api/agents.
	if st, out := f.do("PUT", "/ui/api/agents/desktop", agentForm{Role: "owner", Icon: "gemini", Approvals: []string{"dashboard"}}, nil); st != 200 {
		t.Fatalf("set agent icon: %d %v", st, out)
	}
	if f.b.Config().Agents["desktop"].Icon != "gemini" {
		t.Fatalf("agent icon = %q", f.b.Config().Agents["desktop"].Icon)
	}
	_, list := f.do("GET", "/ui/api/agents", nil, nil)
	if list["agents"].([]any)[0].(map[string]any)["def"].(map[string]any)["icon"] != "gemini" {
		t.Errorf("agent list icon missing: %v", list["agents"])
	}
	if st, _ := f.do("PUT", "/ui/api/agents/desktop", agentForm{Role: "owner", Icon: "../bad"}, nil); st != http.StatusBadRequest {
		t.Errorf("invalid agent icon accepted: %d", st)
	}
}
