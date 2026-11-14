// Package dashboard is the broker's web UI at /ui: approvals and connector status from any
// allowed source (so a phone can approve), and settings (connectors, agents, tokens, raw
// config, audit) from dashboard.admin_from only. The tray's Settings window is this page.
//
// A browser signs in once, with a one-time code from the tray or `mcp-broker dashboard`, or
// by pasting the admin token; it then holds a session cookie. State-changing requests also
// need a custom header, which a cross-site form or image cannot send.
package dashboard

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/trustypangolin/mcp-broker/internal/approval"
	"github.com/trustypangolin/mcp-broker/internal/audit"
	"github.com/trustypangolin/mcp-broker/internal/config"
	"github.com/trustypangolin/mcp-broker/internal/gateway"
	"github.com/trustypangolin/mcp-broker/internal/identity"
	"github.com/trustypangolin/mcp-broker/internal/server"
	"github.com/trustypangolin/mcp-broker/internal/skillgen"
)

//go:embed web
var web embed.FS

// Backend is what the dashboard needs from the running broker.
type Backend interface {
	server.Control
	Approvals() *approval.Queue
	Tokens() *identity.Store
	AdminToken() string
	Logger() *slog.Logger
	// Tools lists a connector's tools, live or as last seen.
	Tools(connector string) gateway.ToolList
	// AgentDescription is the description list_connectors gives agents for a connector.
	AgentDescription(connector string) string
	// Discover starts a connector (agent's instance, for per_agent ones) to list its tools.
	Discover(ctx context.Context, connector, agent string) (gateway.ToolList, error)
	// BrokerContextBytes is what agent's context holds before it loads a connector.
	BrokerContextBytes(agent string) int
	// AgentSkills gathers agent's connectors for skills (starting them).
	AgentSkills(ctx context.Context, agent string, opts gateway.SkillOptions) ([]skillgen.Connector, []gateway.SkillConnector)
	// AuditLog is where admin actions are recorded; nil records nothing.
	AuditLog() *audit.Log
}

const (
	cookieName = "mcpb_ui"
	sessionTTL = 12 * time.Hour
	codeTTL    = 2 * time.Minute
	// csrfHeader must be present on every state-changing request.
	csrfHeader = "X-Mcpb"
)

// csp allows only the embedded assets. Inline style attributes are allowed for layout;
// scripts are never inline.
const csp = "default-src 'self'; style-src 'self' 'unsafe-inline'; frame-ancestors 'none'; form-action 'self'"

// Dashboard serves /ui.
type Dashboard struct {
	b   Backend
	aud *server.AdminAuditor

	mu       sync.Mutex
	sessions map[string]time.Time // id → expiry
	codes    map[string]time.Time // one-time login code → expiry
}

// New returns a Dashboard for b.
func New(b Backend) *Dashboard {
	aud := &server.AdminAuditor{Log: b.AuditLog(), Config: b.Config, Logger: b.Logger()}
	return &Dashboard{b: b, aud: aud, sessions: map[string]time.Time{}, codes: map[string]time.Time{}}
}

// signedIn records a dashboard sign-in.
func (d *Dashboard) signedIn(r *http.Request, how string) {
	d.aud.Write(audit.Event{Kind: audit.KindAdmin, Action: "login.ok", Source: server.SourceOf(r),
		Channel: server.ChanDashboard, Outcome: audit.OutcomeRan, Detail: how})
}

