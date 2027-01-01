package dashboard

import (
	"fmt"
	"maps"
	"net"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/trustypangolin/mcp-broker/internal/config"
	"github.com/trustypangolin/mcp-broker/internal/server"
)

type rawAuthYAML struct {
	Server struct {
		Listen          string `yaml:"listen"`
		FirewallProfile string `yaml:"firewall_profile"`
		TLS             struct {
			CertFile string `yaml:"cert_file"`
			KeyFile  string `yaml:"key_file"`
		} `yaml:"tls"`
		TokensFile     string `yaml:"tokens_file"`
		MaxResultBytes int    `yaml:"max_result_bytes"`
	} `yaml:"server"`
	Dashboard struct {
		TokenFile string `yaml:"token_file"`
	} `yaml:"dashboard"`
}

func readRawAuth(path string) rawAuthYAML {
	var raw rawAuthYAML
	if b, err := os.ReadFile(path); err == nil {
		_ = yaml.Unmarshal(b, &raw)
	}
	return raw
}

func prefixesToStrings(ps []config.Prefix) []string {
	out := make([]string, 0, len(ps))
	for _, p := range ps {
		out = append(out, p.String())
	}
	return out
}

func parsePrefixList(in []string, field string) ([]string, []config.Prefix, error) {
	cleaned := make([]string, 0, len(in))
	pfxs := make([]config.Prefix, 0, len(in))
	seen := map[string]bool{}
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		p, err := config.ParsePrefix(s)
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %w", field, err)
		}
		norm := p.String()
		if seen[norm] {
			continue
		}
		seen[norm] = true
		cleaned = append(cleaned, s)
		pfxs = append(pfxs, p)
	}
	if len(cleaned) == 0 {
		return nil, nil, fmt.Errorf("%s: at least one CIDR or IP address is required", field)
	}
	return cleaned, pfxs, nil
}

func (d *Dashboard) getAuth(w http.ResponseWriter, r *http.Request) {
	cfg := d.b.Config()
	raw := readRawAuth(cfg.Path)
	sess, _ := d.sessionOf(r)
	clientIP := ""
	if src, ok := remoteAddr(r); ok {
		clientIP = src.String()
	}
	adminRoles := cfg.Dashboard.AdminRoles
	if adminRoles == nil {
		adminRoles = []string{}
	}
	roles := []string{}
	for _, name := range slices.Sorted(maps.Keys(cfg.Roles)) {
		if name != config.AnonymousRole {
			roles = append(roles, name)
		}
	}
	writeJSON(w, map[string]any{
		"client_ip": clientIP,
		"server": map[string]any{
			"listen":                cfg.Server.Listen,
			"allowed_sources":       prefixesToStrings(cfg.Server.AllowedSources),
			"firewall_profile":      cfg.Server.FirewallProfile,
			"tls_cert_file":         raw.Server.TLS.CertFile,
			"tls_key_file":          raw.Server.TLS.KeyFile,
			"tokens_file":           raw.Server.TokensFile,
			"tokens_file_effective": cfg.Server.TokensFile,
			"max_result_bytes":      cfg.Server.MaxResultBytes,
		},
		"dashboard": map[string]any{
			"admin_from":           prefixesToStrings(cfg.Dashboard.AdminFrom),
			"token_file":           raw.Dashboard.TokenFile,
			"token_file_effective": cfg.Dashboard.TokenFile,
			"admin_roles":          adminRoles,
		},
		"roles": roles,
		"session": map[string]any{
			"agent": sess.agent,
			"role":  d.sessionRole(sess),
		},
	})
}

