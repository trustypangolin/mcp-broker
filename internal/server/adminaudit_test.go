package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/trustypangolin/mcp-broker/internal/audit"
	"github.com/trustypangolin/mcp-broker/internal/config"
	"github.com/trustypangolin/mcp-broker/internal/redact"
)

func auditorFor(t *testing.T) (*AdminAuditor, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	l, err := audit.Open(path, redact.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	cfg := &config.Config{Audit: config.Audit{OnError: config.AuditRefuse}}
	return &AdminAuditor{Log: l, Config: func() *config.Config { return cfg }}, path
}

func lastAdmin(t *testing.T, path string) audit.Event {
	t.Helper()
	data, _ := os.ReadFile(path)
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	var e audit.Event
	json.Unmarshal([]byte(lines[len(lines)-1]), &e)
	return e
}

// serve runs one request through a route wrapped like MountAdmin does it.
func serve(a *AdminAuditor, pattern, action, path string, hdr map[string]string, h http.HandlerFunc) {
	mux := http.NewServeMux()
	mux.Handle(pattern, a.Wrap(pattern, action, ChanAdminAPI, false, h))
	method, _, _ := strings.Cut(pattern, " ")
	req := httptest.NewRequest(method, path, nil)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	mux.ServeHTTP(httptest.NewRecorder(), req)
}

func TestAdminActionNames(t *testing.T) {
	a, path := auditorFor(t)
	ok := func(http.ResponseWriter, *http.Request) {}
	for _, c := range []struct{ path, action, target string }{
		{"/p/app/start", "profile.start", "app"},
		{"/p/app/delete", "profile.other", "app"}, // not a profile action: not recorded as one
		{"/p/app/Start", "profile.other", "app"},
	} {
		serve(a, "POST /p/{name}/{action}", "profile.{action}", c.path, nil, ok)
		if e := lastAdmin(t, path); e.Action != c.action || e.Target != c.target {
			t.Errorf("%s: %s %s, want %s %s", c.path, e.Action, e.Target, c.action, c.target)
		}
	}
}

// The CLI label needs a bearer token: a browser session sending the header stays dashboard.
func TestChannelNeedsBearer(t *testing.T) {
	r := httptest.NewRequest("POST", "/x", nil)
	r.Header.Set(ClientHeader, ChanCLI)
	if got := ChannelOf(r, ChanDashboard); got != ChanDashboard {
		t.Errorf("header alone: %s", got)
	}
	r.Header.Set("Authorization", "Bearer t")
	if got := ChannelOf(r, ChanDashboard); got != ChanCLI {
		t.Errorf("with bearer: %s", got)
	}
}

// continue lets changes through while the log fails, and still reopens it afterwards.
func TestAdminContinueReopens(t *testing.T) {
	a, path := auditorFor(t)
	a.Config().Audit.OnError = config.AuditContinue
	a.Log.Close()
	os.Remove(path)
	os.Mkdir(path, 0o700)
	ran := 0
	h := func(http.ResponseWriter, *http.Request) { ran++ }
	serve(a, "POST /r", "config.reload", "/r", nil, h)
	if ran != 1 {
		t.Fatal("continue refused the change")
	}
	os.Remove(path)
	serve(a, "POST /r", "config.reload", "/r", nil, h)
	data, _ := os.ReadFile(path)
	if ran != 2 || !strings.Contains(string(data), "audit log reopened") || lastAdmin(t, path).Action != "config.reload" {
		t.Errorf("after recovery: ran %d, log:\n%s", ran, data)
	}
}

// One request can't write a line long enough to push history out of the dashboard's view.
func TestAdminFieldsClipped(t *testing.T) {
	a, path := auditorFor(t)
	big := strings.Repeat("é", 100_000)
	serve(a, "POST /g", "group.set", "/g", nil, func(_ http.ResponseWriter, r *http.Request) {
		n := NoteAdmin(r)
		n.Target, n.Detail = big, big
	})
	e := lastAdmin(t, path)
	if len(e.Target) > maxField || len(e.Detail) > maxField || !strings.HasSuffix(e.Detail, "…") {
		t.Errorf("target %d bytes, detail %d bytes", len(e.Target), len(e.Detail))
	}
	if !utf8.ValidString(e.Detail) || !utf8.ValidString(e.Target) {
		t.Error("clipping split a character")
	}
}
