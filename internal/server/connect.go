package server

import (
	"encoding/json/v2"
	"errors"
	"net/http"
	"time"

	"tuktuk/internal/home"
	"tuktuk/internal/model"
	"tuktuk/internal/plan"
	"tuktuk/internal/siwc"
)

func (a *api) modelAccounts(w http.ResponseWriter, r *http.Request) {
	options, err := model.SignInOptions(a.root)
	reply(w, options, err)
}

// The first record opens the browser; the second reports the verified result.
// The HTTP status is already committed while the operator is in the browser,
// so audit the final outcome separately, before releasing the account preview.
func (a *api) connectModel(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Account string `json:"account"`
		Setup   bool   `json:"setup"`
	}
	if !decode(w, r, 1024, &req) {
		return
	}
	if !plan.ValidID(req.Account) {
		http.Error(w, "invalid account", http.StatusBadRequest)
		return
	}
	id := home.Token(16)
	audit := func(status int) error {
		return a.log.RecordAction(string(a.profile), "model.connect", status, id)
	}
	if audit(0) != nil {
		http.Error(w, "audit unavailable", http.StatusServiceUnavailable)
		return
	}
	rc := http.NewResponseController(w)
	w.Header().Set("Content-Type", "application/x-ndjson")
	write := func(v any) error {
		data, err := json.Marshal(v)
		if err != nil {
			return err
		}
		rc.SetWriteDeadline(time.Now().Add(10 * time.Second))
		if _, err = w.Write(append(data, '\n')); err != nil {
			return err
		}
		if err = rc.Flush(); err != nil {
			return err
		}
		return rc.SetWriteDeadline(time.Time{})
	}
	started := false
	account, err := model.Connect(r.Context(), a.root, req.Account, req.Setup, func(link string) error {
		started = true
		return write(map[string]string{"url": link})
	})
	status, outcome := http.StatusOK, "ready"
	if err != nil {
		status, outcome = http.StatusBadRequest, "failed"
		switch {
		case errors.Is(err, model.ErrDisabled), errors.Is(err, model.ErrNotFound), errors.Is(err, model.ErrNotChatGPT):
			status, outcome = http.StatusForbidden, "disabled"
		case errors.Is(err, siwc.ErrConsentRequired):
			outcome = "consent-required"
		case errors.Is(err, model.ErrUnavailable), errors.Is(err, model.ErrNotAllowed):
			status, outcome = http.StatusServiceUnavailable, "no-models"
		case errors.Is(err, model.ErrConfig), errors.Is(err, model.ErrBinding):
			status, outcome = http.StatusConflict, "config-changed"
		}
	}
	if audit(status) != nil {
		status, outcome = http.StatusServiceUnavailable, "audit-failed"
	}
	if !started {
		http.Error(w, http.StatusText(status), status)
		return
	}
	if outcome != "ready" {
		write(model.Account{Status: outcome})
		return
	}
	write(account)
}
