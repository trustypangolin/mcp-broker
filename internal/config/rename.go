package config

import (
	"bytes"
	"fmt"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/trustypangolin/mcp-broker/internal/glob"
)

// RenameAgent renames agents.<oldName> to agents.<newName>, keeping comments and layout.
func RenameAgent(data []byte, oldName, newName string) ([]byte, error) {
	return editDoc(data, func(root *yaml.Node) error {
		return renameKey(root, "agents", oldName, newName)
	})
}

// RenameRole renames roles.<oldName> to roles.<newName> and updates every agent whose
// role is oldName. Comments and layout are kept.
func RenameRole(data []byte, oldName, newName string) ([]byte, error) {
	return editDoc(data, func(root *yaml.Node) error {
		if err := renameKey(root, "roles", oldName, newName); err != nil {
			return err
		}
		if agents := lookup(root, "agents"); agents != nil && agents.Kind == yaml.MappingNode {
			for i := 0; i+1 < len(agents.Content); i += 2 {
				ag := agents.Content[i+1]
				if ag.Kind != yaml.MappingNode {
					continue
				}
				if rn := lookup(ag, "role"); rn != nil && rn.Kind == yaml.ScalarNode && rn.Value == oldName {
					rn.Value = newName
				}
			}
		}
		if dash := lookup(root, "dashboard"); dash != nil && dash.Kind == yaml.MappingNode {
			if ar := lookup(dash, "admin_roles"); ar != nil && ar.Kind == yaml.SequenceNode {
				for _, item := range ar.Content {
					if item.Kind == yaml.ScalarNode && item.Value == oldName {
						item.Value = newName
					}
				}
			}
		}
		return nil
	})
}

// RenameConnector renames connectors.<oldName> to connectors.<newName> and rewrites exact
// references in role connector selectors, role per-tool rules, and policy floors. Patterns
// are not rewritten (imap* may be meant for other connectors too), so a rename that would
// change whether one covers this connector is refused: it could drop a deny unnoticed.
func RenameConnector(data []byte, oldName, newName string) ([]byte, error) {
	return editDoc(data, func(root *yaml.Node) error {
		if moved := patternsMoved(root, oldName, newName); len(moved) > 0 {
			return fmt.Errorf("renaming %s to %s would change what these patterns cover, so edit them first: %s",
				oldName, newName, strings.Join(moved, ", "))
		}
		if err := renameKey(root, "connectors", oldName, newName); err != nil {
			return err
		}
		prefix := oldName + "/"
		newPrefix := newName + "/"
		if roles := lookup(root, "roles"); roles != nil && roles.Kind == yaml.MappingNode {
			for i := 0; i+1 < len(roles.Content); i += 2 {
				rl := roles.Content[i+1]
				if rl.Kind != yaml.MappingNode {
					continue
				}
				if conns := lookup(rl, "connectors"); conns != nil && conns.Kind == yaml.SequenceNode {
					for _, item := range conns.Content {
						if item.Kind != yaml.ScalarNode {
							continue
						}
						switch item.Value {
						case oldName:
							item.Value = newName
						case "!" + oldName:
							item.Value = "!" + newName
						}
					}
				}
				rewriteRulePrefix(lookup(rl, "rules"), prefix, newPrefix)
			}
		}
		if pol := lookup(root, "policy"); pol != nil && pol.Kind == yaml.MappingNode {
			rewriteRulePrefix(lookup(pol, "floors"), prefix, newPrefix)
		}
		if profs := lookup(root, "profiles"); profs != nil && profs.Kind == yaml.MappingNode {
			for i := 0; i+1 < len(profs.Content); i += 2 {
				pr := profs.Content[i+1]
				if pr.Kind != yaml.MappingNode {
					continue
				}
				if cn := lookup(pr, "connector"); cn != nil && cn.Kind == yaml.ScalarNode && cn.Value == oldName {
					cn.Value = newName
				}
			}
		}
		return nil
	})
}

// patternsMoved lists the selectors, rules and floors that RenameConnector leaves as written
// but that would treat the connector differently under its new name.
func patternsMoved(root *yaml.Node, oldName, newName string) []string {
	var moved []string
	rules := func(where string, seq *yaml.Node) {
		if seq == nil || seq.Kind != yaml.SequenceNode {
			return
		}
		for _, it := range seq.Content {
			if it.Kind != yaml.MappingNode {
				continue
			}
			m := lookup(it, "match")
			if m == nil || strings.HasPrefix(m.Value, oldName+"/") {
				continue // rewritten
			}
			if !glob.SamePrefix(m.Value, oldName+"/", newName+"/") {
				moved = append(moved, fmt.Sprintf("%s %q", where, m.Value))
			}
		}
	}
	if roles := lookup(root, "roles"); roles != nil && roles.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(roles.Content); i += 2 {
			name, rl := roles.Content[i].Value, roles.Content[i+1]
			if rl.Kind != yaml.MappingNode {
				continue
			}
			if conns := lookup(rl, "connectors"); conns != nil && conns.Kind == yaml.SequenceNode {
				for _, item := range conns.Content {
					s := strings.TrimPrefix(item.Value, "!")
					if s == oldName || strings.HasPrefix(s, "tag:") || strings.HasPrefix(s, "group:") {
						continue
					}
					if glob.Match(s, oldName) != glob.Match(s, newName) {
						moved = append(moved, fmt.Sprintf("roles.%s.connectors %q", name, item.Value))
					}
				}
			}
			rules("roles."+name+".rules", lookup(rl, "rules"))
		}
	}
	if pol := lookup(root, "policy"); pol != nil && pol.Kind == yaml.MappingNode {
		rules("policy.floors", lookup(pol, "floors"))
	}
	return moved
}

func rewriteRulePrefix(seq *yaml.Node, oldPrefix, newPrefix string) {
	if seq == nil || seq.Kind != yaml.SequenceNode {
		return
	}
	for _, it := range seq.Content {
		if it.Kind != yaml.MappingNode {
			continue
		}
		if m := lookup(it, "match"); m != nil && m.Kind == yaml.ScalarNode && strings.HasPrefix(m.Value, oldPrefix) {
			m.Value = newPrefix + strings.TrimPrefix(m.Value, oldPrefix)
		}
	}
}

func renameKey(root *yaml.Node, section, oldName, newName string) error {
	sec := lookup(root, section)
	if sec == nil || sec.Kind != yaml.MappingNode {
		return fmt.Errorf("no %s in the config", section)
	}
	oldIdx := -1
	for i := 0; i+1 < len(sec.Content); i += 2 {
		switch sec.Content[i].Value {
		case oldName:
			oldIdx = i
		case newName:
			return fmt.Errorf("%s.%s already exists", section, newName)
		}
	}
	if oldIdx < 0 {
		return fmt.Errorf("no %s.%s in the config", section, oldName)
	}
	sec.Content[oldIdx].Value = newName
	return nil
}

func editDoc(data []byte, fn func(root *yaml.Node) error) ([]byte, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, err
	}
	if doc.Kind == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, fmt.Errorf("config is not a mapping")
	}
	if err := fn(doc.Content[0]); err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(&doc); err != nil {
		return nil, err
	}
	enc.Close()
	return buf.Bytes(), nil
}
