package server

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"time"

	"tuktuk/internal/builtin"
	"tuktuk/internal/extensions"
	"tuktuk/internal/home"
)

const layoutPath = "layouts/default.json"

type layout struct {
	Theme         string `json:"theme"`
	InspectorOpen *bool  `json:"inspectorOpen"`
	Accent        string `json:"accent,omitempty"`
	Density       string `json:"density,omitempty"`
}

func (l layout) valid() bool {
	return (l.Theme == "light" || l.Theme == "dark") && l.InspectorOpen != nil &&
		(l.Accent == "" || l.Accent == "forest" || l.Accent == "ocean") &&
		(l.Density == "" || l.Density == "regular" || l.Density == "compact")
}

func (a *api) ui(ctx context.Context, mux *http.ServeMux) (<-chan struct{}, error) {
	if err := home.Dir(a.root, "layouts"); err != nil {
		return nil, err
	}
	mux.HandleFunc("POST /api/ui/deliver/{source}", a.deliverFromUI)
	mux.HandleFunc("GET /api/ui/layout", func(w http.ResponseWriter, r *http.Request) {
		data, err := home.Read(a.root, layoutPath, 1024)
		if errors.Is(err, fs.ErrNotExist) {
			reply(w, layout{Theme: "light", InspectorOpen: new(true)}, nil)
			return
		}
		var l layout
		if err != nil || json.Unmarshal(data, &l, json.RejectUnknownMembers(true)) != nil || !l.valid() {
			http.Error(w, "invalid layout", 500)
			return
		}
		reply(w, l, nil)
	})
	mux.HandleFunc("PUT /api/ui/layout", a.audited("layout.save", func(w http.ResponseWriter, r *http.Request) {
		var l layout
		if !decode(w, r, 1024, &l) {
			return
		}
		if !l.valid() {
			http.Error(w, "invalid layout", 400)
			return
		}
		data, err := json.Marshal(l)
		if err == nil {
			err = home.Atomic(a.root, layoutPath, data)
		}
		reply(w, l, err)
	}))
	if a.locked() {
		mux.HandleFunc("GET /api/ui/widgets", func(w http.ResponseWriter, r *http.Request) {
			reply(w, []string{}, nil)
		})
		mux.HandleFunc("GET /api/ui/events", func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusNoContent)
		})
		denied := a.audited("plugin.denied", func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "extensions disabled", http.StatusForbidden)
		})
		mux.HandleFunc("GET /api/plugins/", denied)
		mux.HandleFunc("POST /api/plugins/", denied)
		return nil, nil
	}
	m, err := extensions.Open(a.root)
	if err != nil {
		return nil, err
	}
	tools, err := builtin.NewManager(builtin.Host{Root: a.root, Engine: a.engine})
	if err != nil {
		return nil, err
	}
	a.builtinRoutes(mux, tools)
	a.collabRoutes(mux)
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer tools.Close()
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				m.Reload()
			}
		}
	}()
	mux.HandleFunc("GET /api/ui/widgets", func(w http.ResponseWriter, r *http.Request) { widgets, _ := m.Snapshot(); reply(w, widgets, nil) })
	mux.HandleFunc("GET /api/ui/events", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		rc := http.NewResponseController(w)
		for {
			_, changed := m.Snapshot()
			// Invalidate once on connection as well, covering changes while offline.
			rc.SetWriteDeadline(time.Now().Add(10 * time.Second))
			if _, err := io.WriteString(w, "event: ui.updated\ndata: {}\n\n"); err != nil {
				return
			}
			if err := rc.Flush(); err != nil {
				return
			}
			rc.SetWriteDeadline(time.Time{})
			select {
			case <-changed:
			case <-r.Context().Done():
				return
			}
		}
	})
	a.pluginRoutes(mux, m)
	mux.HandleFunc("GET /api/plugins/{id}/export", a.audited("plugin.export", a.requireBearer(func(w http.ResponseWriter, r *http.Request) {
		data, err := m.Export(r.PathValue("id"))
		if err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		w.Header().Set("Content-Type", "application/zip")
		w.Write(data)
	})))
	mux.HandleFunc("POST /api/plugins/import", a.audited("plugin.import", a.requireBearer(func(w http.ResponseWriter, r *http.Request) {
		data, ok := readBody(w, r, extensions.MaxArchive)
		if !ok {
			return
		}
		id, err := m.Import(data)
		if err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		reply(w, fmt.Sprintf("imported %s (inactive)", id), nil)
	})))
	return done, nil
}
