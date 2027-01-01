package dashboard

import (
	"fmt"
	"maps"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/trustypangolin/mcp-broker/internal/config"
	"github.com/trustypangolin/mcp-broker/internal/policy"
	"github.com/trustypangolin/mcp-broker/internal/server"
)

// roleEntry is a role as the dashboard writes it. It must mirror every config.Role field,
// or saving a role from the Roles page drops what it leaves out.
type roleEntry struct {
	Icon       string                   `yaml:"icon,omitempty"`
	Connectors []string                 `yaml:"connectors"`
	Classes    map[string]config.Action `yaml:"classes,omitempty"`
	Profiles   map[string]config.Action `yaml:"profiles,omitempty"`
	Rules      []config.Rule            `yaml:"rules,omitempty"`
}

type roleDetail struct {
	Name            string                   `json:"name"`
	Icon            string                   `json:"icon,omitempty"`
	Connectors      []string                 `json:"connectors"` // the selectors, as written
	Classes         map[string]config.Action `json:"classes"`
	Profiles        map[string]config.Action `json:"profiles"`
	Rules           []config.Rule            `json:"rules"`
	Agents          []string                 `json:"agents"`           // agents that use it
	Visible         []string                 `json:"visible"`          // connectors it grants
	VisibleProfiles []string                 `json:"visible_profiles"` // profiles it can see
	Builtin         bool                     `json:"builtin,omitempty"`
}

type roleConnector struct {
	Name        string   `json:"name"`
	Group       string   `json:"group,omitempty"`
	Tags        []string `json:"tags,omitempty"`
	Description string   `json:"description"`
}

type roleProfile struct {
	Name        string `json:"name"`
	Group       string `json:"group,omitempty"`
	Connector   string `json:"connector,omitempty"`
	Description string `json:"description,omitempty"`
}

// listRoles is everything the Roles page draws: each role with what it grants, and the
// connectors and profiles it can grant, with their groups.
func (d *Dashboard) listRoles(w http.ResponseWriter, _ *http.Request) {
	cfg := d.b.Config()
	pol := policy.New(cfg)
	users := map[string][]string{}
	for _, a := range slices.Sorted(maps.Keys(cfg.Agents)) {
		users[cfg.Agents[a].Role] = append(users[cfg.Agents[a].Role], a)
	}
	conns := slices.Sorted(maps.Keys(cfg.Connectors))
	profs := slices.Sorted(maps.Keys(cfg.Profiles))
	roles := []roleDetail{}
	for _, name := range slices.Sorted(maps.Keys(cfg.Roles)) {
		r := cfg.Roles[name]
		v := roleDetail{Name: name, Icon: r.Icon, Connectors: r.Connectors, Classes: r.Classes, Profiles: r.Profiles, Rules: r.Rules,
			Agents: users[name], Visible: []string{}, VisibleProfiles: []string{}, Builtin: name == config.AnonymousRole}
		for _, c := range conns {
			if r.Sees(c, cfg.Connectors[c]) {
				v.Visible = append(v.Visible, c)
			}
		}
		for _, pName := range profs {
			if pol.ProfileForRole(name, r, pName, "status", false).Visible {
				v.VisibleProfiles = append(v.VisibleProfiles, pName)
			}
		}
		if v.Connectors == nil {
			v.Connectors = []string{}
		}
		if v.Classes == nil {
			v.Classes = map[string]config.Action{}
		}
		if v.Profiles == nil {
			v.Profiles = map[string]config.Action{}
		}
		if v.Rules == nil {
			v.Rules = []config.Rule{}
		}
		if v.Agents == nil {
			v.Agents = []string{}
		}
		roles = append(roles, v)
	}
	cs := []roleConnector{}
	for _, c := range conns {
		cn := cfg.Connectors[c]
		cs = append(cs, roleConnector{Name: c, Group: cn.Group, Tags: cn.Tags, Description: d.b.AgentDescription(c)})
	}
	ps := []roleProfile{}
	for _, pName := range profs {
		pr := cfg.Profiles[pName]
		ps = append(ps, roleProfile{Name: pName, Group: pr.Group, Connector: pr.Connector, Description: pr.Description})
	}
	groups := cfg.Groups
	if groups == nil {
		groups = map[string]config.Group{}
	}
	writeJSON(w, map[string]any{
		"roles": roles, "connectors": cs, "profiles": ps, "groups": groups,
		"classes": config.Classes, "profile_actions": config.ProfileActions, "has_profiles": len(cfg.Profiles) > 0,
	})
}

