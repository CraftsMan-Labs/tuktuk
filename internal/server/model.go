package server

import (
	"context"
	"encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"time"

	"tuktuk/internal/agent"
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

func (a *api) modelCustom(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Account string   `json:"account"`
		Mode    string   `json:"mode"`
		URL     string   `json:"url"`
		Models  []string `json:"models"`
		Key     string   `json:"key"`
	}
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 64<<10))
	if err != nil || json.Unmarshal(data, &req, json.RejectUnknownMembers(true)) != nil || req.Key == "" || same(req.Key, a.secret) {
		status := http.StatusBadRequest
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			status = http.StatusRequestEntityTooLarge
		}
		http.Error(w, http.StatusText(status), status)
		return
	}
	if a.locked() {
		http.Error(w, http.StatusText(http.StatusForbidden), http.StatusForbidden)
		return
	}
	err = model.AddCustom(a.root, req.Account, req.URL, req.Models, req.Mode, func() (string, error) { return req.Key, nil })
	status := http.StatusInternalServerError
	switch {
	case err == nil:
		w.WriteHeader(http.StatusNoContent)
		return
	case errors.Is(err, model.ErrCustomInput):
		status = http.StatusBadRequest
	case errors.Is(err, model.ErrDisabled):
		status = http.StatusForbidden
	case errors.Is(err, model.ErrAccountExists), errors.Is(err, model.ErrConfig):
		status = http.StatusConflict
	case errors.Is(err, model.ErrCustomTooLarge):
		status = http.StatusRequestEntityTooLarge
	}
	http.Error(w, http.StatusText(status), status)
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

func (a *api) chat(w http.ResponseWriter, r *http.Request) {
	var c engine.ChatRequest
	if !decode(w, r, 2*plan.MaxModelPromptBytes+1024, &c) {
		return
	}
	v, err := a.commands(r).StartChat(policy.Operator, c)
	reply(w, v, err)
}

func (a *api) runModel(w http.ResponseWriter, r *http.Request) {
	var c engine.ModelRequest
	if !decode(w, r, 2048, &c) {
		return
	}
	if q := r.URL.Query(); q.Get("stream") == "1" && q.Get("summary") == "1" {
		a.streamModel(w.(*auditResponse), r, c)
		return
	}
	v, err := a.commands(r).Model(policy.Operator, r.PathValue("id"), c)
	reply(w, v, err)
}

func (a *api) streamModel(w *auditResponse, r *http.Request, c engine.ModelRequest) {
	type record struct {
		Delta string             `json:"delta,omitzero"`
		Tool  *agent.Observation `json:"tool,omitempty"`
		View  *engine.View       `json:"view,omitempty"`
		Error string             `json:"error,omitzero"`
	}
	rc := http.NewResponseController(w)
	write := func(ctx context.Context, item record) bool {
		if r.Context().Err() != nil || ctx.Err() != nil {
			return false
		}
		data, err := json.Marshal(item)
		if err != nil {
			return false
		}
		deadline := time.Now().Add(10 * time.Second)
		if end, ok := ctx.Deadline(); ok && end.Before(deadline) {
			deadline = end
		}
		rc.SetWriteDeadline(deadline)
		if !w.started {
			w.Header().Set("Content-Type", "application/x-ndjson")
			w.startStream()
		}
		if _, err := w.Write(append(data, '\n')); err != nil || rc.Flush() != nil {
			return false
		}
		rc.SetWriteDeadline(time.Time{})
		return true
	}
	// Losing the live subscriber never stops or repeats model work. Its
	// own deadline and the journal still govern the outcome.
	delivering := true
	v, err := a.commands(r).ModelToolStream(policy.Operator, r.PathValue("id"), c, func(ctx context.Context, delta string) {
		if delivering {
			delivering = write(ctx, record{Delta: delta})
		}
	}, func(ctx context.Context, observation agent.Observation) {
		if delivering {
			delivering = write(ctx, record{Tool: &observation})
		}
	})
	if !w.started {
		reply(w, v, err)
		return
	}
	status := http.StatusOK
	last := record{View: &v}
	if err != nil {
		status = http.StatusInternalServerError
		last = record{Error: http.StatusText(status)}
	}
	if w.recordStatus(status) != nil {
		last = record{Error: "audit unavailable; check action outcome before retrying"}
	}
	if delivering {
		write(r.Context(), last)
	}
}

func (a *api) workspaceDecision(w http.ResponseWriter, r *http.Request) {
	var c engine.WorkspaceDecision
	if !decode(w, r, 2048, &c) {
		return
	}
	v, err := a.commands(r).DecideWorkspace(policy.Operator, r.PathValue("id"), c)
	reply(w, v, err)
}

func (a *api) agentReview(w http.ResponseWriter, r *http.Request) {
	var c engine.AgentReview
	// Allow any valid JSON escaping of at most 2048 decoded feedback bytes.
	if !decode(w, r, 16<<10, &c) {
		return
	}
	v, err := a.commands(r).ReviewAgent(policy.Operator, r.PathValue("id"), c)
	reply(w, v, err)
}
