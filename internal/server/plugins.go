package server

import (
	"errors"
	"net/http"

	"tuktuk/internal/extensions"
)

func pluginReply(w http.ResponseWriter, value any, err error) {
	if err == nil {
		reply(w, value, nil)
		return
	}
	if errors.Is(err, extensions.ErrChanged) {
		http.Error(w, "plugin changed; review again", http.StatusConflict)
		return
	}
	http.Error(w, "invalid plugin or package", http.StatusBadRequest)
}

// Management exposes inactive package text as well as live cards. A workspace
// cookie alone can read only the rendered, currently authorized widgets.
func (a *api) pluginRoutes(mux *http.ServeMux, m *extensions.Manager) {
	register := func(pattern, action string, handler http.HandlerFunc) {
		mux.HandleFunc(pattern, a.audited("plugin."+action, a.requireBearer(handler)))
	}
	register("GET /api/plugins/cards", "list", func(w http.ResponseWriter, _ *http.Request) {
		cards, err := m.Cards()
		pluginReply(w, cards, err)
	})
	register("GET /api/plugins/{id}/preview", "preview", func(w http.ResponseWriter, r *http.Request) {
		preview, err := m.Preview(r.PathValue("id"))
		pluginReply(w, preview, err)
	})
	register("POST /api/plugins/preview", "preview", func(w http.ResponseWriter, r *http.Request) {
		if data, ok := readBody(w, r, extensions.MaxArchive); ok {
			preview, err := extensions.PreviewArchive(data)
			pluginReply(w, preview, err)
		}
	})
	for _, action := range []string{"enable", "disable", "remove", "update"} {
		register("POST /api/plugins/{id}/"+action, action, func(w http.ResponseWriter, r *http.Request) {
			id := r.PathValue("id")
			values := r.Header.Values("X-TukTuk-Revision")
			// The original CLI explicitly enables a locally reviewed staged ID.
			if action == "enable" && len(values) == 0 {
				pluginReply(w, "enabled", m.Enable(id))
				return
			}
			if len(values) != 1 || values[0] == "" {
				http.Error(w, "review a single revision first", http.StatusBadRequest)
				return
			}
			revision := values[0]
			switch action {
			case "enable":
				pluginReply(w, "enabled", m.EnableRevision(id, revision))
			case "disable":
				pluginReply(w, "disabled", m.Disable(id, revision))
			case "remove":
				pluginReply(w, "removed", m.Remove(id, revision))
			case "update":
				if data, ok := readBody(w, r, extensions.MaxArchive); ok {
					pluginReply(w, "updated", m.Update(id, revision, data))
				}
			}
		})
	}
}
