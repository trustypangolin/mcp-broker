package config

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"

	"gopkg.in/yaml.v3"

	"github.com/trustypangolin/mcp-broker/internal/atomicfile"
)

// SetEntry returns data with section.key (a top-level mapping such as "connectors" or
// "agents") set to value, or removed when value is nil. Comments and the order of other
// entries are kept; the edited entry is re-encoded.
func SetEntry(data []byte, section, key string, value any) ([]byte, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, err
	}
	if doc.Kind == 0 { // empty file
		doc = yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{{Kind: yaml.MappingNode}}}
	}
	root := doc.Content[0]
	if root.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("config is not a mapping")
	}
	sec := lookup(root, section)
	if value == nil && (sec == nil || sec.Kind != yaml.MappingNode) {
		return data, nil // nothing there to remove
	}
	if value != nil && (sec == nil || sec.Kind != yaml.MappingNode || sec.Style&yaml.FlowStyle != 0) {
		// Missing, null (`profiles:`), or written inline (`profiles: {}`): replace with a
		// block mapping so the new entry reads like the rest of the file.
		n := &yaml.Node{Kind: yaml.MappingNode}
		if sec != nil && sec.Kind == yaml.MappingNode {
			n.Content = sec.Content
			n.LineComment = sec.LineComment
		}
		if sec == nil {
			root.Content = append(root.Content, &yaml.Node{Kind: yaml.ScalarNode, Value: section}, n)
			sec = n
		} else {
			*sec = *n
		}
	}

	idx := -1
	for i := 0; i+1 < len(sec.Content); i += 2 {
		if sec.Content[i].Value == key {
			idx = i
			break
		}
	}
	if value == nil {
		if idx >= 0 {
			sec.Content = append(sec.Content[:idx], sec.Content[idx+2:]...)
		}
	} else {
		var v yaml.Node
		if err := v.Encode(value); err != nil {
			return nil, err
		}
		if idx >= 0 {
			keepLayout(sec.Content[idx+1], &v)
			v.HeadComment, v.LineComment = sec.Content[idx+1].HeadComment, sec.Content[idx+1].LineComment
			sec.Content[idx+1] = &v
		} else {
			sec.Content = append(sec.Content, &yaml.Node{Kind: yaml.ScalarNode, Value: key}, &v)
		}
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

// SetFields returns data with field set to value inside each named entry of section
// (connectors.<key>.group, say), or removed when value is "". Everything else, comments
// included, is left as it was. Entries that don't exist are an error.
func SetFields(data []byte, section string, keys []string, field, value string) ([]byte, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, err
	}
	if doc.Kind == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, fmt.Errorf("config is not a mapping")
	}
	sec := lookup(doc.Content[0], section)
	if sec == nil || sec.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("no %s in the config", section)
	}
	for _, key := range keys {
		e := lookup(sec, key)
		if e == nil {
			return nil, fmt.Errorf("no %s.%s in the config", section, key)
		}
		if e.Kind == yaml.ScalarNode && e.Tag == "!!null" { // `name:` with no body
			*e = yaml.Node{Kind: yaml.MappingNode, LineComment: e.LineComment}
		}
		if e.Kind != yaml.MappingNode {
			return nil, fmt.Errorf("%s.%s is not a mapping", section, key)
		}
		idx := -1
		for i := 0; i+1 < len(e.Content); i += 2 {
			if e.Content[i].Value == field {
				idx = i
			}
		}
		switch {
		case value == "" && idx >= 0:
			e.Content = append(e.Content[:idx], e.Content[idx+2:]...)
		case value == "":
		case idx >= 0:
			v := e.Content[idx+1]
			v.Kind, v.Tag, v.Value, v.Style, v.Content = yaml.ScalarNode, "!!str", value, 0, nil
		default:
			// After description, if any, so the label sits near the top of the entry.
			at := 0
			if len(e.Content) >= 2 && e.Content[0].Value == "description" {
				at = 2
			}
			kv := []*yaml.Node{{Kind: yaml.ScalarNode, Value: field}, {Kind: yaml.ScalarNode, Tag: "!!str", Value: value}}
			e.Content = append(e.Content[:at], append(kv, e.Content[at:]...)...)
		}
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

// keepLayout carries what a person wrote in old over to its re-encoded replacement nw:
// comments on keys and values that are still there, and the quoting of scalars whose value
// didn't change. Mappings match by key, sequences by position.
func keepLayout(old, nw *yaml.Node) {
	if old == nil || nw == nil || old.Kind != nw.Kind {
		return
	}
	nw.HeadComment, nw.LineComment, nw.FootComment = old.HeadComment, old.LineComment, old.FootComment
	if nw.Kind != yaml.ScalarNode { // inline [a, b] / {a: b} or block, as the file had it
		nw.Style = nw.Style&^yaml.FlowStyle | old.Style&yaml.FlowStyle
	}
	switch nw.Kind {
	case yaml.ScalarNode:
		if old.Value == nw.Value {
			nw.Style = old.Style
		}
	case yaml.SequenceNode:
		for i := 0; i < len(nw.Content) && i < len(old.Content); i++ {
			keepLayout(old.Content[i], nw.Content[i])
		}
	case yaml.MappingNode:
		// Keys the file already had keep its order (Go maps encode sorted); new keys follow.
		var kept, added []*yaml.Node
		for j := 0; j+1 < len(old.Content); j += 2 {
			for i := 0; i+1 < len(nw.Content); i += 2 {
				if old.Content[j].Value == nw.Content[i].Value {
					k, ok := nw.Content[i], old.Content[j]
					k.HeadComment, k.LineComment, k.FootComment = ok.HeadComment, ok.LineComment, ok.FootComment
					keepLayout(old.Content[j+1], nw.Content[i+1])
					kept = append(kept, nw.Content[i], nw.Content[i+1])
					break
				}
			}
		}
		for i := 0; i+1 < len(nw.Content); i += 2 {
			if lookup(old, nw.Content[i].Value) == nil {
				added = append(added, nw.Content[i], nw.Content[i+1])
			}
		}
		nw.Content = append(kept, added...)
	}
}

func lookup(m *yaml.Node, key string) *yaml.Node {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i+1]
		}
	}
	return nil
}

// Hash identifies a version of the config text, so an editor can detect that the file
// changed underneath it.
func Hash(data []byte) string {
	h := sha256.Sum256(data)
	return hex.EncodeToString(h[:8])
}

// WriteFile validates data as a config for path and replaces the file with it, keeping the
// previous version as <path>.bak. If expectHash is set and the file on disk no longer
// matches it, nothing is written and ErrChanged is returned. Concurrent calls, from other
// broker processes too, take turns, so of two edits of the same version one gets ErrChanged.
func WriteFile(path string, data []byte, expectHash string) error {
	unlock, err := atomicfile.Lock(path)
	if err != nil {
		return err
	}
	defer unlock()
	old, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	if expectHash != "" && Hash(old) != expectHash {
		return ErrChanged
	}
	if _, err := Parse(data, filepath.Dir(path)); err != nil {
		return err
	}
	if old != nil {
		if err := os.WriteFile(path+".bak", old, 0o600); err != nil {
			return err
		}
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return atomicfile.Rename(tmp, path)
}

// ErrChanged reports a write refused because the file changed since it was read.
var ErrChanged = fmt.Errorf("the config file changed since it was loaded; reload and try again")