func (d *Dashboard) putAuthServer(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Listen          string   `json:"listen"`
		AllowedSources  []string `json:"allowed_sources"`
		FirewallProfile string   `json:"firewall_profile"`
		TLSCertFile     string   `json:"tls_cert_file"`
		TLSKeyFile      string   `json:"tls_key_file"`
		TokensFile      string   `json:"tokens_file"`
		MaxResultBytes  int      `json:"max_result_bytes"`
	}
	if err := decode(r, &body); err != nil {
		jsonError(w, http.StatusBadRequest, "bad body: "+err.Error())
		return
	}
	body.Listen = strings.TrimSpace(body.Listen)
	if _, port, err := net.SplitHostPort(body.Listen); err != nil {
		jsonError(w, http.StatusBadRequest, "listen: "+err.Error())
		return
	} else if n, err := strconv.Atoi(port); err != nil || n < 0 || n > 65535 {
		jsonError(w, http.StatusBadRequest, fmt.Sprintf("listen: invalid port %q", port))
		return
	}
	cleaned, pfxs, err := parsePrefixList(body.AllowedSources, "allowed_sources")
	if err != nil {
		jsonError(w, http.StatusBadRequest, err.Error())
		return
	}
	if src, ok := remoteAddr(r); ok && !config.ContainsAddr(pfxs, src) {
		jsonError(w, http.StatusBadRequest, "your current address ("+src.String()+") must remain in allowed_sources")
		return
	}
	fp := strings.TrimSpace(body.FirewallProfile)
	if fp == "" {
		fp = "private"
	}
	if fp != "private" && fp != "domain" && fp != "public" && fp != "none" {
		jsonError(w, http.StatusBadRequest, "firewall_profile must be private, domain, public, or none")
		return
	}
	cert := strings.TrimSpace(body.TLSCertFile)
	key := strings.TrimSpace(body.TLSKeyFile)
	if (cert == "") != (key == "") {
		jsonError(w, http.StatusBadRequest, "tls cert_file and key_file must be set together")
		return
	}
	if body.MaxResultBytes < 0 {
		jsonError(w, http.StatusBadRequest, "max_result_bytes must be positive")
		return
	}
	tokensFile := strings.TrimSpace(body.TokensFile)

	cfg := d.b.Config()
	raw := readRawAuth(cfg.Path)
	data, err := os.ReadFile(cfg.Path)
	if err != nil {
		jsonError(w, http.StatusInternalServerError, err.Error())
		return
	}
	out := data
	type kv struct {
		key string
		val any
	}
	var tlsVal any
	if cert != "" {
		tlsVal = config.TLS{CertFile: cert, KeyFile: key}
	}
	var tokVal any
	if tokensFile != "" {
		tokVal = tokensFile
	}
	var maxVal any
	if body.MaxResultBytes > 0 && (body.MaxResultBytes != 4<<20 || raw.Server.MaxResultBytes != 0) {
		maxVal = body.MaxResultBytes
	}
	edits := []kv{
		{"listen", body.Listen},
		{"allowed_sources", cleaned},
		{"firewall_profile", fp},
		{"tls", tlsVal},
		{"tokens_file", tokVal},
		{"max_result_bytes", maxVal},
	}
	for _, e := range edits {
		out, err = config.SetEntry(out, "server", e.key, e.val)
		if err != nil {
			jsonError(w, http.StatusUnprocessableEntity, err.Error())
			return
		}
	}
	server.NoteAdmin(r).Detail = fmt.Sprintf("listen=%s, %d source(s)", body.Listen, len(cleaned))
	d.write(w, cfg.Path, out, config.Hash(data))
}

func (d *Dashboard) putAuthDashboard(w http.ResponseWriter, r *http.Request) {
	var body struct {
		AdminFrom []string `json:"admin_from"`
		TokenFile string   `json:"token_file"`
	}
	if err := decode(r, &body); err != nil {
		jsonError(w, http.StatusBadRequest, "bad body: "+err.Error())
		return
	}
	cleaned, pfxs, err := parsePrefixList(body.AdminFrom, "admin_from")
	if err != nil {
		jsonError(w, http.StatusBadRequest, err.Error())
		return
	}
	if src, ok := remoteAddr(r); ok && !config.ContainsAddr(pfxs, src) {
		jsonError(w, http.StatusBadRequest, "your current address ("+src.String()+") must remain in admin_from")
		return
	}
	tokenFile := strings.TrimSpace(body.TokenFile)

	cfg := d.b.Config()
	data, err := os.ReadFile(cfg.Path)
	if err != nil {
		jsonError(w, http.StatusInternalServerError, err.Error())
		return
	}
	out, err := config.SetEntry(data, "dashboard", "admin_from", cleaned)
	if err != nil {
		jsonError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	var tokVal any
	if tokenFile != "" {
		tokVal = tokenFile
	}
	out, err = config.SetEntry(out, "dashboard", "token_file", tokVal)
	if err != nil {
		jsonError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	server.NoteAdmin(r).Detail = fmt.Sprintf("%d admin_from source(s)", len(cleaned))
	d.write(w, cfg.Path, out, config.Hash(data))
}

func (d *Dashboard) putAdminRoles(w http.ResponseWriter, r *http.Request) {
	var body struct {
		AdminRoles []string `json:"admin_roles"`
	}
	if err := decode(r, &body); err != nil {
		jsonError(w, http.StatusBadRequest, "bad body: "+err.Error())
		return
	}
	cfg := d.b.Config()
	cleaned := make([]string, 0, len(body.AdminRoles))
	seen := map[string]bool{}
	for _, role := range body.AdminRoles {
		role = strings.TrimSpace(role)
		if role == "" || seen[role] {
			continue
		}
		if role == config.AnonymousRole {
			jsonError(w, http.StatusBadRequest, "anonymous cannot be an admin role")
			return
		}
		if _, ok := cfg.Roles[role]; !ok {
			jsonError(w, http.StatusBadRequest, "unknown role: "+role)
			return
		}
		seen[role] = true
		cleaned = append(cleaned, role)
	}
	if sess, ok := d.sessionOf(r); ok && sess.agent != "" {
		myRole := d.sessionRole(sess)
		if myRole != "" && !slices.Contains(cleaned, myRole) {
			jsonError(w, http.StatusBadRequest, "cannot remove your own role ("+myRole+") from admin roles while signed in as an agent")
			return
		}
	}
	server.NoteAdmin(r).Detail = strings.Join(cleaned, ", ")
	if len(cleaned) == 0 {
		server.NoteAdmin(r).Detail = "none (master token only)"
	}
	var value any
	if len(cleaned) > 0 {
		value = cleaned
	}
	d.apply(w, "dashboard", "admin_roles", value)
}
