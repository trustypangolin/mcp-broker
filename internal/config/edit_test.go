package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

const editBase = `# top comment
agents:
  a: {role: r}   # agent a
roles:
  r: {connectors: ["*"]}
connectors:
  # the first one
  one:
    command: one.exe
profiles: {}
`

type entry struct {
	Command string   `yaml:"command"`
	Args    []string `yaml:"args,omitempty"`
}

func TestSetEntryAddReplaceDelete(t *testing.T) {
	out, err := SetEntry([]byte(editBase), "connectors", "two", entry{Command: "two.exe", Args: []string{"-x"}})
	if err != nil {
		t.Fatal(err)
	}
	s := string(out)
	for _, want := range []string{"# top comment", "# agent a", "# the first one", "two:\n    command: two.exe\n    args:\n      - -x"} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q in:\n%s", want, s)
		}
	}
	cfg, err := Parse(out, "")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Connectors["two"].Command != "two.exe" || cfg.Connectors["one"].Command != "one.exe" {
		t.Fatalf("connectors: %+v", cfg.Connectors)
	}

	out, err = SetEntry(out, "connectors", "one", entry{Command: "uno.exe"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), "# the first one") || !strings.Contains(string(out), "uno.exe") {
		t.Fatalf("replace lost comment or value:\n%s", out)
	}

	out, err = SetEntry(out, "connectors", "one", nil)
	if err != nil {
		t.Fatal(err)
	}
	if cfg, _ = Parse(out, ""); len(cfg.Connectors) != 1 {
		t.Fatalf("delete: %+v", cfg.Connectors)
	}
}

func TestSetEntryIntoInlineOrMissingSection(t *testing.T) {
	out, err := SetEntry([]byte(editBase), "profiles", "p", map[string]string{"command": "p.exe"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), "profiles:\n  p:\n    command: p.exe") {
		t.Fatalf("got:\n%s", out)
	}
	out, err = SetEntry([]byte("agents: {}\n"), "connectors", "c", entry{Command: "c"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), "connectors:\n  c:\n    command: c") {
		t.Fatalf("got:\n%s", out)
	}
}

func TestWriteFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "broker.yaml")
	os.WriteFile(path, []byte(editBase), 0o600)
	h := Hash([]byte(editBase))

	if err := WriteFile(path, []byte("agents: {a: {role: missing}}\n"), h); err == nil {
		t.Fatal("invalid config written")
	}
	if err := WriteFile(path, []byte(editBase+"# v2\n"), "stale"); !errors.Is(err, ErrChanged) {
		t.Fatalf("stale hash: %v", err)
	}
	if err := WriteFile(path, []byte(editBase+"# v2\n"), h); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(path + ".bak"); string(b) != editBase {
		t.Fatal("backup not kept")
	}
	if b, _ := os.ReadFile(path); !strings.HasSuffix(string(b), "# v2\n") {
		t.Fatal("not written")
	}
}

func TestSetFieldsGroup(t *testing.T) {
	text := editBase + `  two:   # second
    description: Two
    command: two.exe
  three: {command: three.exe}
`
	text = strings.Replace(text, "profiles: {}\n", "", 1) + "profiles:\n  app:\n    command: app.exe\n"
	out, err := SetFields([]byte(text), "connectors", []string{"one", "two", "three"}, "group", "ArtCraft MCPs")
	if err != nil {
		t.Fatal(err)
	}
	s := string(out)
	for _, want := range []string{"# the first one", "# second", "description: Two\n    group: ArtCraft MCPs\n    command: two.exe"} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q in:\n%s", want, s)
		}
	}
	cfg, err := Parse(out, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"one", "two", "three"} {
		if cfg.Connectors[n].Group != "ArtCraft MCPs" {
			t.Errorf("%s: group %q", n, cfg.Connectors[n].Group)
		}
	}
	// Rename one, clear another.
	out, _ = SetFields(out, "connectors", []string{"one"}, "group", "Other")
	out, _ = SetFields(out, "connectors", []string{"two"}, "group", "")
	cfg, _ = Parse(out, "")
	if cfg.Connectors["one"].Group != "Other" || cfg.Connectors["two"].Group != "" || strings.Count(string(out), "group:") != 2 {
		t.Errorf("rename/clear:\n%s", out)
	}
	out, err = SetFields(out, "profiles", []string{"app"}, "group", "GPU")
	if err != nil {
		t.Fatal(err)
	}
	if cfg, _ = Parse(out, ""); cfg.Profiles["app"].Group != "GPU" {
		t.Errorf("profile group:\n%s", out)
	}
	if _, err := SetFields(out, "connectors", []string{"nope"}, "group", "x"); err == nil {
		t.Error("unknown entry accepted")
	}
	// A group name YAML would read as another type stays a string.
	out, _ = SetFields(out, "connectors", []string{"one"}, "group", "true")
	if cfg, err = Parse(out, ""); err != nil || cfg.Connectors["one"].Group != "true" {
		t.Errorf("quoted group: %v\n%s", err, out)
	}
}

