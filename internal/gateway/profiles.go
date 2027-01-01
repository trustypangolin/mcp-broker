package gateway

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/trustypangolin/mcp-broker/internal/approval"
	"github.com/trustypangolin/mcp-broker/internal/audit"
	"github.com/trustypangolin/mcp-broker/internal/config"
	"github.com/trustypangolin/mcp-broker/internal/identity"
	"github.com/trustypangolin/mcp-broker/internal/policy"
	"github.com/trustypangolin/mcp-broker/internal/supervisor"
)

type profileInfo struct {
	Name        string           `json:"name"`
	Description string           `json:"description,omitempty"`
	Connector   string           `json:"connector,omitempty"`
	State       supervisor.State `json:"state"`
	Ports       []int            `json:"ports,omitempty"`
}

func (g *Gateway) profileVisible(agent, name string) bool {
	if _, ok := g.st().cfg.Profiles[name]; !ok || g.opts.Supervisor == nil {
		return false
	}
	return g.st().pol.Profile(agent, name, "status", false).Visible
}

func (g *Gateway) listProfiles(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	id := g.opts.Identity(req)
	out := []profileInfo{}
	if g.opts.Supervisor != nil {
		cfg := g.st().cfg
		for _, st := range g.opts.Supervisor.List() {
			if g.profileVisible(id.Agent, st.Profile) {
				out = append(out, profileInfo{st.Profile, st.Description, cfg.Profiles[st.Profile].Connector, st.State, st.Ports})
			}
		}
	}
	return jsonResult(map[string]any{"profiles": out}), nil
}

type profileArgs struct {
	Name        string `json:"name"`
	Action      string `json:"action"`
	Tail        int    `json:"tail"`
	For         string `json:"for"`
	KillForeign bool   `json:"kill_foreign"`
	ApprovalID  string `json:"approval_id"`
}

func (g *Gateway) profileTool(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	var a profileArgs
	if err := decodeArgs(req, &a); err != nil {
		return textResult(true, "%v", err), nil
	}
	id := g.opts.Identity(req)
	ev := audit.Event{Kind: audit.KindToolCall, Agent: id.Agent, Source: id.Source.String(), Profile: a.Name, Action: a.Action}
	if !g.profileVisible(id.Agent, a.Name) {
		ev.Decision, ev.Detail, ev.Outcome = string(config.Deny), "profile not visible", audit.OutcomeRefused
		g.write(ev)
		return textResult(true, "unknown profile %q", a.Name), nil // hidden and missing look alike
	}
	sup := g.opts.Supervisor
	// gate writes refusals itself; an action it lets through is written here once it has
	// run, as ran or (with failErr) failed.
	var failErr error
	defer func() {
		if ev.Outcome != audit.OutcomeRan {
			return
		}
		if failErr != nil {
			ev.Outcome, ev.Error = audit.OutcomeFailed, g.red.String(failErr.Error())
		}
		g.write(ev)
	}()

	// Refuse before planning: a plan, and what blocks it, shows commands, paths and PIDs.
	// The gates below decide again, knowing what the plan exposes, which can only be stricter.
	switch a.Action {
	case "start", "update", "stop":
		action := a.Action
		if action == "stop" && a.KillForeign {
			action = "kill_foreign"
		}
		if dec := g.st().pol.Profile(id.Agent, a.Name, action, false); dec.Action == config.Deny {
			return g.refuseProfile(&ev, id, a, action, dec), nil
		}
	}

	switch a.Action {
	case "status":
		if res := g.gate(ctx, req, id, &ev, a, "status", supervisor.Plan{}); res != nil {
			return res, nil
		}
		return jsonResult(sup.Status(a.Name)), nil

	case "logs":
		if res := g.gate(ctx, req, id, &ev, a, "logs", supervisor.Plan{}); res != nil {
			return res, nil
		}
		n := a.Tail
		if n <= 0 {
			n = 100
		}
		lines := sup.Logs(a.Name, min(n, 1000))
		if len(lines) == 0 {
			return textResult(false, "no output yet for %s", a.Name), nil
		}
		return textResult(false, "%s", strings.Join(lines, "\n")), nil

	case "plan":
		if res := g.gate(ctx, req, id, &ev, a, "plan", supervisor.Plan{}); res != nil {
			return res, nil
		}
		what := a.For
		if what == "" {
			what = "start"
		}
		pl, err := sup.Plan(a.Name, what)
		if err != nil {
			failErr = err
			return textResult(true, "%v", err), nil
		}
		res := textResult(false, "%s", pl.Text())
		res.StructuredContent = pl
		return res, nil

	case "start", "update":
		pl, err := sup.Plan(a.Name, a.Action)
		if err != nil {
			return textResult(true, "%v", err), nil
		}
		if len(pl.Blocking) > 0 {
			ev.Decision, ev.Detail, ev.Outcome = "blocked", strings.Join(pl.Blocking, "; "), audit.OutcomeRefused
			g.write(ev)
			msg := pl.Text()
			if g.st().pol.Profile(id.Agent, a.Name, "plan", false).Action != config.Allow {
				msg = fmt.Sprintf("cannot %s %s: %s", a.Action, a.Name, ev.Detail) // it may not see the plan itself
			}
			if pl.ForeignPID != 0 {
				msg += "\nTo free the port, call profile with action stop and kill_foreign true (the user must approve)."
			}
			return textResult(true, "%s", msg), nil
		}
		if res := g.gate(ctx, req, id, &ev, a, a.Action, pl); res != nil {
			return res, nil
		}
		var st supervisor.Status
		if a.Action == "start" {
			st, err = sup.Start(a.Name)
		} else {
			st, err = sup.Update(a.Name)
		}
		if err != nil {
			failErr = err
			return textResult(true, "%s %s failed: %s", a.Action, a.Name, g.red.String(err.Error())), nil
		}
		res := jsonResult(st)
		res.Content = []mcp.Content{&mcp.TextContent{Text: fmt.Sprintf("%s %s: %s (pid %d). Poll profile status until it is ready; logs shows its output.", a.Action, a.Name, st.State, st.PID)}}
		return res, nil

	case "stop":
		if a.KillForeign {
			pl, err := sup.Plan(a.Name, "start")
			if err != nil {
				return textResult(true, "%v", err), nil
			}
			if pl.ForeignPID == 0 {
				return textResult(true, "no foreign process holds a port of %s", a.Name), nil
			}
			pl.Hash += ":" + strconv.Itoa(pl.ForeignPID) // the approval names this PID
			if res := g.gate(ctx, req, id, &ev, a, "kill_foreign", pl); res != nil {
				return res, nil
			}
			if err := sup.KillForeign(a.Name, pl.ForeignPID); err != nil {
				failErr = err
				return textResult(true, "%v", err), nil
			}
			return textResult(false, "killed pid %d (%s), which held a port of %s", pl.ForeignPID, pl.ForeignPath, a.Name), nil
		}
		pl, err := sup.Plan(a.Name, "stop")
		if err != nil {
			return textResult(true, "%v", err), nil
		}
		if len(pl.Blocking) > 0 {
			msg := strings.Join(pl.Blocking, "; ")
			if start, err := sup.Plan(a.Name, "start"); err == nil && start.ForeignPID != 0 {
				msg += fmt.Sprintf(". Its port is held by pid %d (%s), which the broker did not start; use kill_foreign to stop it (needs approval).", start.ForeignPID, start.ForeignPath)
			}
			return textResult(true, "%s", msg), nil
		}
		if res := g.gate(ctx, req, id, &ev, a, "stop", pl); res != nil {
			return res, nil
		}
		st, err := sup.Stop(ctx, a.Name)
		if err != nil && !errors.Is(err, supervisor.ErrNotRunning) {
			failErr = err
			return textResult(true, "stop %s: %s", a.Name, err), nil
		}
		return jsonResult(st), nil
	}
	return textResult(true, "unknown action %q (want status, logs, plan, start, stop or update)", a.Action), nil
}

