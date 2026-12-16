package server

import (
	"context"
	"crypto/subtle"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"tuktuk/internal/audit"
	"tuktuk/internal/connector"
	"tuktuk/internal/deployment"
	"tuktuk/internal/engine"
	"tuktuk/internal/home"
	"tuktuk/internal/plan"
	"tuktuk/internal/policy"
	"tuktuk/internal/web"
)

type api struct {
	root         *os.Root
	engine       *engine.Engine
	host, secret string
	sessions     sync.Map
	profile      deployment.Profile
	log          *audit.Log
}

func newHandler(ctx context.Context, root *os.Root, host, secret string) (http.Handler, *engine.Engine, error) {
	profile, err := deployment.Current()
	if err != nil {
		return nil, nil, err
	}
	log, err := audit.Open(root)
	if err != nil {
		return nil, nil, err
	}
	a := &api{root: root, host: host, secret: secret, profile: profile, log: log}
	if err := log.Record(string(profile), "server.open", 0); err != nil {
		return nil, nil, err
	}
	if !a.locked() {
		if _, err := connector.Load(root); err != nil {
			return nil, nil, err
		}
	}
	e, err := engine.Open(root)
	if err != nil {
		return nil, nil, err
	}
	a.engine = e
	mux := http.NewServeMux()
	mux.Handle("GET /", web.Handler())
	mux.HandleFunc("POST /api/login", a.login)
	mux.HandleFunc("GET /api/plans", a.plans)
	mux.HandleFunc("GET /api/models", a.audited("model.list", a.models))
	mux.HandleFunc("POST /api/models/login", a.audited("model.login", a.modelLogin))
	mux.HandleFunc("POST /api/models/logout", a.audited("model.logout", a.modelLogout))
	mux.HandleFunc("GET /api/runs", func(w http.ResponseWriter, r *http.Request) { reply(w, e.List(), nil) })
	mux.HandleFunc("POST /api/runs", a.audited("run.start", a.start))
	mux.HandleFunc("GET /api/runs/{id}", func(w http.ResponseWriter, r *http.Request) {
		v, _, err := e.Snapshot(r.PathValue("id"), 0)
		reply(w, v, err)
	})
	mux.HandleFunc("POST /api/runs/{id}/decision", a.audited("run.decision", a.decide))
	mux.HandleFunc("POST /api/runs/{id}/review", a.audited("run.review", a.review))
	mux.HandleFunc("POST /api/runs/{id}/model", a.audited("run.model", a.runModel))
	mux.HandleFunc("POST /api/runs/{id}/workspace", a.audited("run.workspace", a.workspaceDecision))
	mux.HandleFunc("POST /api/runs/{id}/agent-review", a.audited("run.agent.review", a.agentReview))
	mux.HandleFunc("POST /api/runs/{id}/resolve", a.audited("run.resolve", a.resolve))
	mux.HandleFunc("POST /api/runs/{id}/cancel", a.audited("run.cancel", a.cancel))
	mux.HandleFunc("POST /api/runs/{id}/signals", a.audited("run.signal", a.requireBearer(a.signal)))
	mux.HandleFunc("GET /api/runs/{id}/events", a.events)
	if err := a.ui(ctx, mux); err != nil {
		return nil, nil, err
	}
	return a.secure(mux), e, nil
}

func same(a, b string) bool { return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1 }

func (a *api) hasBearer(r *http.Request) bool {
	return same(r.Header.Get("Authorization"), "Bearer "+a.secret)
}

func (a *api) requireBearer(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !a.hasBearer(r) {
			http.Error(w, "operator required", http.StatusForbidden)
			return
		}
		next(w, r)
	}
}

func (a *api) secure(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; img-src 'self'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Cache-Control", "no-store")
		h.Set("Referrer-Policy", "no-referrer")
		if r.Host != a.host {
			http.Error(w, "invalid host or origin", http.StatusForbidden)
			return
		}
		// Hook requests never enter the operator router, including paths
		// ServeMux would redirect into the hook namespace.
		if isHookPath(r.URL.Path) || isHookPath(path.Clean(r.URL.Path)) {
			if a.locked() {
				http.Error(w, "hooks disabled", http.StatusForbidden)
				return
			}
			a.hook(w, r)
			return
		}
		origins := r.Header.Values("Origin")
		if len(origins) > 1 || (len(origins) == 1 && origins[0] != "http://"+a.host) {
			http.Error(w, "invalid host or origin", http.StatusForbidden)
			return
		}
		bearer := a.hasBearer(r)
		if strings.HasPrefix(r.URL.Path, "/api/") && r.URL.Path != "/api/login" && !bearer {
			cookie, err := r.Cookie("tuktuk")
			if err != nil {
				http.Error(w, "login required", 401)
				return
			}
			if _, ok := a.sessions.Load(cookie.Value); !ok {
				http.Error(w, "login required", 401)
				return
			}
		}
		if r.Method != "GET" && r.Method != "HEAD" && (!bearer || r.URL.Path == "/api/login") && len(origins) != 1 {
			http.Error(w, "origin required", 403)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func readBody(w http.ResponseWriter, r *http.Request, limit int64) ([]byte, bool) {
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			http.Error(w, "request too large", http.StatusRequestEntityTooLarge)
		} else {
			http.Error(w, "invalid JSON request", http.StatusBadRequest)
		}
		return nil, false
	}
	return data, true
}

