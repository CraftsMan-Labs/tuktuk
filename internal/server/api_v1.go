package server

import (
	"net/http"
	"strings"
)

const (
	apiRoot = "/api"
	apiV1   = apiRoot + "/v1"
)

// Both spellings go through the same authorization and audit wrappers. The v1
// mux deliberately has no browser, extension, or signed ingress fallback.
func (a *api) operatorRoutes(mux *http.ServeMux, prefix string) {
	handle := func(method, route string, h http.HandlerFunc) {
		mux.HandleFunc(method+" "+prefix+route, h)
	}
	handle("POST", "/login", a.login)
	handle("GET", "/plans", a.plans)
	handle("GET", "/models", a.audited("model.list", a.models))
	handle("GET", "/models/accounts", a.audited("model.accounts", a.requireBearer(a.modelAccounts)))
	handle("POST", "/models/connect", a.requireBearer(a.connectModel))
	handle("POST", "/models/custom", a.audited("model.custom", a.requireBearer(a.modelCustom)))
	handle("POST", "/models/login", a.audited("model.login", a.modelLogin))
	handle("POST", "/models/logout", a.audited("model.logout", a.modelLogout))
	handle("GET", "/runs", func(w http.ResponseWriter, r *http.Request) { reply(w, a.engine.List(), nil) })
	handle("POST", "/runs", a.audited("run.start", a.start))
	handle("POST", "/chat", a.audited("run.start", a.requireBearer(a.chat)))
	handle("GET", "/sessions", a.workspacePage(false))
	handle("GET", "/sessions/{id}", a.session)
	handle("POST", "/sessions", a.audited("run.start", a.pinSession))
	handle("GET", "/activity", a.workspacePage(true))
	handle("GET", "/runs/{id}", a.snapshot)
	handle("POST", "/runs/{id}/decision", a.audited("run.decision", a.decide))
	handle("POST", "/runs/{id}/review", a.audited("run.review", a.review))
	handle("POST", "/runs/{id}/model", a.audited("run.model", a.runModel))
	handle("POST", "/runs/{id}/workspace", a.audited("run.workspace", a.workspaceDecision))
	handle("POST", "/runs/{id}/agent-review", a.audited("run.agent.review", a.agentReview))
	handle("POST", "/runs/{id}/resolve", a.audited("run.resolve", a.resolve))
	handle("POST", "/runs/{id}/cancel", a.audited("run.cancel", a.cancel))
	handle("POST", "/runs/{id}/signals", a.audited("run.signal", a.requireBearer(a.signal)))
	handle("GET", "/runs/{id}/events", a.events)
}

func discoverAPI(w http.ResponseWriter, _ *http.Request) {
	type version struct {
		Version  string `json:"version"`
		BasePath string `json:"basePath"`
	}
	reply(w, struct {
		Versions [1]version `json:"versions"`
	}{[1]version{{"v1", apiV1}}}, nil)
}

func isAPIPath(p string) bool {
	return p == apiRoot || strings.HasPrefix(p, apiRoot+"/")
}

func canonicalAPIPath(r *http.Request, clean string, legacy bool) bool {
	// Check the raw target as well as URL.Path. ServeMux splits escaped
	// segments before decoding them and may otherwise match a different path.
	p, _, _ := strings.Cut(r.RequestURI, "?")
	// Older operator endpoints also accept absolute-form targets for the
	// same checked authority. Versioned endpoints require origin-form.
	if legacy && r.URL.Scheme == "http" && r.URL.Host == r.Host {
		if authority, ok := strings.CutPrefix(p, "http://"); ok {
			p, _ = strings.CutPrefix(authority, r.Host)
		}
	}
	// Keep the existing locked-profile subtree route for extension denials.
	if p != r.URL.Path || (p != clean && p != apiRoot+"/plugins/") {
		return false
	}
	for i := range len(p) {
		c := p[i]
		if !('a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' ||
			c == '/' || c == '-' || c == '_' || c == '.' || c == '~') {
			return false
		}
	}
	return true
}
