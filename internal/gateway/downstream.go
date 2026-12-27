package gateway

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/trustypangolin/mcp-broker/internal/audit"
	"github.com/trustypangolin/mcp-broker/internal/config"
	"github.com/trustypangolin/mcp-broker/internal/oauth"
	"github.com/trustypangolin/mcp-broker/internal/proc"
	"github.com/trustypangolin/mcp-broker/internal/version"
)

// downstream is one running connection to a connector: a spawned process speaking stdio, or
// a remote Streamable HTTP server.
type downstream struct {
	g    *Gateway
	key  string // name, or name@agent for per_agent connectors
	name string
	cn   config.Connector

	// life serialises starting and stopping, which can take minutes. Only ensure, close and
	// refreshTools take it, and nothing may take it while holding d.mu or g.mu.
	life sync.Mutex

	// mu guards the fields below. It is never held across I/O, so state can be read while the
	// connector is starting; they are written with life held too, except tools, order and
	// lastUsed. session is set only once the connector is ready for calls.
	mu       sync.Mutex
	session  *mcp.ClientSession
	proc     *proc.Process
	exited   chan struct{}
	tools    map[string]*mcp.Tool
	order    []string
	lastUsed time.Time
	stderr   *ring

	callsMu sync.Mutex
	calls   map[*call]struct{} // in flight, for routing server-initiated elicitations
}

// call is one in-flight downstream tool call made on behalf of an upstream request.
type call struct {
	agent    string
	upstream *mcp.ServerSession
	token    any // upstream progress token, if any
}

type callKey struct{}

func withCall(ctx context.Context, c *call) context.Context {
	return context.WithValue(ctx, callKey{}, c)
}

func callFrom(ctx context.Context) *call {
	c, _ := ctx.Value(callKey{}).(*call)
	return c
}

// connectTimeout bounds process start plus MCP handshake; uv resolving an environment on
// first run is the slow case.
const connectTimeout = 2 * time.Minute

// ensure connects if not connected, waiting for a start already under way. started reports
// whether this call did the connecting. The caller must not hold d.mu.
func (d *downstream) ensure(ctx context.Context) (started bool, err error) {
	d.life.Lock()
	defer d.life.Unlock()
	if d.loaded() {
		d.touch()
		return false, nil
	}
	ctx, cancel := context.WithTimeout(ctx, connectTimeout)
	defer cancel()
	if err := d.connect(ctx); err != nil {
		d.shutdown()
		return false, err
	}
	return true, nil
}

// connect starts the connector and publishes its session. The caller holds d.life.
func (d *downstream) connect(ctx context.Context) error {
	r, err := d.cn.Resolve(d.g.red)
	if err != nil {
		return err
	}

	var transport mcp.Transport
	if d.cn.Remote() {
		t := &mcp.StreamableClientTransport{
			Endpoint:   r.URL,
			HTTPClient: &http.Client{Transport: headerTransport{base: http.DefaultTransport, headers: r.Headers}},
		}
		if r.OAuth != nil {
			if d.g.opts.OAuth == nil {
				return fmt.Errorf("%s uses oauth, which this broker was started without", d.name)
			}
			if t.OAuthHandler, err = d.g.opts.OAuth.Handler(d.name, r.URL, r.OAuth); err != nil {
				return fmt.Errorf("oauth for %s: %w", d.name, err)
			}
		}
		transport = t
	} else {
		cmd := exec.Command(r.Command, r.Args...)
		cmd.Dir = r.Cwd
		cmd.Env = os.Environ()
		for k, v := range r.Env {
			cmd.Env = append(cmd.Env, k+"="+v)
		}
		stdin, err := cmd.StdinPipe()
		if err != nil {
			return err
		}
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			return err
		}
		stderr := newRing(500, d.g.logFile(d.key), d.g.red)
		d.mu.Lock()
		d.stderr = stderr
		d.mu.Unlock()
		cmd.Stderr = stderr
		p, err := proc.Start(cmd, proc.Options{})
		if err != nil {
			return fmt.Errorf("starting %s: %w", d.name, err)
		}
		exited := make(chan struct{})
		d.mu.Lock()
		d.proc, d.exited = p, exited
		d.mu.Unlock()
		go func() {
			cmd.Wait()
			close(exited)
		}()
		transport = &mcp.IOTransport{Reader: stdout, Writer: stdin}
	}

	client := mcp.NewClient(&mcp.Implementation{Name: "mcp-broker", Version: version.Version}, &mcp.ClientOptions{
		Capabilities:                &mcp.ClientCapabilities{}, // no roots: the broker has none to offer
		ElicitationHandler:          d.onElicit,
		ToolListChangedHandler:      func(context.Context, *mcp.ToolListChangedRequest) { go d.refreshTools() },
		ProgressNotificationHandler: d.onProgress,
	})
	sess, err := client.Connect(ctx, transport, nil)
	if sr := (*oauth.SignInRequired)(nil); errors.As(err, &sr) {
		return sr // the whole message is the instruction; the wrapping only buries it
	}
	if err != nil {
		return fmt.Errorf("connecting to %s: %w%s", d.name, err, d.stderrTail())
	}
	tools, err := listTools(ctx, sess)
	if err != nil {
		sess.Close() // not published yet, so shutdown would miss it
		return fmt.Errorf("listing tools of %s: %w", d.name, err)
	}
	d.mu.Lock()
	d.session = sess
	d.setTools(tools)
	d.lastUsed = time.Now()
	d.mu.Unlock()
	go d.g.remember(d.name, tools, serverMetaOf(sess.InitializeResult()))
	go d.watch(sess)
	return nil
}

