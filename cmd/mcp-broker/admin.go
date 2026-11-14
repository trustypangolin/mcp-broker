package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/trustypangolin/mcp-broker/internal/audit"
	"github.com/trustypangolin/mcp-broker/internal/config"
	"github.com/trustypangolin/mcp-broker/internal/server"
)

type adminDo func(method, path string, body any) (*http.Response, error)

// adminClient returns a caller for the running broker's admin API, authenticated with the
// dashboard token.
func adminClient(cfgFlag string) (adminDo, error) {
	do, _, err := adminClientBase(cfgFlag)
	return do, err
}

// adminClientBase is adminClient that also returns the broker's loopback base URL.
func adminClientBase(cfgFlag string) (adminDo, string, error) {
	path, err := config.ResolvePath(cfgFlag)
	if err != nil {
		return nil, "", err
	}
	cfg, err := config.Load(path)
	if err != nil {
		return nil, "", err
	}
	token, err := server.AdminToken(cfg.Dashboard.TokenFile)
	if err != nil {
		return nil, "", err
	}
	_, port, _ := net.SplitHostPort(cfg.Server.Listen)
	base := "http://" + net.JoinHostPort("127.0.0.1", port)
	if cfg.Server.TLS.CertFile != "" {
		base = "https://" + net.JoinHostPort("localhost", port)
	}
	client := &http.Client{Timeout: 30 * time.Second}
	return func(method, url string, body any) (*http.Response, error) {
		var r io.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			r = bytes.NewReader(b)
		}
		req, _ := http.NewRequest(method, base+url, r)
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set(server.ClientHeader, server.ChanCLI)
		req.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(req)
		if err != nil {
			return nil, fmt.Errorf("is the broker running? %w", err)
		}
		return resp, nil
	}, base, nil
}

// decodeOK decodes a 200 response into v, or turns any other status into an error.
func decodeOK(resp *http.Response, v any) error {
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		var e struct{ Error string }
		if json.Unmarshal(b, &e) == nil && e.Error != "" {
			return fmt.Errorf("%s: %s", resp.Status, e.Error)
		}
		return fmt.Errorf("%s: %s", resp.Status, bytes.TrimSpace(b))
	}
	return json.Unmarshal(b, v)
}

func cmdReload(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("reload", flag.ContinueOnError)
	fs.SetOutput(stderr)
	cfgFlag := fs.String("config", "", "config file")
	if err := fs.Parse(args); err != nil {
		return errUsage
	}
	do, err := adminClient(*cfgFlag)
	if err != nil {
		return err
	}
	resp, err := do(http.MethodPost, "/admin/reload", nil)
	if err != nil {
		return err
	}
	var res server.Reloaded
	if err := decodeOK(resp, &res); err != nil {
		return err
	}
	fmt.Fprintln(stdout, "reloaded")
	for _, i := range res.Issues {
		fmt.Fprintln(stdout, "  ", i)
	}
	if len(res.Unloaded) > 0 {
		fmt.Fprintf(stdout, "unloaded (definition changed, restart on next use): %s\n", strings.Join(res.Unloaded, ", "))
	}
	if len(res.Restart) > 0 {
		fmt.Fprintf(stdout, "needs a broker restart to apply: %s\n", strings.Join(res.Restart, ", "))
	}
	return nil
}

func cmdStatus(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	fs.SetOutput(stderr)
	cfgFlag := fs.String("config", "", "config file")
	if err := fs.Parse(args); err != nil {
		return errUsage
	}
	do, err := adminClient(*cfgFlag)
	if err != nil {
		return err
	}
	resp, err := do(http.MethodGet, "/admin/status", nil)
	if err != nil {
		return err
	}
	var st server.Status
	if err := decodeOK(resp, &st); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "mcp-broker %s at %s, up %s\nconfig %s\nagents %s\npending approvals %d\n%s\n\n",
		st.Version, st.URL, time.Since(st.Started).Round(time.Second), st.Config, strings.Join(st.Agents, ", "), st.Pending, auditLine(st.Audit))
	w := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "CONNECTOR\tSTATE\tTOOLS\tPID")
	for _, c := range st.Connectors {
		state, pid := "idle", ""
		if c.Loaded {
			state = "loaded"
		}
		if c.Auth != "" && c.Auth != "signed in" {
			state += ", " + c.Auth
		}
		if c.PID != 0 {
			pid = fmt.Sprint(c.PID)
		}
		fmt.Fprintf(w, "%s\t%s\t%d\t%s\n", c.Key, state, c.Tools, pid)
	}
	return w.Flush()
}

// auditLine is the status line for the audit log.
func auditLine(h audit.Health) string {
	if h.OK {
		return "audit ok " + h.Path
	}
	effect := "tool calls are running unaudited (audit.on_error: continue)"
	if h.Refuse {
		effect = "tool calls and profile actions are refused"
	}
	return fmt.Sprintf("AUDIT LOG FAILING since %s: %s\n  %s; %s", h.Since.Local().Format(time.DateTime), h.Error, h.Path, effect)
}

// cmdSignIn signs the broker in to an oauth connector (signin) or forgets its token (signout).
func cmdSignIn(cmd string, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { fmt.Fprintf(stderr, "usage: mcp-broker %s [flags] CONNECTOR\n", cmd); fs.PrintDefaults() }
	cfgFlag := fs.String("config", "", "config file")
	noOpen := fs.Bool("print", false, "print the sign-in link instead of opening a browser")
	if err := fs.Parse(args); err != nil || fs.NArg() != 1 {
		fs.Usage()
		return errUsage
	}
	name := fs.Arg(0)
	do, err := adminClient(*cfgFlag)
	if err != nil {
		return err
	}
	resp, err := do(http.MethodPost, "/admin/oauth/"+url.PathEscape(name)+"/"+cmd, nil)
	if err != nil {
		return err
	}
	var out struct{ URL string }
	if err := decodeOK(resp, &out); err != nil {
		return err
	}
	if cmd == "signout" {
		fmt.Fprintf(stdout, "signed out of %s; its next use asks for a sign-in\n", name)
		return nil
	}
	if *noOpen {
		fmt.Fprintln(stdout, out.URL)
		return nil
	}
	if err := openBrowser(out.URL); err != nil {
		return fmt.Errorf("opening a browser: %w (run with --print for the link)", err)
	}
	fmt.Fprintf(stdout, "opened the sign-in page for %s; `mcp-broker status` shows when it is done\n", name)
	return nil
}

func cmdDashboard(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("dashboard", flag.ContinueOnError)
	fs.SetOutput(stderr)
	cfgFlag := fs.String("config", "", "config file")
	noOpen := fs.Bool("print", false, "print the sign-in link instead of opening a browser")
	page := fs.String("page", "", "page to open: approvals, connectors, agents, config, audit")
	if err := fs.Parse(args); err != nil {
		return errUsage
	}
	do, base, err := adminClientBase(*cfgFlag)
	if err != nil {
		return err
	}
	resp, err := do(http.MethodPost, "/ui/api/login-code", nil)
	if err != nil {
		return err
	}
	var out struct{ Code string }
	if err := decodeOK(resp, &out); err != nil {
		return err
	}
	u := base + "/ui/login?code=" + out.Code
	if *page != "" {
		u += "&page=" + *page
	}
	if *noOpen {
		fmt.Fprintln(stdout, u)
		return nil
	}
	if err := openBrowser(u); err != nil {
		return fmt.Errorf("opening a browser: %w (run with --print for the link)", err)
	}
	fmt.Fprintln(stdout, "opened the dashboard (the sign-in link works once, for 2 minutes)")
	return nil
}
