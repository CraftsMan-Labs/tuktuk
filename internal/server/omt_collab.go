package server

import (
	_ "embed"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"tuktuk/internal/builtin"
)

const collabPath = "/collab"

var (
	//go:embed omt_collab.html
	collabHTML []byte
	//go:embed omt_collab.css
	collabCSS []byte
	//go:embed omt_collab.js
	collabJS []byte
)

// The guest protocol lives outside /api so it neither accepts operator
// cookies as authorization nor requires the operator bearer. secure still
// enforces the server's exact host/origin and security headers.
func (a *api) collabRoutes(mux *http.ServeMux) {
	for _, asset := range []struct {
		path, contentType string
		data              []byte
	}{
		{collabPath, "text/html; charset=utf-8", collabHTML},
		{collabPath + "/screen.css", "text/css; charset=utf-8", collabCSS},
		{collabPath + "/app.js", "text/javascript; charset=utf-8", collabJS},
	} {
		mux.HandleFunc("GET "+asset.path, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.RawPath != "" || r.URL.RawQuery != "" {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", asset.contentType)
			w.Header().Set("Content-Length", strconv.Itoa(len(asset.data)))
			if r.Method != http.MethodHead {
				_, _ = w.Write(asset.data)
			}
		})
	}
	mux.HandleFunc("GET "+collabPath+"/snapshot", a.collabSnapshot)
	mux.HandleFunc("POST "+collabPath+"/send", a.collabSend)
}

func collabCredential(r *http.Request) string {
	headers := r.Header.Values("Authorization")
	if len(headers) != 1 {
		return ""
	}
	token, ok := strings.CutPrefix(headers[0], "TukTuk-Invite ")
	if !ok {
		return ""
	}
	return token
}

func collabReply(w http.ResponseWriter, v any, err error) {
	switch {
	case err == nil:
		reply(w, v, nil)
	case errors.Is(err, builtin.ErrCollabDenied), errors.Is(err, builtin.ErrCollabView):
		http.Error(w, err.Error(), http.StatusForbidden)
	case errors.Is(err, builtin.ErrInvalid):
		http.Error(w, err.Error(), http.StatusBadRequest)
	case errors.Is(err, builtin.ErrCollabStale), errors.Is(err, builtin.ErrCollabFull):
		http.Error(w, err.Error(), http.StatusConflict)
	default:
		http.Error(w, "collaboration unavailable; inspect the room before retrying", http.StatusServiceUnavailable)
	}
}

func (a *api) collabSnapshot(w http.ResponseWriter, r *http.Request) {
	if a.locked() || r.URL.RawPath != "" || r.Method != http.MethodGet {
		http.NotFound(w, r)
		return
	}
	q, err := url.ParseQuery(r.URL.RawQuery)
	var after uint64
	if err == nil && len(q) != 0 {
		if len(q) != 1 || len(q["after"]) != 1 {
			err = builtin.ErrInvalid
		} else {
			after, err = strconv.ParseUint(q.Get("after"), 10, 64)
		}
	}
	if err != nil {
		collabReply(w, nil, builtin.ErrInvalid)
		return
	}
	v, err := builtin.CollabGuestSnapshot(a.root, collabCredential(r), after)
	collabReply(w, v, err)
}

func (a *api) collabSend(w http.ResponseWriter, r *http.Request) {
	if a.locked() || r.URL.RawPath != "" || r.URL.RawQuery != "" {
		http.NotFound(w, r)
		return
	}
	// Even an operator bearer must not bypass the explicit guest origin check.
	if origins := r.Header.Values("Origin"); len(origins) != 1 || origins[0] != "http://"+a.host || r.Header.Get("Content-Type") != "application/json" {
		http.Error(w, "explicit collaboration request required", http.StatusForbidden)
		return
	}
	var c struct {
		Revision  *uint64 `json:"revision"`
		CommandID string  `json:"commandId"`
		Text      string  `json:"text"`
	}
	if !decode(w, r, 14<<10, &c) {
		return
	}
	if c.Revision == nil || strings.Contains(c.Text, a.secret) {
		collabReply(w, nil, builtin.ErrInvalid)
		return
	}
	seq, err := builtin.CollabGuestSend(a.root, collabCredential(r), *c.Revision, c.CommandID, c.Text)
	collabReply(w, struct {
		Seq uint64 `json:"seq"`
	}{seq}, err)
}
