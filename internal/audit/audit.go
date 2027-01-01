// Package audit writes one JSON line per broker event. Raw tool arguments, env values and
// secrets never reach the log: arguments are hashed and every string field is redacted.
package audit

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/trustypangolin/mcp-broker/internal/redact"
)

// Event kinds.
const (
	KindToolCall      = "tool_call"
	KindPlanCreated   = "plan_created"
	KindApproval      = "approval"
	KindProcessStart  = "process_start"
	KindHealth        = "health"
	KindStop          = "stop"
	KindExit          = "exit"
	KindConnection    = "connection"
	KindConfigChanged = "config_changed"
	// KindAdmin is a change made from the dashboard, the admin API or the CLI, or a
	// dashboard sign-in. Action names it (token.create, role.put, login.failed, ...).
	KindAdmin = "admin"
)

// Event is one audit line. Empty fields are omitted.
type Event struct {
	TS     time.Time `json:"ts"`
	Kind   string    `json:"kind"`
	Agent  string    `json:"agent,omitempty"`
	Source string    `json:"source,omitempty"` // remote address
	// Actor is the agent whose token signed in to the dashboard for an admin action. Empty
	// for the admin token, which everyone shares.
	Actor      string `json:"actor,omitempty"`
	ClientName string `json:"client_name,omitempty"`
	Connector  string `json:"connector,omitempty"`
	Profile    string `json:"profile,omitempty"`
	Tool       string `json:"tool,omitempty"`
	Action     string `json:"action,omitempty"`
	Target     string `json:"target,omitempty"` // what an admin action changed: a role, agent, token id, ...
	Class      string `json:"class,omitempty"`
	ArgsHash   string `json:"args_hash,omitempty"`
	Decision   string `json:"decision,omitempty"`
	Channel    string `json:"channel,omitempty"`
	PlanID     string `json:"plan_id,omitempty"`
	PID        int    `json:"pid,omitempty"`
	DurationMS int64  `json:"duration_ms,omitempty"`
	Detail     string `json:"detail,omitempty"`
	Error      string `json:"error,omitempty"`
	// Outcome is what happened to a tool_call (or profile action): one of the Outcome*
	// values. Decision is the policy action (allow, approve, deny), not the result.
	Outcome string `json:"outcome,omitempty"`
}

// Outcomes of a tool_call record.
const (
	OutcomeRan       = "ran"       // forwarded and returned without error
	OutcomeFailed    = "failed"    // forwarded, and the connector, the tool or the transport failed (error says how)
	OutcomeDenied    = "denied"    // needed approval and the user denied it
	OutcomeTimedOut  = "timed_out" // needed approval and the approval expired unanswered
	OutcomeCancelled = "cancelled" // the agent's request was cancelled while waiting for approval
	OutcomePending   = "pending"   // still waiting for approval: the agent was handed an approval id to retry with
	OutcomeRefused   = "refused"   // policy deny, unknown tool, hidden profile, a blocked plan, or an unusable approval
)

// Log appends events to a JSONL file. It is safe for concurrent use.
type Log struct {
	mu   sync.Mutex
	f    *os.File
	path string
	red  *redact.Redactor
	now  func() time.Time
	// failed is the last write error, cleared by the next write that succeeds; since is
	// when the log started failing.
	failed error
	since  time.Time
}

// Health is whether the log is being written.
type Health struct {
	OK     bool      `json:"ok"`
	Error  string    `json:"error,omitempty"`
	Since  time.Time `json:"since,omitzero"` // when it started failing
	Path   string    `json:"path"`
	Refuse bool      `json:"refuse"` // the broker refuses calls while it fails (audit.on_error)
}

// Open appends to path, creating it (and its directory) owner-only if needed.
func Open(path string, red *redact.Redactor) (*Log, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, fmt.Errorf("opening audit log: %w", err)
	}
	return &Log{f: f, path: path, red: red, now: time.Now}, nil
}

// Write records e, stamping TS if unset. Write errors are returned, not swallowed: a broker
// that cannot audit should refuse the action it was about to take.
func (l *Log) Write(e Event) error {
	if e.TS.IsZero() {
		e.TS = l.now().UTC()
	}
	for _, s := range []*string{&e.Agent, &e.Source, &e.Actor, &e.Target, &e.ClientName, &e.Connector, &e.Profile, &e.Tool, &e.Action, &e.Detail, &e.Error} {
		*s = l.red.String(*s)
	}
	line, err := json.Marshal(e)
	if err != nil {
		return err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.writeLocked(line)
}

func (l *Log) writeLocked(line []byte) error {
	if _, err := l.f.Write(append(line, '\n')); err != nil {
		if l.failed == nil {
			l.since = l.now().UTC()
		}
		l.failed = err
		return err
	}
	l.failed, l.since = nil, time.Time{}
	return nil
}

// Ready reports whether the log can be written, for a caller about to act. When the last
// write failed it reopens the file once and writes a health event saying so; the log is
// ready again only if that write succeeds, so a full disk keeps failing rather than letting
// every other call through.
func (l *Log) Ready() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.failed == nil {
		return nil
	}
	prev := l.failed
	l.f.Close()
	f, err := os.OpenFile(l.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		l.failed = fmt.Errorf("reopening audit log: %w", err)
		return l.failed
	}
	l.f = f
	line, _ := json.Marshal(Event{TS: l.now().UTC(), Kind: KindHealth, Detail: "audit log reopened after a write failed",
		Error: l.red.String(prev.Error())})
	return l.writeLocked(line)
}

// Health reports whether the last write succeeded. refuse is filled in by the caller.
func (l *Log) Health() Health {
	l.mu.Lock()
	defer l.mu.Unlock()
	h := Health{OK: l.failed == nil, Since: l.since, Path: l.path}
	if l.failed != nil {
		h.Error = l.red.String(l.failed.Error())
	}
	return h
}

// Close closes the file.
func (l *Log) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.f.Close()
}

// HashArgs returns a stable hash of JSON tool arguments: key order and whitespace do not
// change it, so the same call can be correlated across log lines without storing content.
func HashArgs(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	sum := sha256.Sum256(CanonicalArgs(raw))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// CanonicalArgs is raw with sorted keys, no extra whitespace and one value per key (the
// last), and numbers digit for digit as they were. Arguments that differ after that get
// different hashes; raw arguments with a repeated key may not, so an approved call must
// forward the canonical form, not raw. Input that isn't JSON is returned unchanged.
func CanonicalArgs(raw json.RawMessage) json.RawMessage {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber() // float64 would make large integers equal
	var v any
	if dec.Decode(&v) != nil {
		return raw
	}
	if _, err := dec.Token(); err != io.EOF {
		return raw // more than one value
	}
	canon, err := json.Marshal(v) // sorts map keys
	if err != nil {
		return raw
	}
	return canon
}
