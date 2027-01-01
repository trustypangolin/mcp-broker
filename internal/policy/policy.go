// Package policy decides, for an agent and a tool call or profile action, whether to allow,
// ask for approval, or deny. It implements docs/PERMISSIONS.md sections 3 to 6.
package policy

import (
	"fmt"
	"slices"
	"strings"

	"github.com/trustypangolin/mcp-broker/internal/config"
	"github.com/trustypangolin/mcp-broker/internal/glob"
)

// Decision is the outcome for one call.
type Decision struct {
	Action config.Action
	Class  config.Class // empty for profile actions
	// Visible is false when the agent may not even know the target exists. Callers report
	// invisible targets as unknown, not as forbidden.
	Visible bool
	Reason  string // human-readable trail, safe to show the user and write to the audit log
	// Floor is the strictest global floor that matches, whether or not it changed the
	// decision: no role rule can make the call laxer than this. Empty when none matches.
	Floor config.Action
}

// Engine evaluates policy against one loaded config. Reloading the config means building a
// new Engine; an Engine never changes.
type Engine struct {
	cfg *config.Config
}

// New returns an Engine for cfg.
func New(cfg *config.Config) *Engine { return &Engine{cfg: cfg} }

// Role returns the role name and role for an agent. Unknown or empty agent names get the
// anonymous role.
func (e *Engine) Role(agent string) (string, config.Role) {
	if a, ok := e.cfg.Agents[agent]; ok {
		if r, ok := e.cfg.Roles[a.Role]; ok {
			return a.Role, r
		}
	}
	return config.AnonymousRole, e.cfg.Roles[config.AnonymousRole]
}

// Channels lists where an agent's approvals may be answered. Anonymous gets none, so any
// approve decision for it is effectively a deny.
func (e *Engine) Channels(agent string) []config.Channel {
	if a, ok := e.cfg.Agents[agent]; ok {
		return a.Approvals
	}
	return nil
}

// Visible reports whether agent may see connector at all.
func (e *Engine) Visible(agent, connector string) bool {
	cn, ok := e.cfg.Connectors[connector]
	if !ok {
		return false
	}
	_, r := e.Role(agent)
	return r.Sees(connector, cn)
}

// VisibleConnectors lists the connectors agent may see, sorted.
func (e *Engine) VisibleConnectors(agent string) []string {
	_, r := e.Role(agent)
	return e.VisibleConnectorsForRole(r)
}

