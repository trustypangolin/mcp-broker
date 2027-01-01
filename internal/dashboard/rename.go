package dashboard

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/trustypangolin/mcp-broker/internal/config"
	"github.com/trustypangolin/mcp-broker/internal/server"
)

type renameBody struct {
	Name string `json:"name"`
}

func (d *Dashboard) renameAgent(w http.ResponseWriter, r *http.Request) {
	oldName := r.PathValue("name")
	var body renameBody
	if err := decode(r, &body); err != nil {
		jsonError(w, http.StatusBadRequest, "bad body: "+err.Error())
		return
	}
	newName := strings.TrimSpace(body.Name)
	if !validName.MatchString(newName) {
		jsonError(w, http.StatusBadRequest, "names are letters, digits, '.', '_' and '-'")
		return
	}
	cfg := d.b.Config()
	if _, ok := cfg.Agents[oldName]; !ok {
		jsonError(w, http.StatusNotFound, "no such agent")
		return
	}
	if oldName == newName {
		writeJSON(w, server.Reloaded{})
		return
	}
	if _, exists := cfg.Agents[newName]; exists {
		jsonError(w, http.StatusConflict, "an agent named "+newName+" already exists")
		return
	}
	data, err := os.ReadFile(cfg.Path)
	if err != nil {
		jsonError(w, http.StatusInternalServerError, err.Error())
		return
	}
	out, err := config.RenameAgent(data, oldName, newName)
	if err != nil {
		jsonError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	if err := config.WriteFile(cfg.Path, out, config.Hash(data)); err != nil {
		status := http.StatusUnprocessableEntity
		if errors.Is(err, config.ErrChanged) {
			status = http.StatusConflict
		}
		jsonError(w, status, err.Error())
		return
	}
	if _, err := d.b.Tokens().RenameAgent(oldName, newName); err != nil {
		d.b.Logger().Warn("renaming agent tokens failed", "from", oldName, "to", newName, "error", err)
	}
	oldTok, newTok := cfg.AgentTokenPath(oldName), cfg.AgentTokenPath(newName)
	if _, err := os.Stat(oldTok); err == nil {
		_ = os.Rename(oldTok, newTok)
	}
	server.NoteAdmin(r).Detail = oldName + " → " + newName
	res, err := d.b.Reload()
	if err != nil {
		jsonError(w, http.StatusUnprocessableEntity, "saved, but the reload failed: "+err.Error())
		return
	}
	d.b.Approvals().RenameAgent(oldName, newName)
	d.renameSessions(oldName, newName)
	writeJSON(w, res)
}

func (d *Dashboard) renameRole(w http.ResponseWriter, r *http.Request) {
	oldName := r.PathValue("name")
	var body renameBody
	if err := decode(r, &body); err != nil {
		jsonError(w, http.StatusBadRequest, "bad body: "+err.Error())
		return
	}
	newName := strings.TrimSpace(body.Name)
	if oldName == config.AnonymousRole {
		jsonError(w, http.StatusConflict, "anonymous is built in and cannot be renamed")
		return
	}
	if newName == config.AnonymousRole {
		jsonError(w, http.StatusConflict, "anonymous is reserved")
		return
	}
	if !validName.MatchString(newName) {
		jsonError(w, http.StatusBadRequest, "names are letters, digits, '.', '_' and '-'")
		return
	}
	cfg := d.b.Config()
	if _, ok := cfg.Roles[oldName]; !ok {
		jsonError(w, http.StatusNotFound, "no such role")
		return
	}
	if oldName == newName {
		writeJSON(w, server.Reloaded{})
		return
	}
	if _, exists := cfg.Roles[newName]; exists {
		jsonError(w, http.StatusConflict, "a role named "+newName+" already exists")
		return
	}
	data, err := os.ReadFile(cfg.Path)
	if err != nil {
		jsonError(w, http.StatusInternalServerError, err.Error())
		return
	}
	out, err := config.RenameRole(data, oldName, newName)
	if err != nil {
		jsonError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	server.NoteAdmin(r).Detail = oldName + " → " + newName
	d.write(w, cfg.Path, out, config.Hash(data))
}

func (d *Dashboard) renameConnector(w http.ResponseWriter, r *http.Request) {
	oldName := r.PathValue("name")
	var body renameBody
	if err := decode(r, &body); err != nil {
		jsonError(w, http.StatusBadRequest, "bad body: "+err.Error())
		return
	}
	newName := strings.TrimSpace(body.Name)
	if !validName.MatchString(newName) || newName == "profile" {
		jsonError(w, http.StatusBadRequest, "names are letters, digits, '.', '_' and '-' (not \"profile\")")
		return
	}
	cfg := d.b.Config()
	if _, ok := cfg.Connectors[oldName]; !ok {
		jsonError(w, http.StatusNotFound, "no such plugin")
		return
	}
	if oldName == newName {
		writeJSON(w, server.Reloaded{})
		return
	}
	if _, exists := cfg.Connectors[newName]; exists {
		jsonError(w, http.StatusConflict, "a plugin named "+newName+" already exists")
		return
	}
	data, err := os.ReadFile(cfg.Path)
	if err != nil {
		jsonError(w, http.StatusInternalServerError, err.Error())
		return
	}
	out, err := config.RenameConnector(data, oldName, newName)
	if err != nil {
		jsonError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	if err := config.WriteFile(cfg.Path, out, config.Hash(data)); err != nil {
		status := http.StatusUnprocessableEntity
		if errors.Is(err, config.ErrChanged) {
			status = http.StatusConflict
		}
		jsonError(w, status, err.Error())
		return
	}
	oauthDir := filepath.Join(cfg.Dir, "oauth")
	for _, suffix := range []string{".json", ".client.json"} {
		oldP := filepath.Join(oauthDir, oldName+suffix)
		newP := filepath.Join(oauthDir, newName+suffix)
		if _, err := os.Stat(oldP); err == nil {
			_ = os.Rename(oldP, newP)
		}
	}
	server.NoteAdmin(r).Detail = oldName + " → " + newName
	res, err := d.b.Reload()
	if err != nil {
		jsonError(w, http.StatusUnprocessableEntity, "saved, but the reload failed: "+err.Error())
		return
	}
	writeJSON(w, res)
}