// watch unloads the connector when its connection ends without the broker closing it (the
// server crashed or exited), so that the next call starts it again.
func (d *downstream) watch(sess *mcp.ClientSession) {
	d.drop(sess, sess.Wait())
}

// drop unloads the connector if sess, whose connection ended with err, is still its session.
func (d *downstream) drop(sess *mcp.ClientSession, err error) {
	d.life.Lock()
	defer d.life.Unlock()
	if cur, _ := d.snapshot(); cur != sess {
		return // closed by the broker
	}
	d.shutdown()
	e := audit.Event{Kind: audit.KindExit, Connector: d.key, Detail: "connection ended; the next call starts it again"}
	if err != nil {
		e.Error = d.g.red.String(err.Error())
	}
	d.g.write(e)
	d.g.log.Warn("connector stopped by itself", "connector", d.key, "err", e.Error)
}

func listTools(ctx context.Context, sess *mcp.ClientSession) ([]*mcp.Tool, error) {
	var out []*mcp.Tool
	params := &mcp.ListToolsParams{}
	for {
		res, err := sess.ListTools(ctx, params)
		if err != nil {
			return nil, err
		}
		out = append(out, res.Tools...)
		if res.NextCursor == "" {
			return out, nil
		}
		params.Cursor = res.NextCursor
	}
}

// setTools replaces the tool list. The caller holds d.mu.
func (d *downstream) setTools(tools []*mcp.Tool) {
	d.tools = make(map[string]*mcp.Tool, len(tools))
	d.order = d.order[:0]
	for _, t := range tools {
		d.tools[t.Name] = t
		d.order = append(d.order, t.Name)
	}
	sort.Strings(d.order)
}

func (d *downstream) refreshTools() {
	// A server may announce a change while it is still starting: wait for the session.
	d.life.Lock()
	sess, _ := d.snapshot()
	d.life.Unlock()
	if sess == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	tools, err := listTools(ctx, sess)
	if err != nil {
		d.g.log.Warn("refreshing tools", "connector", d.key, "err", d.g.red.String(err.Error()))
		return
	}
	d.mu.Lock()
	if d.session == sess {
		d.setTools(tools)
		go d.g.remember(d.name, tools, serverMetaOf(sess.InitializeResult()))
	}
	d.mu.Unlock()
}

// snapshot returns the session and the tools in name order.
func (d *downstream) snapshot() (*mcp.ClientSession, []*mcp.Tool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	tools := make([]*mcp.Tool, 0, len(d.order))
	for _, n := range d.order {
		tools = append(tools, d.tools[n])
	}
	return d.session, tools
}

func (d *downstream) tool(name string) *mcp.Tool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.tools[name]
}

func (d *downstream) loaded() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.session != nil
}

// close disconnects and, for local connectors, makes sure the process tree is gone. It
// waits for a start under way, and reports whether the connector was loaded.
func (d *downstream) close() bool {
	d.life.Lock()
	defer d.life.Unlock()
	return d.shutdown()
}

// gracefulExit is how long a local server gets to exit after stdin closes.
const gracefulExit = 5 * time.Second

// shutdown is close for a caller that holds d.life.
func (d *downstream) shutdown() bool {
	d.mu.Lock()
	sess, p, exited, stderr := d.session, d.proc, d.exited, d.stderr
	d.session, d.tools, d.order = nil, nil, nil
	d.mu.Unlock()
	if sess != nil {
		sess.Close()
	}
	if p != nil {
		select {
		case <-exited:
		case <-time.After(gracefulExit):
		}
		p.Kill() // always: the root exiting does not mean its children did
		d.mu.Lock()
		d.proc = nil
		d.mu.Unlock()
	}
	if stderr != nil {
		stderr.Close()
	}
	return sess != nil
}

