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
	if decision.Scope == "share" || decision.Scope == "private" {
		a.findDisclosure(w, r, decision)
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
	if err == nil {
		a.findReviews.discard(findReviewTarget{decision.RunID, decision.TaskID, decision.Seq})
	}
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
	hit, err := a.scanPaths(ctx, scope, q, false)
	return hit.text, err
}

type pathScan struct {
	text     string
	complete bool
	files    []pathsearch.Candidate
}

func (a *api) scanPaths(ctx context.Context, scope string, q pathsearch.Query, review bool) (pathScan, error) {
	root := "/"
	if scope == "home" {
		var err error
		root, err = os.UserHomeDir()
		if err != nil || !filepath.IsAbs(root) || filepath.Clean(root) == "/" {
			return pathScan{}, errSearchHome
		}
	}
	hit, err := localSearch(ctx, a.searchSlot, 45*time.Second, func(scan context.Context) pathScan {
		if review {
			text, complete, files := pathsearch.FindFilesExcept(scan, root, q, a.root.Name())
			return pathScan{text, complete, files}
		}
		text, complete := pathsearch.FindResult(scan, root, q)
		return pathScan{text, complete, nil}
	})
	if errors.Is(err, context.DeadlineExceeded) {
		return pathScan{text: "Partial results: search time limit reached before the filesystem responded."}, errSearchIncomplete
	}
	if err == nil && !hit.complete {
		err = errSearchIncomplete
	}
	return hit, err
}

// A filesystem syscall may stall despite cancellation. Hold the slot until
// it exits, without making the request or shutdown wait for that syscall.
func localSearch[T any](ctx context.Context, slot chan struct{}, timeout time.Duration, work func(context.Context) T) (T, error) {
	var zero T
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	select {
	case slot <- struct{}{}:
	default:
		return zero, errSearchBusy
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	// Allow the walk to report partial results before the request returns.
	scan, stop := context.WithTimeout(ctx, timeout-time.Second)
	defer stop()
	done := make(chan T, 1)
	go func() {
		result := work(scan)
		<-slot
		done <- result
	}()
	select {
	case hit := <-done:
		return hit, nil
	case <-ctx.Done():
		return zero, ctx.Err()
	}
}
