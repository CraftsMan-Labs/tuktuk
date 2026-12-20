package server

import (
	"net/http"

	"tuktuk/internal/deployment"
	"tuktuk/internal/home"
)

func (a *api) locked() bool {
	return a.profile == deployment.Restricted || a.profile == deployment.AirGapped
}

// Record the result before exposing it; loss of the result does not imply
// that a mutation can safely be retried. Streams distinguish provisional
// HTTP success from the audited result of the command.
func (a *api) audited(action string, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := home.Token(16)
		if err := a.log.RecordAction(string(a.profile), action, 0, id); err != nil {
			http.Error(w, "audit unavailable", http.StatusServiceUnavailable)
			return
		}
		out := &auditResponse{ResponseWriter: w, api: a, action: action, id: id}
		next(out, r)
		if !out.started {
			out.WriteHeader(http.StatusOK)
		}
	}
}

type auditResponse struct {
	http.ResponseWriter
	api     *api
	action  string
	id      string
	started bool
	failed  bool
}

func (w *auditResponse) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *auditResponse) WriteHeader(status int) {
	if w.started {
		return
	}
	w.started = true
	if err := w.recordStatus(status); err != nil {
		w.failed = true
		w.Header().Del("Content-Type")
		http.Error(w.ResponseWriter, "audit unavailable; check action outcome before retrying", http.StatusServiceUnavailable)
		return
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *auditResponse) startStream() {
	w.started = true
	w.ResponseWriter.WriteHeader(http.StatusOK)
}

func (w *auditResponse) recordStatus(status int) error {
	return w.api.log.RecordAction(string(w.api.profile), w.action, status, w.id)
}

func (w *auditResponse) Write(p []byte) (int, error) {
	if !w.started {
		w.WriteHeader(http.StatusOK)
	}
	if w.failed {
		return 0, http.ErrAbortHandler
	}
	return w.ResponseWriter.Write(p)
}