func randomID() string {
	b := make([]byte, 24)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// LoginCode mints a single-use code; /ui/login?code=<code> turns it into a session. The
// tray opens that URL so the admin token never appears in browser history.
func (d *Dashboard) LoginCode() string {
	c := randomID()
	d.mu.Lock()
	defer d.mu.Unlock()
	now := time.Now()
	for k, exp := range d.codes {
		if now.After(exp) {
			delete(d.codes, k)
		}
	}
	d.codes[c] = now.Add(codeTTL)
	return c
}

func (d *Dashboard) redeem(code string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	exp, ok := d.codes[code]
	delete(d.codes, code)
	return ok && time.Now().Before(exp)
}

func (d *Dashboard) newSession() string {
	id := randomID()
	d.mu.Lock()
	defer d.mu.Unlock()
	now := time.Now()
	for k, exp := range d.sessions {
		if now.After(exp) {
			delete(d.sessions, k)
		}
	}
	d.sessions[id] = now.Add(sessionTTL)
	return id
}

func (d *Dashboard) validSession(r *http.Request) bool {
	c, err := r.Cookie(cookieName)
	if err != nil {
		return false
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	exp, ok := d.sessions[c.Value]
	return ok && time.Now().Before(exp)
}

func remoteAddr(r *http.Request) (netip.Addr, bool) {
	ap, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil {
		return netip.Addr{}, false
	}
	return ap.Addr().Unmap(), true
}

// level is who may use an endpoint.
type level int

const (
	viewer level = iota // allowed_sources
	admin               // dashboard.admin_from
)

func (d *Dashboard) allowed(r *http.Request, lv level) bool {
	src, ok := remoteAddr(r)
	if !ok {
		return false
	}
	cfg := d.b.Config()
	if !config.ContainsAddr(cfg.Server.AllowedSources, src) {
		return false
	}
	return lv == viewer || config.ContainsAddr(cfg.Dashboard.AdminFrom, src)
}

// sameOrigin rejects requests a browser marked as coming from another site.
func sameOrigin(r *http.Request) bool {
	switch r.Header.Get("Sec-Fetch-Site") {
	case "", "same-origin", "none":
	default:
		return false
	}
	if o := r.Header.Get("Origin"); o != "" {
		host := strings.TrimPrefix(strings.TrimPrefix(o, "https://"), "http://")
		return host == r.Host
	}
	return true
}

// api wraps a JSON endpoint: source check, session, and CSRF header for writes.
func (d *Dashboard) api(lv level, h http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !d.allowed(r, lv) {
			jsonError(w, http.StatusForbidden, "not allowed from this address")
			return
		}
		if !d.validSession(r) {
			jsonError(w, http.StatusUnauthorized, "sign in again")
			return
		}
		if r.Method != http.MethodGet && (r.Header.Get(csrfHeader) == "" || !sameOrigin(r)) {
			jsonError(w, http.StatusForbidden, "cross-site request refused")
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		h(w, r)
	})
}

// route mounts h behind api's checks. A non-GET route names its admin audit action (or
// server.NotAudited); Wrap panics on a missing one, so no change goes unrecorded by accident.
func (d *Dashboard) route(mux *http.ServeMux, pattern string, lv level, action string, h http.HandlerFunc) {
	if !strings.HasPrefix(pattern, "GET ") {
		// The update restarts the broker, so its line is written before it runs.
		h = d.aud.Wrap(pattern, action, server.ChanDashboard, action == "broker.update", h)
	}
	mux.Handle(pattern, d.api(lv, h))
}

// Mount adds the dashboard's routes to mux.
func (d *Dashboard) Mount(mux *http.ServeMux) {
	static, _ := fs.Sub(web, "web")
	mux.Handle("GET /{$}", http.RedirectHandler("/ui/", http.StatusFound))
	mux.HandleFunc("GET /ui/{$}", d.index)
	mux.Handle("GET /ui/static/", http.StripPrefix("/ui/static/", http.FileServerFS(static)))
	mux.HandleFunc("GET /ui/login", d.loginPage)
	mux.HandleFunc("POST /ui/login", d.loginPost)
	mux.HandleFunc("POST /ui/logout", d.logout)
	mux.HandleFunc("POST /ui/api/login-code", d.loginCodeAPI)

	d.route(mux, "GET /ui/api/status", viewer, "", d.status)
	d.route(mux, "GET /ui/api/events", viewer, "", d.events)
	d.route(mux, "GET /ui/api/approvals", viewer, "", d.listApprovals)
	d.route(mux, "POST /ui/api/approvals/{id}", viewer, "approval.decide", d.decide)

	d.route(mux, "GET /ui/api/profiles", viewer, "", d.listProfiles)
	d.route(mux, "GET /ui/api/profiles/{name}/logs", viewer, "", d.profileLogs)
	d.route(mux, "GET /ui/api/profiles/{name}/plan", admin, "", d.profilePlan)
	d.route(mux, "POST /ui/api/profiles/{name}/{action}", admin, "profile.{action}", d.profileAction)
	d.route(mux, "PUT /ui/api/profiles/{name}", admin, "profile.put", d.putProfile)
	d.route(mux, "DELETE /ui/api/profiles/{name}", admin, "profile.delete", d.deleteProfile)

	d.route(mux, "POST /ui/api/reload", admin, "config.reload", d.reload)
	d.route(mux, "POST /ui/api/update", admin, "broker.update", d.applyUpdate)
	d.route(mux, "GET /ui/api/connectors", admin, "", d.listConnectors)
	d.route(mux, "PUT /ui/api/connectors/{name}", admin, "connector.put", d.putConnector)
	d.route(mux, "DELETE /ui/api/connectors/{name}", admin, "connector.delete", d.deleteConnector)
	d.route(mux, "POST /ui/api/connectors/{key}/unload", admin, "connector.unload", d.unload)
	d.route(mux, "POST /ui/api/connectors/{name}/oauth/{action}", admin, "connector.{action}", d.oauthAction)
	d.route(mux, "POST /ui/api/groups", admin, "group.set", d.setGroup)
	d.route(mux, "PUT /ui/api/groups/{name}", admin, "group.describe", d.putGroupDescription)
	d.route(mux, "POST /ui/api/import/plan", admin, server.NotAudited, d.importPlan)
	d.route(mux, "POST /ui/api/import/apply", admin, "config.import", d.importApply)
	d.route(mux, "GET /ui/api/aws", admin, "", d.listAWS)
	d.route(mux, "POST /ui/api/aws/{profile}/attach", admin, "connector.attach_aws", d.attachAWS)
	d.route(mux, "GET /ui/api/agents", admin, "", d.listAgents)
	d.route(mux, "PUT /ui/api/agents/{name}", admin, "agent.put", d.putAgent)
	d.route(mux, "DELETE /ui/api/agents/{name}", admin, "agent.delete", d.deleteAgent)
	d.route(mux, "GET /ui/api/roles", admin, "", d.listRoles)
	d.route(mux, "PUT /ui/api/roles/{name}", admin, "role.put", d.putRole)
	d.route(mux, "DELETE /ui/api/roles/{name}", admin, "role.delete", d.deleteRole)
	d.route(mux, "GET /ui/api/settings/approvals", admin, "", d.getApprovalSettings)
	d.route(mux, "PUT /ui/api/settings/approvals", admin, "settings.approvals", d.putApprovalSettings)
	d.route(mux, "POST /ui/api/agents/{name}/tokens", admin, "token.create", d.createToken)
	d.route(mux, "GET /ui/api/agents/{name}/client-config", admin, "", d.clientConfig)
	d.route(mux, "POST /ui/api/skills", admin, "skills.download", d.skills)
	d.route(mux, "GET /ui/api/skills/formats", admin, "", d.skillFormats)
	d.route(mux, "DELETE /ui/api/tokens/{id}", admin, "token.revoke", d.revokeToken)
	d.route(mux, "GET /ui/api/config", admin, "", d.getConfig)
	d.route(mux, "POST /ui/api/config/check", admin, server.NotAudited, d.checkConfig)
	d.route(mux, "PUT /ui/api/config", admin, "config.put", d.putConfig)
	d.route(mux, "GET /ui/api/audit", admin, "", d.audit)
	d.route(mux, "GET /ui/api/tree", admin, "", d.tree)
	d.route(mux, "POST /ui/api/rules", admin, "rule.set", d.setRule)
	d.route(mux, "POST /ui/api/tree/{connector}/load", admin, "connector.load", d.discover)
}

func (d *Dashboard) index(w http.ResponseWriter, r *http.Request) {
	if !d.allowed(r, viewer) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	if !d.validSession(r) {
		http.Redirect(w, r, "/ui/login", http.StatusFound)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", csp)
	b, _ := web.ReadFile("web/index.html")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Write(b)
}

func (d *Dashboard) setSession(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name: cookieName, Value: d.newSession(), Path: "/ui", MaxAge: int(sessionTTL.Seconds()),
		HttpOnly: true, SameSite: http.SameSiteStrictMode, Secure: r.TLS != nil,
	})
}