func TestLaunchKey(t *testing.T) {
	base := ConnectorEntry{Command: "uvx", Args: []string{"proxy", "--profile", "a"}, Env: map[string]string{"X": "1"}}
	same := base
	same.Description, same.Group, same.Tags, same.IdleUnload = "other", "G", []string{"t"}, "5m"
	same.ToolClasses = map[string]string{"x": "read"}
	if base.LaunchKey() != same.LaunchKey() {
		t.Error("labels and policy changed the key")
	}
	for _, diff := range []ConnectorEntry{
		{Command: "uvx", Args: []string{"proxy", "--profile", "b"}, Env: map[string]string{"X": "1"}},
		{Command: "uvx", Args: []string{"proxy", "--profile", "a"}, Env: map[string]string{"X": "2"}},
		{Command: "uvx", Args: []string{"proxy", "--profile", "a"}, Env: map[string]string{"X": "1"}, Cwd: "elsewhere"},
		{Command: "uvx", Args: []string{"proxy", "--profile", "a"}, Env: map[string]string{"X": "1"}, EnvFile: "e.env"},
	} {
		if diff.LaunchKey() == base.LaunchKey() {
			t.Errorf("%+v keyed the same as the original", diff)
		}
	}
	if (ConnectorEntry{URL: "https://Host.example/mcp/"}).LaunchKey() != (ConnectorEntry{URL: "https://host.example/mcp"}).LaunchKey() {
		t.Error("URL case or trailing slash made a difference")
	}
	if (ConnectorEntry{URL: "https://h/mcp", Headers: map[string]string{"A": "1"}}).LaunchKey() == (ConnectorEntry{URL: "https://h/mcp"}).LaunchKey() {
		t.Error("headers ignored")
	}
	if (ConnectorEntry{Args: []string{}, Command: "x"}).LaunchKey() != (ConnectorEntry{Command: "x"}).LaunchKey() {
		t.Error("empty and missing args differ")
	}
}

func TestCheckWarnsDuplicateConnectors(t *testing.T) {
	cfg, err := Parse([]byte("connectors:\n  a: {command: x.exe}\n  b: {command: x.exe, description: again}\n  c: {command: y.exe}\n"), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var dups []string
	for _, i := range cfg.Check() {
		if strings.Contains(i.Msg, "same server") {
			dups = append(dups, i.String())
		}
	}
	if len(dups) != 1 || !strings.Contains(dups[0], "connectors.b") || !strings.Contains(dups[0], "same server as a") {
		t.Errorf("issues: %v", dups)
	}
}

func TestSetEntryDeletesFromInlineSection(t *testing.T) {
	text := "agents: {a: {role: r}, b: {role: r}}   # who\nroles: {r: {connectors: [\"*\"]}}\n"
	out, err := SetEntry([]byte(text), "agents", "b", nil)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := Parse(out, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, there := cfg.Agents["b"]; there || len(cfg.Agents) != 1 {
		t.Fatalf("b not removed:\n%s", out)
	}
	if !strings.Contains(string(out), "agents: {a: {role: r}}") {
		t.Errorf("layout changed:\n%s", out)
	}
	for _, text := range []string{"agents:\n", "roles: {}\n"} { // nothing to delete from
		if out, err := SetEntry([]byte(text), "agents", "b", nil); err != nil || string(out) != text {
			t.Errorf("SetEntry(%q) = %q, %v", text, out, err)
		}
	}
}

// Of several saves based on the same version, one wins and the rest are told.
func TestWriteFileConcurrentSavesLoseNothing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "broker.yaml")
	os.WriteFile(path, []byte(editBase), 0o600)
	const savers, rounds = 4, 25
	saved := map[string]bool{}
	for r := range rounds {
		base, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		errs := make([]error, savers)
		name := func(i int) string { return fmt.Sprintf("c%d_%d", r, i) }
		var wg sync.WaitGroup
		for i := range savers {
			out, err := SetEntry(base, "connectors", name(i), entry{Command: name(i)})
			if err != nil {
				t.Fatal(err)
			}
			wg.Go(func() { errs[i] = WriteFile(path, out, Hash(base)) })
		}
		wg.Wait()
		won := 0
		for i, err := range errs {
			switch {
			case err == nil:
				won++
				saved[name(i)] = true
			case !errors.Is(err, ErrChanged):
				t.Fatalf("round %d: %v", r, err)
			}
		}
		if won != 1 {
			t.Fatalf("round %d: %d saves of one version reported success", r, won)
		}
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	for name := range saved {
		if _, ok := cfg.Connectors[name]; !ok {
			t.Errorf("%s was reported saved but is missing", name)
		}
	}
}