// putRole creates (?new=1) or changes a role. visible, when sent, is the set of connectors
// the role should see; the broker works out the selectors (config.RoleSelectors), keeping
// hand-written ones. connectors replaces the selectors as given instead. Fields left out
// keep what the role has; rules are always kept (the Tools page edits them).
func (d *Dashboard) putRole(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !validName.MatchString(name) {
		jsonError(w, http.StatusBadRequest, "names are letters, digits, '.', '_' and '-'")
		return
	}
	var body struct {
		Icon       *string                  `json:"icon"`
		Visible    *[]string                `json:"visible"`
		Connectors *[]string                `json:"connectors"`
		Classes    map[string]config.Action `json:"classes"`
		Profiles   map[string]config.Action `json:"profiles"`
	}
	if err := decode(r, &body); err != nil {
		jsonError(w, http.StatusBadRequest, "bad body: "+err.Error())
		return
	}
	cfg := d.b.Config()
	cur, exists := cfg.Roles[name]
	if exists && r.URL.Query().Get("new") != "" {
		jsonError(w, http.StatusConflict, "a role named "+name+" already exists; pick another name")
		return
	}
	e := roleEntry{Icon: cur.Icon, Connectors: cur.Connectors, Classes: cur.Classes, Profiles: cur.Profiles, Rules: cur.Rules}
	if body.Icon != nil {
		ic := strings.TrimSpace(*body.Icon)
		if !validIcon.MatchString(ic) {
			jsonError(w, http.StatusBadRequest, "invalid icon name")
			return
		}
		e.Icon = ic
	}
	switch {
	case body.Visible != nil:
		want := map[string]bool{}
		for _, c := range *body.Visible {
			if _, ok := cfg.Connectors[c]; !ok {
				jsonError(w, http.StatusNotFound, "no such connector: "+c)
				return
			}
			want[c] = true
		}
		e.Connectors = config.RoleSelectors(cur.Connectors, cfg.Connectors, want)
	case body.Connectors != nil:
		e.Connectors = *body.Connectors
	}
	if e.Connectors == nil {
		e.Connectors = []string{}
	}
	if body.Classes != nil {
		for k, a := range body.Classes {
			if config.Class(k).Rank() == len(config.Classes) || !validAction(a) {
				jsonError(w, http.StatusBadRequest, fmt.Sprintf("classes.%s: %q", k, a))
				return
			}
		}
		e.Classes = body.Classes
	}
	if body.Profiles != nil {
		for k, a := range body.Profiles {
			if !slices.Contains(config.ProfileActions, k) || !validAction(a) {
				jsonError(w, http.StatusBadRequest, fmt.Sprintf("profiles.%s: %q", k, a))
				return
			}
		}
		e.Profiles = body.Profiles
	}
	if len(e.Classes) == 0 {
		e.Classes = nil
	}
	if len(e.Profiles) == 0 {
		e.Profiles = nil
	}
	d.apply(w, "roles", name, e)
}

func validAction(a config.Action) bool {
	return a == config.Allow || a == config.Approve || a == config.Deny
}

// listFloors returns policy.floors (the global minimum actions across every role) along
// with known connector tool names and dashboard admin roles.
func (d *Dashboard) listFloors(w http.ResponseWriter, _ *http.Request) {
	cfg := d.b.Config()
	floors := cfg.Policy.Floors
	if floors == nil {
		floors = []config.Rule{}
	}
	tools := map[string][]string{}
	for _, name := range slices.Sorted(maps.Keys(cfg.Connectors)) {
		list := d.b.Tools(name)
		names := make([]string, 0, len(list.Tools))
		for _, t := range list.Tools {
			names = append(names, t.Name)
		}
		slices.Sort(names)
		tools[name] = names
	}
	adminRoles := cfg.Dashboard.AdminRoles
	if adminRoles == nil {
		adminRoles = []string{}
	}
	type roleChoice struct {
		Name   string   `json:"name"`
		Icon   string   `json:"icon,omitempty"`
		Agents []string `json:"agents"`
	}
	roleList := []roleChoice{}
	for _, name := range slices.Sorted(maps.Keys(cfg.Roles)) {
		if name == config.AnonymousRole {
			continue
		}
		ags := []string{}
		for _, a := range slices.Sorted(maps.Keys(cfg.Agents)) {
			if cfg.Agents[a].Role == name {
				ags = append(ags, a)
			}
		}
		roleList = append(roleList, roleChoice{Name: name, Icon: cfg.Roles[name].Icon, Agents: ags})
	}
	writeJSON(w, map[string]any{
		"floors":      floors,
		"tools":       tools,
		"admin_roles": adminRoles,
		"roles":       roleList,
	})
}