// VisibleConnectorsForRole lists the connectors role may see, sorted.
func (e *Engine) VisibleConnectorsForRole(role config.Role) []string {
	var out []string
	for name, cn := range e.cfg.Connectors {
		if role.Sees(name, cn) {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

// Tool decides a downstream tool call for an agent.
func (e *Engine) Tool(agent, connector, tool string, ann Annotations) Decision {
	roleName, role := e.Role(agent)
	return e.ToolForRole(roleName, role, connector, tool, ann)
}

// ToolForRole decides a downstream tool call for a specific role.
func (e *Engine) ToolForRole(roleName string, role config.Role, connector, tool string, ann Annotations) Decision {
	cn, ok := e.cfg.Connectors[connector]
	if !ok || !role.Sees(connector, cn) {
		return Decision{Action: config.Deny, Reason: fmt.Sprintf("role %s: connector %s not granted", roleName, connector)}
	}

	class := Classify(cn, tool, ann)
	key := connector + "/" + tool
	d := Decision{Class: class, Visible: true}
	r, ruled := firstRule(role.Rules, key)
	if ruled && cn.Template != "" && hasPrefixFold(r.Match, connector+"/") {
		decideRule(&d, roleName, role, r, true) // names this connector: overrides its template
	} else if cn.Template != "" {
		decideTemplate(&d, roleName, role, cn.Template, tool, r, ruled)
	} else {
		decideRule(&d, roleName, role, r, ruled)
	}
	e.applyFloors(&d, key)
	if cn.Template != "" {
		e.applyTemplateFloors(&d, cn.Template, tool)
	}
	return d
}

// TemplateToolForRole evaluates what a template-level rule (or role class default) does
// for a tool on templateName, before any per-connector override.
func (e *Engine) TemplateToolForRole(roleName string, role config.Role, templateName, tool string, class config.Class) Decision {
	d := Decision{Class: class, Visible: true}
	// Of the other rules and floors, only wildcards that cover any connector count here. No
	// connector has this name, so t*/* doesn't match it the way it would "template:".
	anyKey := "\x00/" + tool
	r, ruled := firstRule(role.Rules, anyKey)
	decideTemplate(&d, roleName, role, templateName, tool, r, ruled)
	e.applyFloors(&d, anyKey)
	e.applyTemplateFloors(&d, templateName, tool)
	return d
}

// decideRule applies rule r, or the class default when none matched.
func decideRule(d *Decision, roleName string, role config.Role, r config.Rule, ruled bool) {
	if ruled {
		d.Action = r.Action
		d.Reason = fmt.Sprintf("role %s: rule %s → %s", roleName, r.Match, r.Action)
		return
	}
	d.Action = actionOrDeny(role.Classes, string(d.Class))
	d.Reason = fmt.Sprintf("role %s: class %s → %s", roleName, d.Class, d.Action)
}

// decideTemplate applies the first rule written for the template. A wildcard rule that
// matches too (such as */*) can make the result stricter but not laxer, so neither a deny
// on the template nor one on the wildcard is ever lost to the other.
func decideTemplate(d *Decision, roleName string, role config.Role, template, tool string, wild config.Rule, ruled bool) {
	key := "template:" + template + "/" + tool
	i := slices.IndexFunc(role.Rules, func(r config.Rule) bool { return isTemplateRule(r) && glob.Match(r.Match, key) })
	if i < 0 {
		decideRule(d, roleName, role, wild, ruled)
		return
	}
	t := role.Rules[i]
	d.Action = t.Action
	d.Reason = fmt.Sprintf("role %s: template %s → %s", roleName, t.Match, t.Action)
	if ruled {
		if next := config.Stricter(d.Action, wild.Action); next != d.Action {
			d.Action = next
			d.Reason += fmt.Sprintf("; rule %s → %s", wild.Match, wild.Action)
		}
	}
}

func isTemplateRule(r config.Rule) bool { return hasPrefixFold(r.Match, "template:") }

// hasPrefixFold is strings.HasPrefix ignoring case, as glob.Match does.
func hasPrefixFold(s, prefix string) bool {
	return strings.HasPrefix(strings.ToLower(s), strings.ToLower(prefix))
}

// Profile decides a profile action ("status", "start", ...). networkExposed is the plan's
// resolved exposure, not just the config flag, so a --listen 0.0.0.0 argument counts too.
func (e *Engine) Profile(agent, profile, action string, networkExposed bool) Decision {
	roleName, role := e.Role(agent)
	return e.ProfileForRole(roleName, role, profile, action, networkExposed)
}

// ProfileForRole decides a profile action for a specific role. If the profile is linked
// to a connector, the role must also be able to see that connector.
func (e *Engine) ProfileForRole(roleName string, role config.Role, profile, action string, networkExposed bool) Decision {
	pr, ok := e.cfg.Profiles[profile]
	if !ok {
		return Decision{Action: config.Deny, Reason: fmt.Sprintf("unknown profile %s", profile)}
	}
	if pr.Connector != "" {
		cn, ok := e.cfg.Connectors[pr.Connector]
		if !ok || !role.Sees(pr.Connector, cn) {
			return Decision{Action: config.Deny, Visible: false, Reason: fmt.Sprintf("role %s: linked plugin %s not granted", roleName, pr.Connector)}
		}
	}

	key := "profile/" + profile + "/" + action
	d := Decision{Visible: profileVisible(role, profile)}
	if r, ok := firstRule(role.Rules, key); ok {
		d.Action = r.Action
		d.Reason = fmt.Sprintf("role %s: rule %s → %s", roleName, r.Match, r.Action)
	} else {
		d.Action = actionOrDeny(role.Profiles, action)
		d.Reason = fmt.Sprintf("role %s: profiles.%s → %s", roleName, action, d.Action)
	}
	e.applyFloors(&d, key)

	// Hard guards (docs/PERMISSIONS.md section 6): not configurable.
	if (action == "start" && networkExposed) || action == "kill_foreign" {
		if next := config.Stricter(d.Action, config.Approve); next != d.Action {
			d.Action = next
			d.Reason += "; hard guard → approve"
		}
	}
	return d
}

// profileVisible: an agent sees a profile when it may at least ask for its status.
func profileVisible(role config.Role, profile string) bool {
	statusKey := "profile/" + profile + "/status"
	if r, ok := firstRule(role.Rules, statusKey); ok {
		return r.Action != config.Deny
	}
	return actionOrDeny(role.Profiles, "status") != config.Deny
}

func (e *Engine) applyFloors(d *Decision, key string) { applyFloors(d, e.cfg.Policy.Floors, key) }

// applyTemplateFloors applies only the floors written for a template: t*/* is about
// connectors whose names start with t, not about every "template:" key.
func (e *Engine) applyTemplateFloors(d *Decision, template, tool string) {
	floors := slices.DeleteFunc(slices.Clone(e.cfg.Policy.Floors), func(r config.Rule) bool { return !isTemplateRule(r) })
	applyFloors(d, floors, "template:"+template+"/"+tool)
}

func applyFloors(d *Decision, floors []config.Rule, key string) {
	for _, f := range floors {
		if !glob.Match(f.Match, key) {
			continue
		}
		if d.Floor == "" {
			d.Floor = f.Action
		} else {
			d.Floor = config.Stricter(d.Floor, f.Action)
		}
		if next := config.Stricter(d.Action, f.Action); next != d.Action {
			d.Action = next
			d.Reason += fmt.Sprintf("; floor %s → %s", f.Match, f.Action)
		}
	}
}

func firstRule(rules []config.Rule, key string) (config.Rule, bool) {
	for _, r := range rules {
		if glob.Match(r.Match, key) {
			return r, true
		}
	}
	return config.Rule{}, false
}

// actionOrDeny is m[k], or deny when k is missing or its action isn't one we know: callers
// let anything that is neither approve nor deny through.
func actionOrDeny(m map[string]config.Action, k string) config.Action {
	if a := m[k]; a == config.Allow || a == config.Approve {
		return a
	}
	return config.Deny
}
