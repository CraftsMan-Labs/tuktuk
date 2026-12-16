package server

import (
	"errors"
	"net/http"

	"tuktuk/internal/engine"
	"tuktuk/internal/model"
	"tuktuk/internal/plan"
	"tuktuk/internal/policy"
)

func (a *api) models(w http.ResponseWriter, r *http.Request) {
	// ServeMux matches HEAD on GET routes. Discovery can refresh credentials
	// and make outbound requests, so require an explicit GET.
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
		return
	}
	// SameSite cookies can accompany cross-origin GETs from another loopback
	// port. A custom header requires a preflight there and cannot be added by
	// navigation or subresource requests. Bearer clients need no extra marker.
	discovery := r.Header.Values("X-TukTuk-Discovery")
	if !a.hasBearer(r) && (len(discovery) != 1 || discovery[0] != "1") {
		http.Error(w, "explicit model discovery required", http.StatusForbidden)
		return
	}
	accounts, err := model.List(r.Context(), a.root)
	reply(w, accounts, err)
}

func accountRequest(w http.ResponseWriter, r *http.Request) (string, bool) {
	var body struct {
		Account string `json:"account"`
	}
	if !decode(w, r, 1024, &body) {
		return "", false
	}
	if !plan.ValidID(body.Account) {
		http.Error(w, http.StatusText(http.StatusBadRequest), http.StatusBadRequest)
		return "", false
	}
	return body.Account, true
}

func modelAccountError(w http.ResponseWriter, err error) {
	status := http.StatusInternalServerError
	switch {
	case errors.Is(err, model.ErrNotFound):
		status = http.StatusNotFound
	case errors.Is(err, model.ErrDisabled):
		status = http.StatusForbidden
	case errors.Is(err, model.ErrNotChatGPT):
		status = http.StatusBadRequest
	case errors.Is(err, model.ErrRevocation):
		http.Error(w, model.ErrRevocation.Error(), http.StatusBadGateway)
		return
	case errors.Is(err, model.ErrUnavailable):
		status = http.StatusServiceUnavailable
	}
	http.Error(w, http.StatusText(status), status)
}

func (a *api) modelLogin(w http.ResponseWriter, r *http.Request) {
	account, ok := accountRequest(w, r)
	if !ok {
		return
	}
	url, err := model.Login(a.root, account)
	if err != nil {
		modelAccountError(w, err)
		return
	}
	reply(w, struct {
		URL string `json:"url"`
	}{url}, nil)
}

func (a *api) modelLogout(w http.ResponseWriter, r *http.Request) {
	account, ok := accountRequest(w, r)
	if !ok {
		return
	}
	if err := model.Logout(a.root, account); err != nil {
		modelAccountError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *api) runModel(w http.ResponseWriter, r *http.Request) {
	var c engine.ModelRequest
	if !decode(w, r, 2048, &c) {
		return
	}
	v, err := a.engine.Model(policy.Operator, r.PathValue("id"), c)
	reply(w, v, err)
}

func (a *api) workspaceDecision(w http.ResponseWriter, r *http.Request) {
	var c engine.WorkspaceDecision
	if !decode(w, r, 2048, &c) {
		return
	}
	v, err := a.engine.DecideWorkspace(policy.Operator, r.PathValue("id"), c)
	reply(w, v, err)
}

func (a *api) agentReview(w http.ResponseWriter, r *http.Request) {
	var c engine.AgentReview
	// Allow any valid JSON escaping of at most 2048 decoded feedback bytes.
	if !decode(w, r, 16<<10, &c) {
		return
	}
	v, err := a.engine.ReviewAgent(policy.Operator, r.PathValue("id"), c)
	reply(w, v, err)
}
