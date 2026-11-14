package main

import (
	"fmt"
	"io"

	"github.com/trustypangolin/mcp-broker/internal/audit"
	"github.com/trustypangolin/mcp-broker/internal/config"
	"github.com/trustypangolin/mcp-broker/internal/redact"
	"github.com/trustypangolin/mcp-broker/internal/server"
)

// cliAudit records changes a CLI command makes itself (tokens.yaml, broker.yaml) rather
// than through a running broker, in the broker's audit log. Appending from a second process
// is safe: every line is one write to a file opened for append.
type cliAudit struct {
	log    *audit.Log
	stderr io.Writer
}

// openCLIAudit opens cfg's audit log before a command changes anything. With
// audit.on_error refuse, a log that can't be opened stops the command.
func openCLIAudit(cfg *config.Config, stderr io.Writer) (*cliAudit, error) {
	l, err := audit.Open(cfg.Audit.Path, redact.New())
	if err != nil {
		if cfg.Audit.OnError != config.AuditContinue {
			return nil, fmt.Errorf("%w; nothing was changed (audit.on_error: refuse)", err)
		}
		fmt.Fprintf(stderr, "warning: %v; continuing unaudited (audit.on_error: continue)\n", err)
	}
	return &cliAudit{log: l, stderr: stderr}, nil
}

// record writes one admin line for a change that has been made.
func (c *cliAudit) record(action, target, detail string, err error) {
	if c.log == nil {
		return
	}
	e := audit.Event{Kind: audit.KindAdmin, Action: action, Target: target, Detail: detail,
		Channel: server.ChanCLI, Source: "local", Outcome: audit.OutcomeRan}
	if err != nil {
		e.Outcome, e.Error = audit.OutcomeFailed, err.Error()
	}
	if werr := c.log.Write(e); werr != nil {
		fmt.Fprintf(c.stderr, "warning: the change was made but not recorded in the audit log: %v\n", werr)
	}
}

func (c *cliAudit) Close() {
	if c.log != nil {
		c.log.Close()
	}
}