// gate applies policy to a profile action and, when it says approve, gets the approval.
// It returns nil when the action may go ahead, else the result to send back.
func (g *Gateway) gate(ctx context.Context, req *mcp.CallToolRequest, id identity.Identity, ev *audit.Event, a profileArgs, action string, pl supervisor.Plan) *mcp.CallToolResult {
	what := fmt.Sprintf("profile %s %s", action, a.Name)
	if res := g.auditBlocked(what); res != nil {
		return res
	}
	dec := g.st().pol.Profile(id.Agent, a.Name, action, pl.NetworkExposed)
	ev.Decision, ev.Detail = string(dec.Action), dec.Reason
	switch dec.Action {
	case config.Allow:
		ev.Outcome = audit.OutcomeRan // written by profileTool once the action has run
		return nil
	case config.Approve:
		summary := fmt.Sprintf("%s wants to %s", id.Agent, pl.Summary())
		if action == "kill_foreign" {
			summary = fmt.Sprintf("%s wants to kill pid %d (%s), which holds a port of %s and was not started by the broker", id.Agent, pl.ForeignPID, pl.ForeignPath, a.Name)
		}
		res, ch, outcome := g.approveFor(ctx, req, id, approvalSpec{
			plan: approval.Plan{
				Kind: "profile." + action, Agent: id.Agent, Profile: a.Name, Action: action, ArgsHash: pl.Hash,
				Summary: g.red.String(summary), Detail: g.red.String(pl.Text()), Reason: dec.Reason,
			},
			approvalID: a.ApprovalID,
			label:      action + " " + a.Name,
			retry:      "call profile again with the same name and action",
		})
		ev.Channel = string(ch)
		if outcome != "" {
			ev.Detail, ev.Outcome = "not approved", outcome
			g.write(*ev)
			return res
		}
		if res := g.auditBlocked(what); res != nil {
			return res
		}
		ev.Detail, ev.Outcome = "approved", audit.OutcomeRan
		return nil
	}
	return g.refuseProfile(ev, id, a, action, dec)
}

// refuseProfile records and returns the answer to a profile action that policy denies.
func (g *Gateway) refuseProfile(ev *audit.Event, id identity.Identity, a profileArgs, action string, dec policy.Decision) *mcp.CallToolResult {
	ev.Decision, ev.Detail, ev.Outcome = string(config.Deny), dec.Reason, audit.OutcomeRefused
	g.write(*ev)
	return textResult(true, "%s %s is not allowed for %s (%s)", action, a.Name, id.Agent, dec.Reason)
}
