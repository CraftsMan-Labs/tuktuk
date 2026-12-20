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
	"net/url"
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
	"tuktuk/internal/store"
	"tuktuk/internal/web"
)

type api struct {
	root         *os.Root
	engine       *engine.Engine
	host, secret string
	sessions     sync.Map
	profile      deployment.Profile
	log          *audit.Log
	searchSlot   chan struct{}
	findReviews  findReviewStore
}

type serviceHandler struct {
	http.Handler
	watchDone <-chan struct{}
}

func newHandler(ctx context.Context, root *os.Root, host, secret string) (*serviceHandler, *engine.Engine, error) {
	profile, err := deployment.Current()
	if err != nil {
		return nil, nil, err
	}
	log, err := audit.Open(root)
	if err != nil {
		return nil, nil, err
	}
	a := &api{root: root, host: host, secret: secret, profile: profile, log: log, searchSlot: make(chan struct{}, 1)}
	if err := log.Record(string(profile), "server.open", 0); err != nil {
		return nil, nil, err
	}
	if !a.locked() {
		if _, err := connector.Load(root); err != nil {
			return nil, nil, err
		}
	}
	e, err := engine.OpenContext(ctx, root)
	if err != nil {
		return nil, nil, err
	}
	a.engine = e
	mux := http.NewServeMux()
	mux.Handle("GET /", web.Handler())
	mux.HandleFunc("GET "+apiRoot, discoverAPI)
	mux.HandleFunc("POST /api/ui/find", a.audited("local.find", a.requireBearer(a.findPath)))
	mux.HandleFunc("POST /api/ui/find/review", a.audited("local.find.review", a.requireBearer(a.findReview)))
	a.operatorRoutes(mux, apiRoot)
	v1 := http.NewServeMux()
	a.operatorRoutes(v1, apiV1)
	watchDone, err := a.ui(ctx, mux)
	if err != nil {
		e.Stop()
		e.Wait()
		return nil, nil, err
	}
	context.AfterFunc(ctx, a.findReviews.close)
	return &serviceHandler{Handler: a.secure(mux, v1), watchDone: watchDone}, e, nil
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

func (a *api) secure(legacy, v1 http.Handler) http.Handler {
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
		p := r.URL.Path
		clean := path.Clean(p)
		// Hook requests never enter the operator router, including paths
		// ServeMux would redirect into the hook namespace.
		if isHookPath(p) || isHookPath(clean) {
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
		next := legacy
		login := p == apiRoot+"/login" || p == apiV1+"/login"
		if isAPIPath(p) || isAPIPath(clean) {
			versioned := strings.HasPrefix(p, apiRoot+"/v") || strings.HasPrefix(p, apiRoot+"/V")
			if !canonicalAPIPath(r, clean, p != apiRoot && !versioned) {
				http.Error(w, "invalid API path", http.StatusBadRequest)
				return
			}
			switch {
			case p == apiV1 || strings.HasPrefix(p, apiV1+"/"):
				next = v1
			case versioned:
				http.NotFound(w, r)
				return
			}
			if p != apiRoot && !login && !bearer {
				cookie, err := r.Cookie("tuktuk")
				if err != nil {
					http.Error(w, "login required", http.StatusUnauthorized)
					return
				}
				if _, ok := a.sessions.Load(cookie.Value); !ok {
					http.Error(w, "login required", http.StatusUnauthorized)
					return
				}
			}
		}
		if r.Method != "GET" && r.Method != "HEAD" && (!bearer || login) && len(origins) != 1 {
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
	// A command can run longer than a socket write. Bound slow readers only
	// once its response is ready, so they cannot hold shutdown indefinitely.
	http.NewResponseController(w).SetWriteDeadline(time.Now().Add(10 * time.Second))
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
		case errors.Is(err, store.ErrCapacity):
			status = http.StatusInsufficientStorage
		case errors.Is(err, engine.ErrStopping):
			status = http.StatusServiceUnavailable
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

func (a *api) commands(r *http.Request) *engine.Engine {
	if r.URL.Query().Get("summary") == "1" {
		return a.engine.WithoutCommandHistory()
	}
	return a.engine
}

func (a *api) start(w http.ResponseWriter, r *http.Request) {
	var c engine.Start
	if !decode(w, r, plan.MaxInput+2048, &c) {
		return
	}
	v, err := a.commands(r).Start(policy.Operator, c)
	reply(w, v, err)
}
func (a *api) decide(w http.ResponseWriter, r *http.Request) {
	var c engine.Decision
	if !decode(w, r, 2048, &c) {
		return
	}
	v, err := a.commands(r).Decide(policy.Operator, r.PathValue("id"), c)
	reply(w, v, err)
}

func (a *api) review(w http.ResponseWriter, r *http.Request) {
	var c engine.ReviewRequest
	if !decode(w, r, plan.MaxInput+2048, &c) {
		return
	}
	v, err := a.commands(r).Review(policy.Operator, r.PathValue("id"), c)
	reply(w, v, err)
}

func (a *api) resolve(w http.ResponseWriter, r *http.Request) {
	var c engine.ResolveRequest
	if !decode(w, r, 2048, &c) {
		return
	}
	v, err := a.commands(r).Resolve(policy.Operator, r.PathValue("id"), c)
	reply(w, v, err)
}

func (a *api) cancel(w http.ResponseWriter, r *http.Request) {
	var c engine.CancelRequest
	if !decode(w, r, 2048, &c) {
		return
	}
	v, err := a.commands(r).Cancel(policy.Operator, r.PathValue("id"), c)
	if err == nil {
		a.findReviews.discardTask(r.PathValue("id"), c.TaskID)
	}
	reply(w, v, err)
}

func (a *api) signal(w http.ResponseWriter, r *http.Request) {
	var c engine.SignalRequest
	if !decode(w, r, plan.MaxInput+2048, &c) {
		return
	}
	result, run, err := a.commands(r).Signal(policy.Operator, r.PathValue("id"), c)
	reply(w, struct {
		Result engine.SignalResult `json:"result"`
		Run    engine.View         `json:"run"`
	}{result, run}, err)
}

const maxEventPage = 128

func (a *api) snapshot(w http.ResponseWriter, r *http.Request) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		reply(w, nil, engine.ErrInvalid)
		return
	}
	id := r.PathValue("id")
	if !q.Has("after") && !q.Has("limit") {
		v, _, err := a.engine.Snapshot(id, 0)
		reply(w, v, err)
		return
	}
	after, limit := 0, maxEventPage
	for _, param := range [...]struct {
		key string
		dst *int
	}{{"after", &after}, {"limit", &limit}} {
		if values, ok := q[param.key]; ok {
			if len(values) != 1 {
				reply(w, nil, engine.ErrInvalid)
				return
			}
			*param.dst, err = strconv.Atoi(values[0])
			if err != nil {
				reply(w, nil, engine.ErrInvalid)
				return
			}
		}
	}
	v, _, err := a.engine.Page(id, after, limit)
	reply(w, v, err)
}

func (a *api) events(w http.ResponseWriter, r *http.Request) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || len(q["after"]) > 1 {
		reply(w, nil, engine.ErrInvalid)
		return
	}
	after := 0
	for _, raw := range []string{q.Get("after"), r.Header.Get("Last-Event-ID")} {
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
	notify := q.Get("notify") == "1"
	limit := 64
	if notify {
		limit = 1
	}
	view, changed, err := a.engine.Page(id, after, limit)
	if err != nil {
		reply(w, nil, err)
		return
	}
	if notify && view.LastSeq == after && view.Status != "pending" && view.Status != "running" {
		w.WriteHeader(http.StatusNoContent) // Instruct EventSource not to reconnect.
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	rc := http.NewResponseController(w)
	for {
		if r.Context().Err() != nil || (err != nil && view.LastSeq == 0) {
			return
		}
		rc.SetWriteDeadline(time.Now().Add(10 * time.Second))
		if notify && view.LastSeq > after {
			// No SSE ID: a reconnect must not supersede the cursor in the URL
			// until the browser has actually read and applied those events.
			if _, err := io.WriteString(w, "data: {}\n\n"); err == nil {
				rc.Flush()
			}
			return
		}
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
		// Drain committed pages before waiting or closing, even if the run
		// has since reached a terminal state or faulted on an append.
		if after == view.LastSeq {
			if err != nil || (view.Status != "pending" && view.Status != "running") {
				return
			}
			rc.SetWriteDeadline(time.Time{})
			select {
			case <-changed:
			case <-r.Context().Done():
				return
			}
		}
		view, changed, err = a.engine.Page(id, after, limit)
	}
}
