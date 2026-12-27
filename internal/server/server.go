// Package server is the broker's HTTP front door: every request is identified (network
// gate, token, match conditions) before the MCP handler sees it, and each MCP session is
// bound to the token that opened it.
package server

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/trustypangolin/mcp-broker/internal/audit"
	"github.com/trustypangolin/mcp-broker/internal/config"
	"github.com/trustypangolin/mcp-broker/internal/gateway"
	"github.com/trustypangolin/mcp-broker/internal/identity"
	"github.com/trustypangolin/mcp-broker/internal/version"
)

// Options configures Handler.
type Options struct {
	// Identifier also supplies the current config, so a reload reaches every check.
	Identifier *identity.Identifier
	Gateway    *gateway.Gateway
	Audit      *audit.Log
	Logger     *slog.Logger
	// Admin, if set, mounts the admin API.
	Admin *AdminOptions
	// Mount, if set, adds more routes (the dashboard).
	Mount func(*http.ServeMux)
}

type identKey struct{}

// Handler returns the broker's HTTP handler: /mcp (MCP Streamable HTTP), /api/v1 (the same
// meta-tools as plain HTTP + JSON) and /healthz.
func Handler(o Options) http.Handler {
	if o.Logger == nil {
		o.Logger = slog.New(slog.DiscardHandler)
	}
	// Each agent gets its own server, offering only the meta-tools its role lets it use. The
	// handler asks for one when a session starts; identify has already named the agent.
	mcpHandler := mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server {
		id, _ := r.Context().Value(identKey{}).(identity.Identity)
		return o.Gateway.ServerFor(id.Agent)
	}, &mcp.StreamableHTTPOptions{
		SessionTimeout: time.Hour,
		Logger:         o.Logger,
		// The SDK's DNS-rebinding guard rejects loopback requests whose Host is not
		// localhost, which breaks wslc (Host: host.wslc.internal arrives on loopback). The
		// broker's own guards cover the threat: every request needs an agent token, and
		// identify refuses anything a browser sent (an Origin header).
		DisableLocalhostProtection: true,
	})
	// RequireBearerToken is the SDK's hook for binding sessions to a user: a session opened
	// by one agent's token rejects requests carrying another's.
	bound := auth.RequireBearerToken(func(ctx context.Context, _ string, _ *http.Request) (*auth.TokenInfo, error) {
		id := ctx.Value(identKey{}).(identity.Identity)
		return &auth.TokenInfo{UserID: id.Agent + "/" + id.TokenID, Extra: map[string]any{gateway.IdentityKey: id}}, nil
	}, &auth.RequireBearerTokenOptions{AllowMissingExpiration: true})(mcpHandler)

	g := &gate{o: o, refusals: map[string]time.Time{}}
	mux := http.NewServeMux()
	mux.Handle("/mcp", g.identify(g.mcpOn(bound)))
	mux.HandleFunc("/healthz", g.health)
	g.mountAPI(mux)
	if o.Admin != nil {
		MountAdmin(mux, *o.Admin)
	}
	if o.Mount != nil {
		o.Mount(mux)
	}
	return mux
}

type gate struct {
	o Options

	mu       sync.Mutex
	refusals map[string]time.Time // source+reason → last audited, to keep a retry loop from flooding the log
}

func addrs(r *http.Request) (remote, local netip.AddrPort, ok bool) {
	remote, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil {
		return remote, local, false
	}
	la, _ := r.Context().Value(http.LocalAddrContextKey).(net.Addr)
	if la == nil {
		return remote, local, false
	}
	local, err = netip.ParseAddrPort(la.String())
	return remote, local, err == nil
}

func (g *gate) identify(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		remote, local, ok := addrs(r)
		if !ok {
			http.Error(w, "cannot determine connection addresses", http.StatusInternalServerError)
			return
		}
		if r.Header.Get("Origin") != "" {
			// MCP clients do not send Origin; browsers always do on cross-origin requests. The
			// header is the sender's to choose, so it is logged but not what tells refusals apart.
			src := remote.Addr().Unmap()
			if !config.ContainsAddr(g.o.Identifier.Config().Server.AllowedSources, src) {
				g.refused(src, "source", "source "+src.String()+" not in server.allowed_sources")
				http.Error(w, "source not allowed", http.StatusForbidden)
				return
			}
			g.refused(src, "origin", fmt.Sprintf("browser request (Origin %.200q)", r.Header.Get("Origin")))
			http.Error(w, "browser requests are not accepted", http.StatusForbidden)
			return
		}
		token := identity.BearerToken(r.Header.Get("Authorization"))
		id, err := g.o.Identifier.Identify(remote, local, token)
		if err == nil && id.Anonymous() {
			err = &identity.Error{Status: http.StatusUnauthorized, Public: "token required", Detail: "no token from " + remote.Addr().String()}
		}
		if err != nil {
			ie, _ := err.(*identity.Error)
			if ie == nil {
				ie = &identity.Error{Status: http.StatusInternalServerError, Public: "identification failed", Detail: err.Error()}
			}
			g.refused(remote.Addr(), ie.Detail, ie.Detail)
			if ie.Status == http.StatusUnauthorized {
				w.Header().Set("WWW-Authenticate", `Bearer realm="mcp-broker"`)
			}
			http.Error(w, ie.Public, ie.Status)
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), identKey{}, id)))
	})
}

// mcpOn refuses /mcp to an agent whose config says mcp: false. Its token still works on
// /api/v1, which is the point: such an agent is meant to use the HTTP API and skills.
func (g *gate) mcpOn(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, _ := r.Context().Value(identKey{}).(identity.Identity)
		if a, ok := g.o.Identifier.Config().Agents[id.Agent]; ok && a.MCPOff() {
			detail := "MCP is off for agent " + id.Agent
			g.refused(id.Source, detail, detail)
			http.Error(w, "MCP is turned off for agent "+id.Agent+": use the HTTP API at /api/v1 (guide: /api/v1/skill.md)", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// maxRefusals bounds the refusals remembered at once.
const maxRefusals = 4096

// refused audits a refused connection, at most once a minute for the same source and reason.
func (g *gate) refused(src netip.Addr, reason, detail string) {
	key := src.String() + "|" + reason
	g.mu.Lock()
	last, seen := g.refusals[key]
	if seen && time.Since(last) < time.Minute {
		g.mu.Unlock()
		return
	}
	if len(g.refusals) >= maxRefusals {
		maps.DeleteFunc(g.refusals, func(_ string, t time.Time) bool { return time.Since(t) >= time.Minute })
		if len(g.refusals) >= maxRefusals { // a flood from many addresses; the log has plenty of it
			g.mu.Unlock()
			return
		}
	}
	g.refusals[key] = time.Now()
	g.mu.Unlock()
	if g.o.Audit != nil {
		g.o.Audit.Write(audit.Event{Kind: audit.KindConnection, Source: src.String(), Decision: "refused", Error: detail})
	}
}

// health answers allowed sources only, without a token, so the shim and tray can tell
// whether a broker is running before they have credentials sorted out.
func (g *gate) health(w http.ResponseWriter, r *http.Request) {
	remote, _, ok := addrs(r)
	if !ok || !config.ContainsAddr(g.o.Identifier.Config().Server.AllowedSources, remote.Addr()) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"status": "ok", "version": version.Version})
}
