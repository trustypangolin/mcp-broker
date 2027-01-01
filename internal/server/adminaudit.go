package server

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/trustypangolin/mcp-broker/internal/audit"
	"github.com/trustypangolin/mcp-broker/internal/config"
)

// Admin audit channels: where a change came from.
const (
	ChanDashboard = "dashboard"
	ChanAdminAPI  = "admin-api"
	ChanCLI       = "cli"
	ChanTray      = "tray"
)

// ClientHeader is sent by the mcp-broker CLI so its requests are recorded as channel cli.
// It is self-reported, but only on requests that already hold the admin token.
const ClientHeader = "X-Mcpb-Client"

// NotAudited marks a non-GET route that changes nothing (a dry run or a check), so it
// writes no admin line. Every other non-GET route must name an action.
const NotAudited = "-"

// AdminNote lets a handler refine the line its route's wrapper writes: a target found in
// the request body, a more precise action, or a short detail. Never secrets or bodies.
type AdminNote struct{ Action, Target, Detail string }

type noteKey struct{}

// NoteAdmin returns the request's note. Outside an audited route it returns a throwaway.
func NoteAdmin(r *http.Request) *AdminNote {
	if n, ok := r.Context().Value(noteKey{}).(*AdminNote); ok {
		return n
	}
	return &AdminNote{}
}

// AdminAuditor writes one admin line per request to an audited route.
type AdminAuditor struct {
	Log    *audit.Log
	Config func() *config.Config
	Logger *slog.Logger
	// Actor names who sent an audited request, when that is known; nil means never.
	Actor func(*http.Request) string

	mu     sync.Mutex
	failed map[string]time.Time // source|action → last failed sign-in recorded
}

// Wrap records a request to h as action, which may name path values in braces
// ("profile.{action}"). before writes the line before h runs, for a handler that may not
// return (an update restarts the broker). With audit.on_error refuse, the request is
// refused while the log can't be written, so no change goes unrecorded.
func (a *AdminAuditor) Wrap(pattern, action, channel string, before bool, h http.HandlerFunc) http.HandlerFunc {
	if action == "" {
		panic("admin route " + pattern + " has no audit action; use NotAudited for one that changes nothing")
	}
	if action == NotAudited {
		return h
	}
	return func(w http.ResponseWriter, r *http.Request) {
		// Ready reopens a failed log in both modes; only refuse turns the request away.
		if a.Log != nil {
			if err := a.Log.Ready(); err != nil && a.Config().Audit.OnError != config.AuditContinue {
				a.logger().Error("admin action refused: audit log can't be written", "action", action, "err", err)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusServiceUnavailable)
				json.NewEncoder(w).Encode(map[string]string{"error": "the audit log can't be written, so changes are refused until it can: " + err.Error()})
				return
			}
		}
		note := &AdminNote{}
		r = r.WithContext(context.WithValue(r.Context(), noteKey{}, note))
		ev := audit.Event{Kind: audit.KindAdmin, Action: expand(action, r), Target: defaultTarget(pattern, action, r),
			Source: SourceOf(r), Channel: ChannelOf(r, channel)}
		if a.Actor != nil {
			ev.Actor = a.Actor(r)
		}
		if before {
			ev.Detail = "requested"
			a.Write(ev)
			h(w, r)
			return
		}
		sw := &statusWriter{ResponseWriter: w, status: http.StatusOK}
		h(sw, r)
		if note.Action != "" {
			ev.Action = note.Action
		}
		if note.Target != "" {
			ev.Target = note.Target
		}
		ev.Detail, ev.Outcome = note.Detail, audit.OutcomeRan
		if sw.status >= 400 {
			ev.Outcome = audit.OutcomeFailed
			ev.Error = fmt.Sprintf("HTTP %d", sw.status)
		}
		a.Write(ev)
	}
}

// Write records e, logging a failure (the request it describes has already been handled).
func (a *AdminAuditor) Write(e audit.Event) {
	if a.Log == nil {
		return
	}
	// Bounded, so one request can't write a line that pushes history out of the dashboard's
	// view (it reads the end of the log).
	e.Target, e.Detail = clip(e.Target, maxField), clip(e.Detail, maxField)
	if err := a.Log.Write(e); err != nil {
		a.logger().Error("audit write failed", "action", e.Action, "err", err)
	}
}

// Failed records a failed sign-in at most once a minute per source and action, so wrong
// tokens can't fill the log, which is not rotated.
func (a *AdminAuditor) Failed(r *http.Request, action, channel, detail string) {
	src := SourceOf(r)
	key := src + "|" + action
	a.mu.Lock()
	if a.failed == nil {
		a.failed = map[string]time.Time{}
	}
	last, seen := a.failed[key]
	if seen && time.Since(last) < time.Minute {
		a.mu.Unlock()
		return
	}
	a.failed[key] = time.Now()
	a.mu.Unlock()
	a.Write(audit.Event{Kind: audit.KindAdmin, Action: action, Source: src, Channel: ChannelOf(r, channel),
		Outcome: audit.OutcomeRefused, Detail: detail})
}

func (a *AdminAuditor) logger() *slog.Logger {
	if a.Logger == nil {
		return slog.New(slog.DiscardHandler)
	}
	return a.Logger
}

// SourceOf is the request's remote address without the port.
func SourceOf(r *http.Request) string {
	if h, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		return h
	}
	return r.RemoteAddr
}

// ChannelOf is cli when the mcp-broker CLI sent the request, else def. The CLI always
// sends the admin token as a bearer token; a browser session can't label itself cli.
func ChannelOf(r *http.Request, def string) string {
	if r.Header.Get(ClientHeader) == ChanCLI && strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
		return ChanCLI
	}
	return def
}

var braced = regexp.MustCompile(`\{([a-z]+)\}`)

// actionWords are the path values an action name may take, per action prefix. Anything else
// becomes "other", so a request for an unknown action can't be recorded as a real one
// (profiles/x/delete is not profile.delete); the handler rejects it anyway.
var actionWords = map[string][]string{
	"profile.":   {"start", "stop", "update"},
	"connector.": {"signin", "signout"},
}

// expand fills path values into an action name.
func expand(action string, r *http.Request) string {
	prefix, _, _ := strings.Cut(action, "{")
	return braced.ReplaceAllStringFunc(action, func(m string) string {
		if v := r.PathValue(m[1 : len(m)-1]); slices.Contains(actionWords[prefix], v) {
			return v
		}
		return "other"
	})
}

const maxField = 300

// clip shortens s to at most n bytes, ellipsis included, without splitting a character.
func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	const more = "…"
	cut := n - len(more)
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + more
}

// defaultTarget is the route's path values not already in the action, joined with "/".
func defaultTarget(pattern, action string, r *http.Request) string {
	var parts []string
	for _, m := range braced.FindAllStringSubmatch(pattern, -1) {
		if !strings.Contains(action, m[0]) {
			parts = append(parts, r.PathValue(m[1]))
		}
	}
	return strings.Join(parts, "/")
}

// statusWriter records the status a handler sent. Only audited (mutating) routes are
// wrapped, so streaming handlers that need http.Flusher never see it.
type statusWriter struct {
	http.ResponseWriter
	status int
	wrote  bool
}

func (s *statusWriter) WriteHeader(code int) {
	if !s.wrote {
		s.status, s.wrote = code, true
	}
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusWriter) Write(b []byte) (int, error) {
	s.wrote = true
	return s.ResponseWriter.Write(b)
}
