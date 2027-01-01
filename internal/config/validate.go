package config

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/trustypangolin/mcp-broker/internal/redact"
)

var nameRE = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]*$`)

const (
	// maxLabel bounds group names and aliases: one line each.
	maxLabel = 64
	// maxGroupDescription keeps group descriptions to a sentence or two.
	maxGroupDescription = 300
)

// Validate checks the config's structure. It reports every problem at once, sorted, so a
// user fixing broker.yaml by hand sees them all.
func (c *Config) Validate() error {
	var errs []string
	add := func(format string, args ...any) { errs = append(errs, fmt.Sprintf(format, args...)) }

	if _, port, err := net.SplitHostPort(c.Server.Listen); err != nil {
		add("server.listen: %v", err)
	} else if n, err := strconv.Atoi(port); err != nil || n < 0 || n > 65535 {
		add("server.listen: invalid port %q", port)
	}
	if fp := c.Server.FirewallProfile; fp != "private" && fp != "domain" && fp != "public" && fp != "none" {
		add("server.firewall_profile: %q is not private, domain, public or none", fp)
	}
	if (c.Server.TLS.CertFile == "") != (c.Server.TLS.KeyFile == "") {
		add("server.tls: cert_file and key_file must be set together")
	}
	if c.Server.MaxResultBytes < 0 {
		add("server.max_result_bytes: must be positive")
	}
	for _, r := range c.Dashboard.AdminRoles {
		if r == AnonymousRole {
			add("dashboard.admin_roles: %q cannot be an admin role", r)
		} else if _, ok := c.Roles[r]; !ok {
			add("dashboard.admin_roles: unknown role %q", r)
		}
	}
	if o := c.Audit.OnError; o != AuditRefuse && o != AuditContinue {
		add("audit.on_error: %q is not refuse or continue", o)
	}
	ap := c.Approvals
	switch {
	case ap.Timeout < time.Second || ap.Timeout > MaxApprovalTimeout:
		add("approvals.timeout: between 1s and %s", MaxApprovalTimeout)
	case ap.Wait < time.Second || ap.Wait > MaxApprovalWait:
		add("approvals.wait: between 1s and %s", MaxApprovalWait)
	case ap.CheckEvery < time.Second || ap.CheckEvery > ap.Timeout:
		add("approvals.check_every: between 1s and approvals.timeout")
	case ap.Remind < 0 || (ap.Remind > 0 && ap.Remind < 10*time.Second):
		add("approvals.remind: 0 (off) or at least 10s")
	}
	for _, n := range c.Approvals.Notify {
		if n != string(ChanTray) && n != string(ChanNtfy) {
			add("approvals.notify: unknown notifier %q", n)
		}
		if n == string(ChanNtfy) && c.Approvals.Ntfy.URL == "" {
			add("approvals.notify: ntfy needs approvals.ntfy.url")
		}
	}

	for name, g := range c.Groups {
		if strings.TrimSpace(name) == "" || len(name) > maxLabel || strings.ContainsAny(name, "\r\n\t") {
			add("groups: %q: group names are one line of 1 to %d characters", name, maxLabel)
		}
		if len(g.Description) > maxGroupDescription {
			add("groups.%s.description: at most %d characters (agents read it on every list_connectors)", name, maxGroupDescription)
		}
	}

	for name, cn := range c.Connectors {
		p := "connectors." + name
		if !nameRE.MatchString(name) || name == "profile" {
			add("%s: invalid connector name (letters, digits, _ . -; not \"profile\")", p)
		}
		switch {
		case cn.Command == "" && cn.URL == "":
			add("%s: needs command (local) or url (remote)", p)
		case cn.Command != "" && cn.URL != "":
			add("%s: set command or url, not both", p)
		case cn.URL != "":
			if u, err := url.Parse(cn.URL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
				add("%s.url: must be an http(s) URL", p)
			}
			if len(cn.Args) > 0 || cn.Cwd != "" {
				add("%s: args and cwd only apply to local connectors", p)
			}
		default:
			if len(cn.Headers) > 0 {
				add("%s: headers only apply to remote connectors", p)
			}
			if cn.OAuth != nil {
				add("%s: oauth only applies to remote connectors", p)
			}
		}
		for _, a := range cn.Aliases {
			if strings.TrimSpace(a) == "" || len(a) > maxLabel || strings.ContainsAny(a, "\r\n\t") {
				add("%s.aliases: %q: aliases are one line of 1 to %d characters", p, a, maxLabel)
			}
		}
		if o := cn.OAuth; o != nil {
			if o.ClientSecret != "" && o.ClientID == "" {
				add("%s.oauth.client_secret: needs client_id (without one the broker registers its own client)", p)
			}
			if o.ClientSecret != "" && !strings.Contains(o.ClientSecret, "${") {
				add("%s.oauth.client_secret: secret values belong in env_file; reference ${NAME}", p)
			}
			if o.RedirectURL != "" {
				if u, err := url.Parse(o.RedirectURL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Path != "/oauth/callback" {
					add("%s.oauth.redirect_url: must be an http(s) URL ending in /oauth/callback on this broker", p)
				}
			}
			for k := range cn.Headers {
				if strings.EqualFold(k, "Authorization") {
					add("%s: set oauth or an Authorization header, not both", p)
				}
			}
		}
		if cn.Instance != "shared" && cn.Instance != "per_agent" {
			add("%s.instance: %q is not shared or per_agent", p, cn.Instance)
		}
		for k, v := range cn.Env {
			if redact.IsSecretKey(k) && !strings.Contains(v, "${") {
				add("%s.env.%s: secret values belong in env_file, not broker.yaml", p, k)
			}
		}
		for k, v := range cn.Headers {
			if !strings.Contains(v, "${") {
				add("%s.headers.%s: header values are secret; reference ${NAME} from env_file", p, k)
			}
		}
	}

	for name, a := range c.Agents {
		p := "agents." + name
		if !nameRE.MatchString(name) {
			add("%s: invalid agent name", p)
		}
		if name == AnonymousRole {
			add("%s: %q is reserved for unidentified connections", p, name)
		}
		if a.Role == "" {
			add("%s.role: required", p)
		} else if _, ok := c.Roles[a.Role]; !ok {
			add("%s.role: unknown role %q", p, a.Role)
		}
		for _, pr := range a.Match.Process {
			if strings.TrimSpace(pr) == "" {
				add("%s.match.process: empty pattern", p)
			}
		}
		if len(a.Match.Process) > 0 && len(a.Match.From) > 0 {
			for _, f := range a.Match.From {
				if !f.Addr().IsLoopback() {
					add("%s.match: process matching only works for loopback connections; from %s can never match", p, f)
				}
			}
		}
	}

	for name, r := range c.Roles {
		p := "roles." + name
		if !nameRE.MatchString(name) {
			add("%s: invalid role name", p)
		}
		for _, sel := range r.Connectors {
			s := strings.TrimPrefix(sel, "!")
			switch {
			case s == "":
				add("%s.connectors: empty selector", p)
			}
			// Selectors naming nothing are reported by Check, not here: removing the last
			// connector with a tag must not make the whole config invalid.
		}
		// yaml leaves a key with no value (`destructive:`) as an empty action, unparsed.
		for k, a := range r.Classes {
			if Class(k).Rank() == len(Classes) {
				add("%s.classes: unknown class %q", p, k)
			}
			if a == "" {
				add("%s.classes.%s: needs allow, approve or deny", p, k)
			}
		}
		for k, a := range r.Profiles {
			if !slices.Contains(ProfileActions, k) {
				add("%s.profiles: unknown profile action %q", p, k)
			}
			if a == "" {
				add("%s.profiles.%s: needs allow, approve or deny", p, k)
			}
		}
		for i, rule := range r.Rules {
			validateRule(fmt.Sprintf("%s.rules[%d]", p, i), rule, add)
		}
	}
	for i, rule := range c.Policy.Floors {
		validateRule(fmt.Sprintf("policy.floors[%d]", i), rule, add)
	}

	for name, pr := range c.Profiles {
		p := "profiles." + name
		if !nameRE.MatchString(name) {
			add("%s: invalid profile name", p)
		}
		if pr.Command == "" {
			add("%s.command: required", p)
		}
		for i, step := range pr.Update {
			if len(step) == 0 || strings.TrimSpace(step[0]) == "" {
				add("%s.update[%d]: empty step; each step is a command and its arguments", p, i)
			}
		}
		for _, port := range pr.Ports {
			if port <= 0 || port > 65535 {
				add("%s.ports: invalid port %d", p, port)
			}
		}
		if g := pr.Stop.Graceful; g != "" && g != "ctrl_break" && g != "sigterm" && g != "none" {
			add("%s.stop.graceful: %q is not ctrl_break, sigterm or none", p, g)
		}
		if pr.Health.LogReadyRegex != "" {
			if _, err := regexp.Compile(pr.Health.LogReadyRegex); err != nil {
				add("%s.health.log_ready_regex: %v", p, err)
			}
		}
		if pr.Health.HTTP != "" {
			if _, err := url.Parse(pr.Health.HTTP); err != nil {
				add("%s.health.http: %v", p, err)
			}
		}
		for k, v := range pr.Env {
			if redact.IsSecretKey(k) && !strings.Contains(v, "${") {
				add("%s.env.%s: secret values belong in env_file, not broker.yaml", p, k)
			}
		}
	}

	if len(errs) == 0 {
		return nil
	}
	sort.Strings(errs)
	return errors.New("invalid config:\n  " + strings.Join(errs, "\n  "))
}

func validateRule(p string, r Rule, add func(string, ...any)) {
	if r.Match == "" {
		add("%s.match: required", p)
	} else if !strings.Contains(r.Match, "/") {
		add("%s.match: %q should be <connector>/<tool> or profile/<name>/<action>", p, r.Match)
	}
	if r.Action == "" {
		add("%s.action: required", p)
	}
}

// Issue is an environment problem found by Check.
type Issue struct {
	Warning bool // false means error
	Where   string
	Msg     string
}

func (i Issue) String() string {
	level := "error"
	if i.Warning {
		level = "warning"
	}
	return fmt.Sprintf("%s: %s: %s", level, i.Where, i.Msg)
}

// Check looks at the machine rather than the file: env files, commands, working
// directories and unused config. It never starts anything.
func (c *Config) Check() []Issue {
	var out []Issue
	issue := func(warn bool, where, format string, args ...any) {
		out = append(out, Issue{Warning: warn, Where: where, Msg: fmt.Sprintf(format, args...)})
	}
	red := redact.New()

	firstOf := map[string]string{} // launch key -> first connector with it
	for _, name := range sortedKeys(c.Connectors) {
		cn := c.Connectors[name]
		p := "connectors." + name
		key := cn.Entry().LaunchKey()
		if first, dup := firstOf[key]; dup {
			issue(true, p, "same server as %s: two connectors start the same thing", first)
		} else {
			firstOf[key] = name
		}
		r, err := cn.Resolve(red)
		if err != nil {
			issue(false, p, "%s", red.String(err.Error()))
			continue
		}
		if !cn.Remote() {
			checkCommand(p, r.Command, r.Cwd, issue)
		}
	}
	for _, name := range sortedKeys(c.Profiles) {
		pr := c.Profiles[name]
		p := "profiles." + name
		r, err := pr.Resolve(red)
		if err != nil {
			issue(false, p, "%s", red.String(err.Error()))
			continue
		}
		checkCommand(p, r.Command, r.Cwd, issue)
		if pr.Connector != "" {
			if _, ok := c.Connectors[pr.Connector]; !ok {
				issue(true, p+".connector", "unknown plugin %q", pr.Connector)
			}
		}
		if pr.Detach {
			issue(true, p+".detach", "not supported yet: the run still stops when the broker exits")
		}
	}

	used := map[string]bool{}
	for _, a := range c.Agents {
		used[a.Role] = true
	}
	for _, name := range sortedKeys(c.Roles) {
		if !used[name] && name != AnonymousRole {
			issue(true, "roles."+name, "no agent uses this role")
		}
	}
	tags, groupsInUse := map[string]bool{}, map[string]bool{}
	for _, cn := range c.Connectors {
		for _, t := range cn.Tags {
			tags[strings.ToLower(t)] = true
		}
		if cn.Group != "" {
			groupsInUse[strings.ToLower(cn.Group)] = true
		}
	}
	for _, name := range sortedKeys(c.Roles) {
		for _, sel := range c.Roles[name].Connectors {
			s := strings.TrimPrefix(sel, "!")
			if t, ok := strings.CutPrefix(s, "tag:"); ok && !tags[strings.ToLower(t)] {
				issue(true, "roles."+name+".connectors", "no connector has %s", s)
			} else if g, isGroup := strings.CutPrefix(s, "group:"); isGroup {
				if !groupsInUse[strings.ToLower(g)] {
					issue(true, "roles."+name+".connectors", "no connector is in group %q", g)
				}
			} else if !ok && s != "" && !strings.ContainsAny(s, "*?") {
				if _, ok := c.Connectors[s]; !ok {
					issue(true, "roles."+name+".connectors", "unknown connector %q", s)
				}
			}
		}
	}
	inUse := map[string]bool{}
	for _, name := range sortedKeys(c.Connectors) {
		cn := c.Connectors[name]
		inUse[cn.Group] = true
		if !c.anyRoleSees(name) {
			issue(true, "connectors."+name, "no role grants this connector")
		}
		if cn.NeedsDescription() {
			issue(true, "connectors."+name+".description", "no description: agents see one made up from the server's own info and tool names, which may not say what it is for")
		}
	}
	for _, name := range sortedKeys(c.Groups) {
		if !inUse[name] {
			issue(true, "groups."+name, "no connector is in this group")
		}
	}

	if host, _, err := net.SplitHostPort(c.Server.Listen); err == nil {
		if ip := net.ParseIP(host); host == "" || (ip != nil && !ip.IsLoopback()) {
			if c.Server.TLS.CertFile == "" {
				issue(true, "server.listen", "listening beyond loopback without TLS: agent tokens cross the network in clear text")
			}
		}
	}
	return out
}

func (c *Config) anyRoleSees(connector string) bool {
	for _, r := range c.Roles {
		if r.Sees(connector, c.Connectors[connector]) {
			return true
		}
	}
	return false
}

func checkCommand(p, command, cwd string, issue func(bool, string, string, ...any)) {
	if _, err := exec.LookPath(command); err != nil {
		issue(false, p+".command", "%q not found", command)
	}
	if cwd != "" {
		if st, err := os.Stat(cwd); err != nil || !st.IsDir() {
			issue(false, p+".cwd", "%q is not a directory", cwd)
		}
	}
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