func decode(w http.ResponseWriter, r *http.Request, limit int64, dst any) bool {
	data, ok := readBody(w, r, limit)
	if !ok {
		return false
	}
	if len(data) == 0 || json.Unmarshal(data, dst, json.RejectUnknownMembers(true)) != nil {
		http.Error(w, "invalid JSON request", 400)
		return false
	}
	return true
}

func reply(w http.ResponseWriter, v any, err error) {
	if err != nil {
		status := 500
		switch {
		case errors.Is(err, connector.ErrTooLarge):
			status = 413
		case errors.Is(err, engine.ErrInvalid), errors.Is(err, connector.ErrInvalid):
			status = 400
		case errors.Is(err, engine.ErrMissing):
			status = 404
		case errors.Is(err, engine.ErrConflict):
			status = 409
		case errors.Is(err, policy.ErrDenied), errors.Is(err, connector.ErrDenied):
			status = 403
		}
		http.Error(w, http.StatusText(status), status)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.MarshalWrite(w, v)
}

func (a *api) login(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Code string `json:"code"`
	}
	if !decode(w, r, 1024, &body) {
		return
	}
	if !same(body.Code, a.secret) {
		http.Error(w, "invalid code", 401)
		return
	}
	token := home.Token(32)
	a.sessions.Store(token, true)
	http.SetCookie(w, &http.Cookie{Name: "tuktuk", Value: token, Path: "/api/", HttpOnly: true, SameSite: http.SameSiteStrictMode})
	w.WriteHeader(204)
}

func (a *api) plans(w http.ResponseWriter, r *http.Request) {
	if err := home.Check(a.root, "workflows"); err != nil {
		reply(w, nil, err)
		return
	}
	entries, err := fs.ReadDir(a.root.FS(), "workflows")
	if err != nil {
		reply(w, nil, err)
		return
	}
	ids := []string{}
	for _, entry := range entries {
		if id, ok := strings.CutSuffix(entry.Name(), ".json"); ok {
			if _, err := plan.Load(a.root, id); err == nil {
				ids = append(ids, id)
			}
		}
	}
	reply(w, ids, nil)
}

func (a *api) start(w http.ResponseWriter, r *http.Request) {
	var c engine.Start
	if !decode(w, r, plan.MaxInput+2048, &c) {
		return
	}
	v, err := a.engine.Start(policy.Operator, c)
	reply(w, v, err)
}
func (a *api) decide(w http.ResponseWriter, r *http.Request) {
	var c engine.Decision
	if !decode(w, r, 2048, &c) {
		return
	}
	v, err := a.engine.Decide(policy.Operator, r.PathValue("id"), c)
	reply(w, v, err)
}

func (a *api) review(w http.ResponseWriter, r *http.Request) {
	var c engine.ReviewRequest
	if !decode(w, r, plan.MaxInput+2048, &c) {
		return
	}
	v, err := a.engine.Review(policy.Operator, r.PathValue("id"), c)
	reply(w, v, err)
}

func (a *api) resolve(w http.ResponseWriter, r *http.Request) {
	var c engine.ResolveRequest
	if !decode(w, r, 2048, &c) {
		return
	}
	v, err := a.engine.Resolve(policy.Operator, r.PathValue("id"), c)
	reply(w, v, err)
}

func (a *api) cancel(w http.ResponseWriter, r *http.Request) {
	var c engine.CancelRequest
	if !decode(w, r, 2048, &c) {
		return
	}
	v, err := a.engine.Cancel(policy.Operator, r.PathValue("id"), c)
	reply(w, v, err)
}

func (a *api) signal(w http.ResponseWriter, r *http.Request) {
	var c engine.SignalRequest
	if !decode(w, r, plan.MaxInput+2048, &c) {
		return
	}
	result, run, err := a.engine.Signal(policy.Operator, r.PathValue("id"), c)
	reply(w, struct {
		Result engine.SignalResult `json:"result"`
		Run    engine.View         `json:"run"`
	}{result, run}, err)
}

func (a *api) events(w http.ResponseWriter, r *http.Request) {
	after := 0
	for _, raw := range []string{r.URL.Query().Get("after"), r.Header.Get("Last-Event-ID")} {
		if raw == "" {
			continue
		}
		n, err := strconv.Atoi(raw)
		if err != nil || n < 0 {
			reply(w, nil, engine.ErrInvalid)
			return
		}
		after = max(after, n)
	}
	id := r.PathValue("id")
	view, changed, err := a.engine.Snapshot(id, after)
	if err != nil {
		reply(w, nil, err)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	rc := http.NewResponseController(w)
	for {
		rc.SetWriteDeadline(time.Now().Add(10 * time.Second))
		for _, event := range view.Events {
			b, err := json.Marshal(event)
			if err != nil {
				return
			}
			if _, err = fmt.Fprintf(w, "id: %d\ndata: %s\n\n", event.Seq, b); err != nil {
				return
			}
			after = event.Seq
		}
		if err := rc.Flush(); err != nil {
			return
		}
		rc.SetWriteDeadline(time.Time{})
		// A run can fault after committing more events. Drain the snapshot's
		// committed suffix before closing the live stream.
		if err != nil || (view.Status != "pending" && view.Status != "running") {
			return
		}
		select {
		case <-changed:
		case <-r.Context().Done():
			return
		}
		view, changed, err = a.engine.Snapshot(id, after)
	}
}