// putFloors replaces policy.floors in broker.yaml and reloads the broker.
func (d *Dashboard) putFloors(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Floors []config.Rule `json:"floors"`
	}
	if err := decode(r, &body); err != nil {
		jsonError(w, http.StatusBadRequest, "bad body: "+err.Error())
		return
	}
	cleaned := make([]config.Rule, 0, len(body.Floors))
	for i, f := range body.Floors {
		m := strings.TrimSpace(f.Match)
		if m == "" || !strings.Contains(m, "/") || strings.ContainsAny(m, "\r\n") {
			jsonError(w, http.StatusBadRequest, fmt.Sprintf("floor %d: pattern %q must be <plugin>/<tool> or profile/<name>/<action>", i+1, f.Match))
			return
		}
		if f.Action != config.Approve && f.Action != config.Deny {
			jsonError(w, http.StatusBadRequest, fmt.Sprintf("floor %d: action must be approve (Ask) or deny (Deny)", i+1))
			return
		}
		cleaned = append(cleaned, config.Rule{Match: m, Action: f.Action})
	}
	server.NoteAdmin(r).Detail = fmt.Sprintf("%d floor(s)", len(cleaned))
	var value any
	if len(cleaned) > 0 {
		value = cleaned
	}
	d.apply(w, "policy", "floors", value)
}