func (d *Dashboard) loginPage(w http.ResponseWriter, r *http.Request) {
	if !d.allowed(r, viewer) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	if code := r.URL.Query().Get("code"); code != "" {
		if d.redeem(code) {
			d.setSession(w, r)
			d.signedIn(r, "one-time code")
			dest := "/ui/"
			if page := r.URL.Query().Get("page"); validName.MatchString(page) {
				dest += "#" + page
			}
			http.Redirect(w, r, dest, http.StatusFound)
			return
		}
		d.aud.Failed(r, "login.failed", server.ChanDashboard, "expired or unknown one-time code")
		d.loginForm(w, "That sign-in link has expired or was already used. Open the dashboard from the tray again, or paste the admin token.")
		return
	}
	d.loginForm(w, "")
}

func (d *Dashboard) loginForm(w http.ResponseWriter, msg string) {
	b, _ := web.ReadFile("web/login.html")
	page := strings.Replace(string(b), "{{MESSAGE}}", htmlEscape(msg), 1)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", csp)
	w.Write([]byte(page))
}

func htmlEscape(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;").Replace(s)
}

func (d *Dashboard) loginPost(w http.ResponseWriter, r *http.Request) {
	if !d.allowed(r, viewer) || !sameOrigin(r) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	tok := strings.TrimSpace(r.PostFormValue("token"))
	if subtle.ConstantTimeCompare([]byte(tok), []byte(d.b.AdminToken())) != 1 {
		d.b.Logger().Warn("dashboard sign-in failed", "source", r.RemoteAddr)
		d.aud.Failed(r, "login.failed", server.ChanDashboard, "wrong admin token")
		time.Sleep(500 * time.Millisecond)
		d.loginForm(w, "That is not the admin token.")
		return
	}
	d.setSession(w, r)
	d.signedIn(r, "admin token")
	http.Redirect(w, r, "/ui/", http.StatusSeeOther)
}

