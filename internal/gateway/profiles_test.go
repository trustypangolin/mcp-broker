package gateway

import (
	"encoding/json"
	"net"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/trustypangolin/mcp-broker/internal/audit"
	"github.com/trustypangolin/mcp-broker/internal/config"
)

// withProfile adds a profile running the test binary as a sleeper, and profile
// permissions: owner may start with approval, coder sees no profiles.
func withProfile(networkExposed bool) func(*config.Config) {
	return func(cfg *config.Config) {
		cfg.Profiles["app"] = config.Profile{
			Description: "Sleeper", Command: os.Args[0], Env: map[string]string{"FAKEMCP_SLEEPER": "1"},
			NetworkExposed: networkExposed,
			Stop:           config.Stop{Timeout: 2 * time.Second},
			Health:         config.Health{StartTimeout: time.Minute, Interval: time.Second},
		}
		r := cfg.Roles["owner"]
		r.Profiles = map[string]config.Action{"status": config.Allow, "logs": config.Allow, "plan": config.Allow, "start": config.Approve, "stop": config.Allow}
		cfg.Roles["owner"] = r
		r = cfg.Roles["outsider"]
		r.Profiles = map[string]config.Action{"status": config.Allow, "start": config.Allow}
		cfg.Roles["outsider"] = r
	}
}

func (h *harness) profile(action string, extra map[string]any) (string, bool) {
	h.t.Helper()
	args := map[string]any{"name": "app", "action": action}
	for k, v := range extra {
		args[k] = v
	}
	return h.call("profile", args)
}

func TestProfileStartNeedsApprovalThenStops(t *testing.T) {
	h := newHarness(t, "", withProfile(false))
	out, _ := h.call("list_profiles", nil)
	if !strings.Contains(out, `"app"`) || !strings.Contains(out, `"stopped"`) {
		t.Fatalf("list_profiles = %s", out)
	}
	if out, _ := h.as("coder").call("list_profiles", nil); strings.Contains(out, "app") {
		t.Fatalf("coder sees the profile: %s", out)
	}
	if out, isErr := h.profile("status", nil); !isErr || !strings.Contains(out, "unknown profile") {
		t.Fatalf("coder status = %s", out)
	}

	h.as("owner")
	if out, _ := h.profile("plan", nil); !strings.Contains(out, "command:") || !strings.Contains(out, "FAKEMCP_SLEEPER") {
		t.Fatalf("plan = %s", out)
	}

	var asked string
	h.elicit = func(p *mcp.ElicitParams) *mcp.ElicitResult {
		asked = p.Message
		return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"approve": false}}
	}
	if out, isErr := h.profile("start", nil); !isErr || !strings.Contains(out, "not approved") {
		t.Fatalf("declined start = %s", out)
	}
	if !strings.Contains(asked, "wants to start app") || !strings.Contains(asked, "command:") {
		t.Fatalf("approval prompt did not show the plan: %q", asked)
	}
	if h.sup.Status("app").State != "stopped" {
		t.Fatal("started without approval")
	}

	h.elicit = func(*mcp.ElicitParams) *mcp.ElicitResult {
		return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"approve": true}}
	}
	out, isErr := h.profile("start", nil)
	if isErr || !strings.Contains(out, "start app") {
		t.Fatalf("approved start = %s", out)
	}
	deadline := time.Now().Add(10 * time.Second)
	for h.sup.Status("app").State != "ready" && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	out, _ = h.profile("status", nil)
	var st struct{ State string }
	json.Unmarshal([]byte(out), &st)
	if st.State != "ready" {
		t.Fatalf("status = %s", out)
	}
	if out, isErr := h.profile("start", nil); !isErr || !strings.Contains(out, "already") {
		t.Fatalf("second start = %s", out)
	}

	out, isErr = h.profile("stop", nil) // allow: no prompt
	if isErr || !strings.Contains(out, `"stopped"`) {
		t.Fatalf("stop = %s", out)
	}

	// Each profile action is logged once, after it ran, with what happened.
	var got []string
	for _, e := range h.toolCalls() {
		got = append(got, e.Action+":"+e.Outcome)
	}
	want := "status:refused plan:ran start:denied start:ran status:ran start:refused stop:ran" // the second start's plan is blocked: already running
	if strings.Join(got, " ") != want {
		t.Errorf("profile outcomes\n got %s\nwant %s", strings.Join(got, " "), want)
	}
}

func TestNetworkExposedStartAlwaysNeedsApproval(t *testing.T) {
	h := newHarness(t, "", withProfile(true))
	// outsider's role allows start outright, but the hard guard still asks.
	h.as("outsider")
	h.elicit = func(*mcp.ElicitParams) *mcp.ElicitResult { return &mcp.ElicitResult{Action: "decline"} }
	out, _ := h.profile("start", nil)
	if !strings.Contains(out, "pending_approval") {
		t.Fatalf("exposed start = %s", out)
	}
	if h.sup.Status("app").State != "stopped" {
		t.Fatal("network-exposed start went ahead without approval")
	}
}

// An agent that may not do something learns nothing about it from asking.
func TestDeniedProfileActionShowsNoDetails(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0") // a process holding the profile's port
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	h := newHarness(t, "", func(cfg *config.Config) {
		withProfile(false)(cfg)
		p := cfg.Profiles["app"]
		p.Ports = []int{l.Addr().(*net.TCPAddr).Port}
		cfg.Profiles["app"] = p
		r := cfg.Roles["coder"] // sees the profile, may do nothing with it
		r.Profiles = map[string]config.Action{"status": config.Allow}
		cfg.Roles["coder"] = r
	})
	pid := strconv.Itoa(os.Getpid())
	h.as("coder")
	for _, c := range []struct {
		action string
		extra  map[string]any
	}{{"start", nil}, {"update", nil}, {"stop", nil}, {"stop", map[string]any{"kill_foreign": true}}} {
		out, isErr := h.profile(c.action, c.extra)
		if !isErr || !strings.Contains(out, "is not allowed") || strings.Contains(out, pid) || strings.Contains(out, "command:") {
			t.Errorf("%s %v = %s", c.action, c.extra, out)
		}
	}
	for _, e := range h.toolCalls() {
		if e.Outcome != audit.OutcomeRefused || e.Decision != "deny" {
			t.Errorf("audited as %+v", e)
		}
	}
	// outsider may start but not see plans: it is told why, not the command line.
	if out, isErr := h.as("outsider").profile("start", nil); !isErr || !strings.Contains(out, "cannot start app") || strings.Contains(out, "command:") {
		t.Errorf("outsider start = %s", out)
	}
	if out, _ := h.as("owner").profile("start", nil); !strings.Contains(out, "command:") {
		t.Errorf("owner may see the plan: %s", out)
	}
}
