package server

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"tuktuk/internal/pathsearch"
)

// Only a local operator can run this tool. Models can propose names but not
// roots, and neither the request nor the matches enter a run or chat history.
func (a *api) findPath(w http.ResponseWriter, r *http.Request) {
	var request struct {
		pathsearch.Query
		Scope string `json:"scope"`
	}
	if a.locked() {
		http.Error(w, "Local search is disabled by this deployment.", http.StatusForbidden)
		return
	}
	if !decode(w, r, 2048, &request) {
		return
	}
	if !request.Valid() || (request.Scope != "home" && request.Scope != "machine") {
		http.Error(w, "Expected one file or folder name and a search scope.", http.StatusBadRequest)
		return
	}
	root := "/"
	if request.Scope == "home" {
		var err error
		root, err = os.UserHomeDir()
		if err != nil || !filepath.IsAbs(root) || filepath.Clean(root) == "/" {
			http.Error(w, "Home directory unavailable.", http.StatusServiceUnavailable)
			return
		}
	}
	slot := a.searchSlot
	select {
	case slot <- struct{}{}:
	default:
		http.Error(w, "A local search is already running.", http.StatusTooManyRequests)
		return
	}

	const timeout = 45 * time.Second
	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()
	// Allow a canceled walk to return its partial results. A filesystem
	// syscall may stall despite cancellation; keep the slot until it exits
	// but don't hold the request (or server shutdown) waiting for it.
	scan, stop := context.WithTimeout(ctx, timeout-time.Second)
	defer stop()
	result := make(chan string, 1)
	go func() {
		text := pathsearch.Find(scan, root, request.Query)
		<-slot
		result <- text
	}()
	var text string
	select {
	case text = <-result:
	case <-ctx.Done():
		text = "Partial results: search time limit reached before the filesystem responded."
	}
	if r.Context().Err() != nil {
		w.WriteHeader(http.StatusRequestTimeout)
		return
	}
	reply(w, struct {
		Text string `json:"text"`
	}{text}, nil)
}