func (d *Dashboard) logout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(cookieName); err == nil {
		d.mu.Lock()
		_, had := d.sessions[c.Value]
		delete(d.sessions, c.Value)
		d.mu.Unlock()
		if had {
			d.aud.Write(audit.Event{Kind: audit.KindAdmin, Action: "logout", Source: server.SourceOf(r), Channel: server.ChanDashboard, Outcome: audit.OutcomeRan})
		}
	}
	http.SetCookie(w, &http.Cookie{Name: cookieName, Path: "/ui", MaxAge: -1})
	http.Redirect(w, r, "/ui/login", http.StatusSeeOther)
}

// loginCodeAPI lets the CLI (holding the admin token) open a signed-in browser.
func (d *Dashboard) loginCodeAPI(w http.ResponseWriter, r *http.Request) {
	if !d.allowed(r, admin) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	tok := identity.BearerToken(r.Header.Get("Authorization"))
	if subtle.ConstantTimeCompare([]byte(tok), []byte(d.b.AdminToken())) != 1 {
		d.aud.Failed(r, "login.failed", server.ChannelOf(r, server.ChanAdminAPI), "wrong or missing admin token")
		http.Error(w, "admin token required", http.StatusUnauthorized)
		return
	}
	d.aud.Write(audit.Event{Kind: audit.KindAdmin, Action: "login.code_issued", Source: server.SourceOf(r),
		Channel: server.ChannelOf(r, server.ChanAdminAPI), Outcome: audit.OutcomeRan})
	writeJSON(w, map[string]string{"code": d.LoginCode()})
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

func jsonError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

func decode(r *http.Request, v any) error {
	return json.NewDecoder(http.MaxBytesReader(nil, r.Body, 1<<20)).Decode(v)
}

func (d *Dashboard) status(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, struct {
		server.Status
		Admin bool `json:"admin"`
	}{d.b.Status(), d.allowed(r, admin)})
}

