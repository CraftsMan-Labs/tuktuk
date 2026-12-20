package server

import (
	"net/http"
	"strings"
	"time"

	"tuktuk/internal/connector"
	"tuktuk/internal/plan"
)

const (
	hookPrefix      = "/hooks/"
	hookTimestamp   = "X-TukTuk-Timestamp"
	hookSignature   = "X-TukTuk-Signature"
	hookContentType = "application/json"
)

func isHookPath(p string) bool { return p == "/hooks" || strings.HasPrefix(p, hookPrefix) }

func (a *api) hook(w http.ResponseWriter, r *http.Request) {
	source, ok := strings.CutPrefix(r.URL.Path, hookPrefix)
	// RequestURI must be the literal origin-form path, without any encoding,
	// query (even an empty one), or authority overriding the Host header.
	if !ok || !plan.ValidID(source) || r.RequestURI != r.URL.Path {
		http.Error(w, "invalid hook path", http.StatusBadRequest)
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	for _, header := range [...]string{"Cookie", "Origin", "Authorization"} {
		if len(r.Header.Values(header)) != 0 {
			http.Error(w, "browser or operator credentials not allowed", http.StatusForbidden)
			return
		}
	}
	a.deliverSigned(w, r, source)
}

// The workspace requires operator authentication in addition to the same
// source signature as /hooks. Neither route signs on the caller's behalf.
func (a *api) deliverFromUI(w http.ResponseWriter, r *http.Request) {
	if a.locked() {
		http.Error(w, "hooks disabled", http.StatusForbidden)
		return
	}
	source := r.PathValue("source")
	if !plan.ValidID(source) || r.RequestURI != r.URL.Path {
		http.Error(w, "invalid delivery path", http.StatusBadRequest)
		return
	}
	a.deliverSigned(w, r, source)
}

func (a *api) deliverSigned(w http.ResponseWriter, r *http.Request, source string) {
	types := r.Header.Values("Content-Type")
	if len(types) != 1 || types[0] != hookContentType || len(r.Header.Values("Content-Encoding")) != 0 || len(r.Trailer) != 0 {
		http.Error(w, "invalid hook content headers", http.StatusBadRequest)
		return
	}
	timestamps, signatures := r.Header.Values(hookTimestamp), r.Header.Values(hookSignature)
	if len(timestamps) != 1 || len(signatures) != 1 {
		http.Error(w, "invalid hook authentication", http.StatusUnauthorized)
		return
	}
	body, ok := readBody(w, r, connector.MaxEnvelopeBytes)
	if !ok {
		return
	}
	// net/http may discover undeclared trailers only at EOF.
	if len(r.Trailer) != 0 {
		http.Error(w, "invalid hook content headers", http.StatusBadRequest)
		return
	}
	registry, err := connector.Load(a.root)
	if err != nil {
		http.Error(w, "connector registry unavailable", http.StatusInternalServerError)
		return
	}
	grant, ok := registry[source]
	if !ok || !grant.Verify(timestamps[0], signatures[0], body, time.Now()) {
		http.Error(w, "invalid hook authentication", http.StatusUnauthorized)
		return
	}
	a.audited("hook.deliver", func(w http.ResponseWriter, _ *http.Request) {
		event, err := connector.Decode(body)
		if err != nil {
			reply(w, nil, err)
			return
		}
		delivery, err := a.engine.Deliver(grant.Route, event)
		reply(w, delivery, err)
	})(w, r)
}