// deleteRole removes a role no agent uses.
func (d *Dashboard) deleteRole(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	cfg := d.b.Config()
	if _, ok := cfg.Roles[name]; !ok {
		jsonError(w, http.StatusNotFound, "no such role")
		return
	}
	if name == config.AnonymousRole {
		jsonError(w, http.StatusConflict, "anonymous is built in: it is what unidentified connections get")
		return
	}
	for a, ag := range cfg.Agents {
		if ag.Role == name {
			jsonError(w, http.StatusConflict, "agent "+a+" uses this role; give it another role first")
			return
		}
	}
	if !slices.Contains(cfg.Dashboard.AdminRoles, name) {
		d.apply(w, "roles", name, nil)
		return
	}
	data, err := os.ReadFile(cfg.Path)
	if err != nil {
		jsonError(w, http.StatusInternalServerError, err.Error())
		return
	}
	out, err := config.SetEntry(data, "roles", name, nil)
	if err != nil {
		jsonError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	kept := slices.DeleteFunc(slices.Clone(cfg.Dashboard.AdminRoles), func(r string) bool { return r == name })
	var arVal any
	if len(kept) > 0 {
		arVal = kept
	}
	out, err = config.SetEntry(out, "dashboard", "admin_roles", arVal)
	if err != nil {
		jsonError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	d.write(w, cfg.Path, out, config.Hash(data))
}

func hasRule(r config.Role, match string, action config.Action) bool {
	return slices.Contains(r.Rules, config.Rule{Match: match, Action: action})
}

// roleSeesProfile evaluates an edited config that is not saved yet.
func (d *Dashboard) roleSeesProfile(data []byte, role, profile string) (bool, error) {
	cfg, err := config.Parse(data, d.b.Config().Dir)
	if err != nil {
		return false, err
	}
	return policy.New(cfg).ProfileForRole(role, cfg.Roles[role], profile, "status", false).Visible, nil
}

// setRoleProfile toggles whether a role can see one profile with a profile/<name>/status
// rule, without touching its other per-action rules.
func (d *Dashboard) setRoleProfile(w http.ResponseWriter, r *http.Request) {
	roleName := r.PathValue("name")
	var body struct {
		Profile string `json:"profile"`
		Visible bool   `json:"visible"`
	}
	if err := decode(r, &body); err != nil {
		jsonError(w, http.StatusBadRequest, "bad body: "+err.Error())
		return
	}
	cfg := d.b.Config()
	role, ok := cfg.Roles[roleName]
	if !ok {
		jsonError(w, http.StatusNotFound, "no such role")
		return
	}
	pr, ok := cfg.Profiles[body.Profile]
	if !ok {
		jsonError(w, http.StatusNotFound, "no such profile")
		return
	}
	if body.Visible && pr.Connector != "" {
		if cn, ok := cfg.Connectors[pr.Connector]; !ok || !role.Sees(pr.Connector, cn) {
			jsonError(w, http.StatusConflict, "enable plugin "+pr.Connector+" on role "+roleName+" first")
			return
		}
	}
	data, err := os.ReadFile(cfg.Path)
	if err != nil {
		jsonError(w, http.StatusInternalServerError, err.Error())
		return
	}
	wildKey := "profile/" + body.Profile + "/*"
	statusKey := "profile/" + body.Profile + "/status"
	// The first matching rule decides, and SetRule updates a rule where it stands but puts a
	// new exact one first. So drop the status rule before adding one: a wildcard such as
	// profile/*/status above it would otherwise still win.
	out, err := config.SetRule(data, roleName, statusKey, "")
	if err == nil && body.Visible && hasRule(role, wildKey, config.Deny) {
		out, err = config.SetRule(out, roleName, wildKey, "")
	}
	var shown bool
	if err == nil {
		shown, err = d.roleSeesProfile(out, roleName, body.Profile)
	}
	if err == nil && shown != body.Visible {
		action := config.Deny // hides the profile whatever its other rules say
		if body.Visible {
			action = config.Allow
		}
		out, err = config.SetRule(out, roleName, statusKey, action)
	}
	if err != nil {
		jsonError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	state := "hidden"
	if body.Visible {
		state = "visible"
	}
	server.NoteAdmin(r).Detail = body.Profile + " → " + state
	d.write(w, cfg.Path, out, config.Hash(data))
}

// approvalSettings is the approvals section as the dashboard form edits it, in seconds.
type approvalSettings struct {
	Timeout    int `json:"timeout"`
	Wait       int `json:"wait"`
	CheckEvery int `json:"check_every"`
	Remind     int `json:"remind"`
}

func secs(d time.Duration) int { return int(d / time.Second) }

func (d *Dashboard) getApprovalSettings(w http.ResponseWriter, _ *http.Request) {
	a := d.b.Config().Approvals
	writeJSON(w, map[string]any{
		"settings": approvalSettings{secs(a.Timeout), secs(a.Wait), secs(a.CheckEvery), secs(a.Remind)},
		"defaults": approvalSettings{secs(config.DefaultApprovalTimeout), secs(config.DefaultApprovalWait), secs(config.DefaultCheckEvery), 0},
		"max":      approvalSettings{secs(config.MaxApprovalTimeout), secs(config.MaxApprovalWait), secs(config.MaxApprovalTimeout), secs(config.MaxApprovalTimeout)},
	})
}

// putApprovalSettings writes approvals.timeout, wait, check_every and remind; the rest of
// the section (notify, ntfy) and its comments stay as they are.
func (d *Dashboard) putApprovalSettings(w http.ResponseWriter, r *http.Request) {
	var s approvalSettings
	if err := decode(r, &s); err != nil {
		jsonError(w, http.StatusBadRequest, "bad body: "+err.Error())
		return
	}
	switch {
	case s.Timeout < 1 || s.Timeout > secs(config.MaxApprovalTimeout):
		jsonError(w, http.StatusBadRequest, "the timeout is between 1 second and 24 hours")
		return
	case s.Wait < 1 || s.Wait > secs(config.MaxApprovalWait):
		jsonError(w, http.StatusBadRequest, "a call waits between 1 second and 10 minutes")
		return
	case s.CheckEvery < 1 || s.CheckEvery > s.Timeout:
		jsonError(w, http.StatusBadRequest, "agents check between every second and once per timeout")
		return
	case s.Remind != 0 && (s.Remind < 10 || s.Remind > s.Timeout):
		jsonError(w, http.StatusBadRequest, "reminders are off (0) or every 10 seconds up to the timeout")
		return
	}
	cfg := d.b.Config()
	data, err := os.ReadFile(cfg.Path)
	if err != nil {
		jsonError(w, http.StatusInternalServerError, err.Error())
		return
	}
	out := data
	for _, kv := range []struct {
		key string
		n   int
	}{{"timeout", s.Timeout}, {"wait", s.Wait}, {"check_every", s.CheckEvery}, {"remind", s.Remind}} {
		var v any
		if kv.n > 0 {
			v = durText(kv.n)
		}
		if out, err = config.SetEntry(out, "approvals", kv.key, v); err != nil {
			jsonError(w, http.StatusUnprocessableEntity, err.Error())
			return
		}
	}
	d.write(w, cfg.Path, out, config.Hash(data))
}

// durText writes seconds the way a person would in broker.yaml: 90s, 2m, 1h.
func durText(n int) string {
	switch {
	case n%3600 == 0:
		return fmt.Sprintf("%dh", n/3600)
	case n%60 == 0:
		return fmt.Sprintf("%dm", n/60)
	}
	return fmt.Sprintf("%ds", n)
}