func (d *Dashboard) listApprovals(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, map[string]any{"approvals": d.b.Approvals().List(r.URL.Query().Get("all") == "")})
}

func (d *Dashboard) decide(w http.ResponseWriter, r *http.Request) {
	var body struct{ Approve, Always bool }
	if err := decode(r, &body); err != nil {
		jsonError(w, http.StatusBadRequest, "bad body")
		return
	}
	// "Always allow" edits policy, so it needs the admin session, not just a viewer.
	if body.Always && (!body.Approve || !d.allowed(r, admin)) {
		jsonError(w, http.StatusForbidden, "always allow needs an approval from a signed-in admin")
		return
	}
	server.NoteAdmin(r).Action = server.DecideAction(body.Approve)
	e, err := d.b.Approvals().Decide(r.PathValue("id"), body.Approve, config.ChanDashboard)
	switch {
	case errors.Is(err, approval.ErrUnknown):
		jsonError(w, http.StatusNotFound, err.Error())
	case err != nil:
		jsonError(w, http.StatusConflict, err.Error())
	case body.Always:
		d.alwaysAllow(w, r, e)
	default:
		writeJSON(w, e)
	}
}

// events streams approval changes as server-sent events, so a phone left on the
// approvals page sees new requests immediately.
func (d *Dashboard) events(w http.ResponseWriter, r *http.Request) {
	fl, ok := w.(http.Flusher)
	if !ok {
		jsonError(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}
	ch, cancel := d.b.Approvals().Subscribe()
	defer cancel()
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Write([]byte(": hello\n\n"))
	fl.Flush()
	ping := time.NewTicker(20 * time.Second)
	defer ping.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-ping.C:
			w.Write([]byte(": ping\n\n"))
		case e, ok := <-ch:
			if !ok {
				return
			}
			b, _ := json.Marshal(e)
			w.Write([]byte("event: approval\ndata: "))
			w.Write(b)
			w.Write([]byte("\n\n"))
		}
		fl.Flush()
	}
}

func (d *Dashboard) reload(w http.ResponseWriter, _ *http.Request) {
	res, err := d.b.Reload()
	if err != nil {
		jsonError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	writeJSON(w, res)
}

// applyUpdate installs the newer release the tray found; the tray then restarts, so the
// page loses the broker for a few seconds.
func (d *Dashboard) applyUpdate(w http.ResponseWriter, _ *http.Request) {
	u, ok := d.b.(interface{ ApplyUpdate() error })
	if !ok {
		jsonError(w, http.StatusNotImplemented, "this broker can't update itself")
		return
	}
	if err := u.ApplyUpdate(); err != nil {
		jsonError(w, http.StatusConflict, err.Error())
		return
	}
	writeJSON(w, map[string]bool{"ok": true})
}

func (d *Dashboard) unload(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, map[string]bool{"unloaded": d.b.Unload(r.PathValue("key"))})
}

// signIn starts signing in to a remote connector (registering a client first when the
// server offers dynamic registration) and returns the link to open; signout forgets the
// token. Same as mcp-broker signin / signout.
func (d *Dashboard) oauthAction(w http.ResponseWriter, r *http.Request) {
	oc, ok := d.b.(server.OAuthControl)
	if !ok {
		jsonError(w, http.StatusNotImplemented, "this broker can't sign in to connectors")
		return
	}
	name := r.PathValue("name")
	switch r.PathValue("action") {
	case "signin":
		url, err := oc.SignIn(name)
		if err != nil {
			jsonError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, map[string]string{"url": url})
	case "signout":
		if err := oc.SignOut(name); err != nil {
			jsonError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, map[string]bool{"ok": true})
	default:
		jsonError(w, http.StatusNotFound, "unknown action")
	}
}
