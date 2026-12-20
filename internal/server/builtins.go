package server

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"tuktuk/internal/builtin"
)

const builtinPath = "/api/plugins/builtins"

func (a *api) builtinRoutes(mux *http.ServeMux, m *builtin.Manager) {
	mux.HandleFunc("GET "+builtinPath, a.audited("plugin.catalog", a.requireBearer(func(w http.ResponseWriter, r *http.Request) {
		reply(w, m.List(), nil)
	})))
	mux.HandleFunc("POST "+builtinPath+"/distribution", a.audited("plugin.distribution", a.requireBearer(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Name   string `json:"name"`
			Action string `json:"action"`
		}
		if !decode(w, r, 1024, &req) {
			return
		}
		if err := m.Distribute(req.Name, req.Action); err != nil {
			if errors.Is(err, builtin.ErrInvalid) {
				http.Error(w, "unknown module or distribution action", http.StatusBadRequest)
			} else {
				http.Error(w, "could not save distribution", http.StatusInternalServerError)
			}
			return
		}
		reply(w, m.List(), nil)
	})))
	for _, item := range m.List() {
		path := "POST " + builtinPath + "/" + item.ID
		action := "plugin." + strings.ReplaceAll(item.ID, "-", ".")
		mux.HandleFunc(path+"/permission", a.audited(action+".permission", a.requireBearer(func(w http.ResponseWriter, r *http.Request) {
			var grant struct {
				Enabled    *bool  `json:"enabled"`
				Permission string `json:"permission"`
			}
			if !decode(w, r, 1024, &grant) {
				return
			}
			if grant.Enabled == nil || grant.Permission != item.Permission {
				http.Error(w, "review current permission", http.StatusBadRequest)
				return
			}
			if err := m.Set(item.ID, grant.Permission, *grant.Enabled); err != nil {
				http.Error(w, "could not save plugin permission", http.StatusInternalServerError)
				return
			}
			reply(w, m.List(), nil)
		})))
		mux.HandleFunc(path+"/run", a.audited(action+".run", a.requireBearer(func(w http.ResponseWriter, r *http.Request) {
			var req builtin.Request
			if !decode(w, r, 128<<10, &req) {
				return
			}
			if strings.Contains(req.Input, a.secret) || strings.Contains(req.Key, a.secret) {
				http.Error(w, "never submit server credentials", http.StatusBadRequest)
				return
			}
			ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
			defer cancel()
			page, err := m.Run(ctx, item.ID, req)
			switch {
			case errors.Is(err, builtin.ErrDisabled):
				http.Error(w, err.Error(), http.StatusForbidden)
			case errors.Is(err, builtin.ErrInvalid):
				http.Error(w, err.Error(), http.StatusBadRequest)
			case err != nil:
				http.Error(w, err.Error(), http.StatusUnprocessableEntity)
			default:
				reply(w, page, nil)
			}
		})))
	}
}