// idleSince reports when the connector was last used, if loaded.
func (d *downstream) idleSince() (time.Time, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.lastUsed, d.session != nil
}

func (d *downstream) touch() {
	d.mu.Lock()
	d.lastUsed = time.Now()
	d.mu.Unlock()
}

func (d *downstream) process() *proc.Process {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.proc
}

// recentStderr returns the last n stderr lines, redacted.
func (d *downstream) recentStderr(n int) []string {
	d.mu.Lock()
	r := d.stderr
	d.mu.Unlock()
	if r == nil {
		return nil
	}
	lines := r.Tail(n)
	for i, l := range lines {
		lines[i] = d.g.red.String(l)
	}
	return lines
}

func (d *downstream) stderrTail() string {
	if d.stderr == nil {
		return ""
	}
	if tail := d.stderr.Tail(10); len(tail) > 0 {
		return "\nlast stderr lines:\n" + d.g.red.String(joinLines(tail))
	}
	return ""
}

func (d *downstream) begin(c *call) {
	d.callsMu.Lock()
	if d.calls == nil {
		d.calls = map[*call]struct{}{}
	}
	d.calls[c] = struct{}{}
	d.callsMu.Unlock()
}

func (d *downstream) end(c *call) {
	d.callsMu.Lock()
	delete(d.calls, c)
	d.callsMu.Unlock()
}

// errAmbiguous: an old-protocol elicitation arrived while several calls were in flight on a
// shared connector, so the broker cannot tell whose user should see it.
var errAmbiguous = errors.New("elicitation cannot be attributed to a single caller")

// onElicit forwards a downstream server's elicitation to the agent whose call caused it.
// Newer servers send it inside the call (so ctx carries the call); older ones send a
// standalone request, which is attributed to the only call in flight, or declined.
func (d *downstream) onElicit(ctx context.Context, req *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
	c := callFrom(ctx)
	if c == nil {
		d.callsMu.Lock()
		if len(d.calls) == 1 {
			for only := range d.calls {
				c = only
			}
		}
		d.callsMu.Unlock()
	}
	if c == nil {
		d.g.auditElicit(d.key, "", "declined", errAmbiguous)
		return &mcp.ElicitResult{Action: "decline"}, nil
	}
	if c.upstream == nil {
		d.g.auditElicit(d.key, c.agent, "declined", errors.New("caller session gone"))
		return &mcp.ElicitResult{Action: "decline"}, nil
	}
	res, err := c.upstream.Elicit(ctx, req.Params)
	if err != nil {
		// The client may not support elicitation at all; declining lets the server decide.
		d.g.auditElicit(d.key, c.agent, "declined", err)
		return &mcp.ElicitResult{Action: "decline"}, nil
	}
	d.g.auditElicit(d.key, c.agent, res.Action, nil)
	return res, nil
}

// onProgress relays downstream progress to the upstream caller under the caller's token.
func (d *downstream) onProgress(ctx context.Context, req *mcp.ProgressNotificationClientRequest) {
	d.callsMu.Lock()
	var target *call
	for c := range d.calls {
		if c.token != nil && fmt.Sprint(progressTokenFor(c)) == fmt.Sprint(req.Params.ProgressToken) {
			target = c
			break
		}
	}
	d.callsMu.Unlock()
	if target == nil || target.upstream == nil {
		return
	}
	p := *req.Params
	p.ProgressToken = target.token
	target.upstream.NotifyProgress(ctx, &p)
}

// progressTokenFor is the token the broker uses downstream for a call: unique per call, so
// progress from concurrent calls on a shared connector cannot cross.
func progressTokenFor(c *call) string { return fmt.Sprintf("mcpb-%p", c) }

// headerTransport adds fixed headers (the connector's auth) to every request.
type headerTransport struct {
	base    http.RoundTripper
	headers map[string]string
}

func (t headerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	for k, v := range t.headers {
		r.Header.Set(k, v)
	}
	return t.base.RoundTrip(r)
}

func (g *Gateway) logFile(key string) io.WriteCloser {
	if g.opts.LogDir == "" {
		return nil
	}
	if err := os.MkdirAll(g.opts.LogDir, 0o700); err != nil {
		return nil
	}
	f, err := os.OpenFile(filepath.Join(g.opts.LogDir, key+".log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return nil
	}
	return f
}
