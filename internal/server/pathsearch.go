package server

import (
	"context"
	"encoding/json/v2"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"tuktuk/internal/deployment"
	"tuktuk/internal/engine"
	"tuktuk/internal/pathsearch"
	"tuktuk/internal/policy"
)

var (
	errSearchHome       = errors.New("Home directory unavailable.")
	errSearchBusy       = errors.New("A local search is already running.")
	errSearchIncomplete = errors.New("local search incomplete")
)

func (a *api) localFindAllowed() bool {
	profile, err := deployment.Current()
	return !a.locked() && err == nil && (profile == deployment.Legacy || profile == deployment.Connected)
}

// Both forms require the operator bearer. Decode them separately so a bound
// decision can never supply its own query or root, even as an empty override.
func (a *api) findPath(w http.ResponseWriter, r *http.Request) {
	data, ok := readBody(w, r, 2048)
	if !ok {
		return
	}
	var direct struct {
		pathsearch.Query
		Scope string `json:"scope"`
	}
	if json.Unmarshal(data, &direct, json.RejectUnknownMembers(true)) == nil {
		a.findDirect(w, r, direct.Scope, direct.Query)
		return
	}
	var decision engine.FindDecision
	if json.Unmarshal(data, &decision, json.RejectUnknownMembers(true)) != nil {
		http.Error(w, "invalid JSON request", http.StatusBadRequest)
		return
	}
	a.findDecision(w, r, decision)
}

func (a *api) findDirect(w http.ResponseWriter, r *http.Request, scope string, q pathsearch.Query) {
	if !a.localFindAllowed() {
		http.Error(w, "Local search is disabled by this deployment.", http.StatusForbidden)
		return
	}
	if !q.Valid() || (scope != "home" && scope != "machine") {
		http.Error(w, "Expected one file or folder name and a search scope.", http.StatusBadRequest)
		return
	}
	text, err := a.scanPath(r.Context(), scope, q)
	switch {
	case r.Context().Err() != nil:
		w.WriteHeader(http.StatusRequestTimeout)
		return
	case !a.localFindAllowed():
		http.Error(w, "Local search is disabled by this deployment.", http.StatusForbidden)
		return
	case err == errSearchHome:
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return
	case err == errSearchBusy:
		http.Error(w, err.Error(), http.StatusTooManyRequests)
		return
	}
	reply(w, struct {
		Text string `json:"text"`
	}{text}, nil)
}

func (a *api) findDecision(w http.ResponseWriter, r *http.Request, decision engine.FindDecision) {
	if r.Context().Err() != nil {
		w.WriteHeader(http.StatusRequestTimeout)
		return
	}
	// The engine owns the review and replay, including resolving the exact
	// pinned query. No search resources are used to service a replay.
	view, text, err := a.commands(r).DecideFind(policy.Operator, decision, func(run context.Context, q pathsearch.Query) (string, error) {
		if !a.hasBearer(r) || !a.localFindAllowed() {
			return "", policy.ErrDenied
		}
		if err := run.Err(); err != nil {
			return "", err
		}
		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()
		stop := context.AfterFunc(run, cancel)
		defer stop()
		return a.scanPath(ctx, decision.Scope, q)
	})
	if r.Context().Err() != nil {
		w.WriteHeader(http.StatusRequestTimeout)
		return
	}
	if text != "" && (!a.hasBearer(r) || !a.localFindAllowed()) {
		text = ""
	}
	reply(w, struct {
		Text string      `json:"text"`
		View engine.View `json:"view"`
	}{text, view}, err)
}

func (a *api) scanPath(ctx context.Context, scope string, q pathsearch.Query) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	root := "/"
	if scope == "home" {
		var err error
		root, err = os.UserHomeDir()
		if err != nil || !filepath.IsAbs(root) || filepath.Clean(root) == "/" {
			return "", errSearchHome
		}
	}
	slot := a.searchSlot
	select {
	case slot <- struct{}{}:
	default:
		return "", errSearchBusy
	}

	const timeout = 45 * time.Second
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	// Allow a canceled walk to return its partial results. A filesystem
	// syscall may stall despite cancellation; keep the slot until it exits
	// but don't hold the request (or server shutdown) waiting for it.
	scan, stop := context.WithTimeout(ctx, timeout-time.Second)
	defer stop()
	type searchResult struct {
		text     string
		complete bool
	}
	result := make(chan searchResult, 1)
	go func() {
		text, complete := pathsearch.FindResult(scan, root, q)
		<-slot
		result <- searchResult{text, complete}
	}()
	select {
	case hit := <-result:
		if !hit.complete {
			return hit.text, errSearchIncomplete
		}
		return hit.text, nil
	case <-ctx.Done():
		if ctx.Err() == context.DeadlineExceeded {
			return "Partial results: search time limit reached before the filesystem responded.", errSearchIncomplete
		}
		return "", ctx.Err()
	}
}
