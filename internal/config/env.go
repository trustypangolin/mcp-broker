package config

import (
	"bufio"
	"errors"
	"fmt"
	"maps"
	"os"
	"sort"
	"strings"

	"github.com/trustypangolin/mcp-broker/internal/redact"
)

// ReadEnvFile parses KEY=VALUE lines. Blank lines and # comments are skipped, a leading
// "export " is allowed, and matching single or double quotes around the value are stripped.
func ReadEnvFile(path string) (map[string]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	env := map[string]string{}
	sc := bufio.NewScanner(f)
	line := 0
	for sc.Scan() {
		line++
		s := strings.TrimSpace(sc.Text())
		if s == "" || strings.HasPrefix(s, "#") {
			continue
		}
		s = strings.TrimPrefix(s, "export ")
		k, v, ok := strings.Cut(s, "=")
		k = strings.TrimSpace(k)
		if !ok || k == "" {
			return nil, fmt.Errorf("%s:%d: expected KEY=VALUE", path, line)
		}
		v = strings.TrimSpace(v)
		if len(v) >= 2 && (v[0] == '"' || v[0] == '\'') && v[len(v)-1] == v[0] {
			v = v[1 : len(v)-1]
		}
		env[k] = v
	}
	return env, sc.Err()
}

// Expand replaces ${NAME} from vars; "$$" is a literal "$". Unknown names are an error
// rather than an empty string, so a missing secret fails loudly at plan time.
func Expand(s string, vars map[string]string) (string, error) {
	return expand(s, func(name string) (string, error) {
		if v, ok := vars[name]; ok {
			return v, nil
		}
		return "", fmt.Errorf("undefined variable ${%s}", name)
	})
}

func expand(s string, lookup func(name string) (string, error)) (string, error) {
	if !strings.Contains(s, "$") {
		return s, nil
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] != '$' || i+1 >= len(s) {
			b.WriteByte(s[i])
			continue
		}
		switch s[i+1] {
		case '$':
			b.WriteByte('$')
			i++
		case '{':
			end := strings.IndexByte(s[i+2:], '}')
			if end < 0 {
				return "", errors.New("unterminated ${") // without s, which may hold a secret
			}
			v, err := lookup(s[i+2 : i+2+end])
			if err != nil {
				return "", err
			}
			b.WriteString(v)
			i += 2 + end
		default:
			b.WriteByte('$')
		}
	}
	return b.String(), nil
}

// Resolved is a connector or profile with env_file loaded and every ${NAME} expanded.
type Resolved struct {
	Command string
	Args    []string
	Cwd     string
	URL     string
	Env     map[string]string // only the variables the config names, not the broker's own env
	Headers map[string]string
	OAuth   *OAuth          // expanded; nil when the connector does not use OAuth
	Secret  map[string]bool // env keys whose values are secret
}

// EnvKeys lists env names for display, marking secret ones, never values.
func (r *Resolved) EnvKeys() []string {
	keys := make([]string, 0, len(r.Env))
	for k := range r.Env {
		if r.Secret[k] {
			keys = append(keys, k+" (redacted)")
		} else {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	return keys
}

// expandEnv returns the values ${NAME} stands for, given env_file and env (env wins). An
// env value may reference other variables, and its own name for the env_file value it
// replaces (API_KEY: "${API_KEY}"). env_file values are taken as they are.
func expandEnv(file, env map[string]string) (map[string]string, error) {
	vars := maps.Clone(file)
	if vars == nil {
		vars = map[string]string{}
	}
	done, open := map[string]bool{}, map[string]bool{}
	var value func(name string) (string, error)
	value = func(name string) (string, error) {
		raw, inline := env[name]
		if !inline || done[name] {
			if v, ok := vars[name]; ok {
				return v, nil
			}
			return "", fmt.Errorf("undefined variable ${%s}", name)
		}
		if open[name] {
			return "", fmt.Errorf("${%s} refers back to itself", name)
		}
		open[name] = true
		v, err := expand(raw, func(ref string) (string, error) {
			if ref != name {
				return value(ref)
			}
			if v, ok := file[name]; ok {
				return v, nil
			}
			return "", fmt.Errorf("${%s} refers to itself, and env_file has no %s", name, name)
		})
		if err != nil {
			return "", err
		}
		vars[name], done[name] = v, true
		return v, nil
	}
	for _, k := range sortedKeys(env) {
		if _, err := value(k); err != nil {
			return nil, fmt.Errorf("env %s: %w", k, err)
		}
	}
	return vars, nil
}

// resolve merges env_file and env (env wins), expands everything, and registers secret
// values with red so they can never be echoed back.
func resolve(envFile string, env map[string]string, command string, args []string, cwd, url string, headers map[string]string, red *redact.Redactor) (*Resolved, error) {
	var fileVars map[string]string
	if envFile != "" {
		var err error
		if fileVars, err = ReadEnvFile(envFile); err != nil {
			return nil, fmt.Errorf("env_file: %w", err)
		}
	}

	r := &Resolved{Env: map[string]string{}, Headers: map[string]string{}, Secret: map[string]bool{}}
	// Before anything can fail, so an error message can't carry a secret out.
	for _, m := range []map[string]string{fileVars, env} {
		for k, v := range m {
			if redact.IsSecretKey(k) {
				r.Secret[k] = true
				if _, inline := env[k]; !inline || !strings.Contains(v, "${") {
					red.Add(v) // not "${NAME}" itself, which messages and skills must show
				}
			}
		}
	}
	// env values may themselves reference other variables (e.g. VIRTUAL_ENV=${ROOT}\venv).
	vars, err := expandEnv(fileVars, env)
	if err != nil {
		return nil, err
	}
	for k, v := range vars {
		if _, inline := env[k]; !inline {
			// The child process also gets references inside env_file values expanded.
			if v, err = Expand(v, vars); err != nil {
				return nil, fmt.Errorf("env %s: %w", k, err)
			}
		}
		r.Env[k] = v
		if r.Secret[k] {
			red.Add(v) // the value may come from a variable whose own name isn't secret
		}
	}

	if r.Command, err = Expand(command, vars); err != nil {
		return nil, fmt.Errorf("command: %w", err)
	}
	if r.Cwd, err = Expand(cwd, vars); err != nil {
		return nil, fmt.Errorf("cwd: %w", err)
	}
	if r.URL, err = Expand(url, vars); err != nil {
		return nil, fmt.Errorf("url: %w", err)
	}
	for _, a := range args {
		ea, err := Expand(a, vars)
		if err != nil {
			return nil, fmt.Errorf("args: %w", err)
		}
		r.Args = append(r.Args, ea)
	}
	for k, v := range headers {
		ev, err := Expand(v, vars)
		if err != nil {
			return nil, fmt.Errorf("header %s: %w", k, err)
		}
		r.Headers[k] = ev
		red.Add(ev) // header values are always secret
		if after, ok := strings.CutPrefix(ev, "Bearer "); ok {
			red.Add(after)
		}
	}
	return r, nil
}

// Resolve loads the connector's env_file and expands its settings.
func (c Connector) Resolve(red *redact.Redactor) (*Resolved, error) {
	r, err := resolve(c.EnvFile, c.Env, c.Command, c.Args, c.Cwd, c.URL, c.Headers, red)
	settings, _ := c.OAuthSettings()
	if err != nil || settings == nil {
		return r, err
	}
	o := *settings
	for _, f := range []struct {
		name string
		v    *string
	}{{"client_id", &o.ClientID}, {"client_secret", &o.ClientSecret}, {"redirect_url", &o.RedirectURL}} {
		if *f.v, err = Expand(*f.v, r.Env); err != nil {
			return nil, fmt.Errorf("oauth.%s: %w", f.name, err)
		}
	}
	red.Add(o.ClientSecret)
	r.OAuth = &o
	return r, nil
}

// Resolve loads the profile's env_file and expands its settings.
func (p Profile) Resolve(red *redact.Redactor) (*Resolved, error) {
	return resolve(p.EnvFile, p.Env, p.Command, p.Args, p.Cwd, "", nil, red)
}
