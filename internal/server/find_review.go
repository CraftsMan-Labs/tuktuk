package server

import (
	"context"
	"encoding/json/v2"
	"errors"
	"net/http"
	"time"

	"tuktuk/internal/engine"
	"tuktuk/internal/home"
	"tuktuk/internal/pathsearch"
	"tuktuk/internal/policy"
)

func (a *api) findReview(w http.ResponseWriter, r *http.Request) {
	data, ok := readBody(w, r, 2048)
	if !ok {
		return
	}
	var scan struct {
		findReviewTarget
		Scope string `json:"scope"`
	}
	if json.Unmarshal(data, &scan, json.RejectUnknownMembers(true)) == nil && (scan.Scope == "home" || scan.Scope == "machine") {
		a.reviewFindScan(w, r, scan.findReviewTarget, scan.Scope)
		return
	}
	var preview struct {
		findReviewTarget
		Token string `json:"token"`
	}
	if json.Unmarshal(data, &preview, json.RejectUnknownMembers(true)) != nil || preview.Token == "" {
		reply(w, nil, engine.ErrInvalid)
		return
	}
	a.reviewFindPreview(w, r, preview.findReviewTarget, preview.Token)
}

func (a *api) pendingFind(ctx context.Context, target findReviewTarget) (pathsearch.Query, string, error) {
	if err := ctx.Err(); err != nil {
		return pathsearch.Query{}, "", err
	}
	if !a.localFindAllowed() {
		a.findReviews.discard(target)
		return pathsearch.Query{}, "", policy.ErrDenied
	}
	q, mode, err := a.engine.PendingFind(policy.Operator, target.RunID, target.TaskID, target.Seq)
	if err == nil && (!a.localFindAllowed() || (mode != "ask" && mode != "selected")) {
		err = policy.ErrDenied
	}
	if errors.Is(err, engine.ErrConflict) || errors.Is(err, engine.ErrMissing) || errors.Is(err, policy.ErrDenied) {
		a.findReviews.discard(target)
	}
	return q, mode, err
}

func findReviewFailed(w http.ResponseWriter, ctx context.Context, err error) bool {
	switch {
	case ctx.Err() != nil:
		w.WriteHeader(http.StatusRequestTimeout)
	case errors.Is(err, errSearchHome):
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
	case errors.Is(err, errSearchBusy), errors.Is(err, errFindReviewCapacity):
		http.Error(w, err.Error(), http.StatusTooManyRequests)
	case err != nil:
		reply(w, nil, err)
	default:
		return false
	}
	return true
}

func (a *api) reviewFindScan(w http.ResponseWriter, r *http.Request, target findReviewTarget, scope string) {
	ctx := r.Context()
	query, mode, err := a.pendingFind(ctx, target)
	if findReviewFailed(w, ctx, err) {
		return
	}
	hit, err := a.scanPaths(ctx, scope, query, true)
	if !errors.Is(err, errSearchIncomplete) && findReviewFailed(w, ctx, err) {
		return
	}
	q, liveMode, err := a.pendingFind(ctx, target)
	if err == nil && (q != query || liveMode != mode) {
		err = engine.ErrConflict
	}
	if findReviewFailed(w, ctx, err) {
		return
	}
	files := make([]findFileChoice, 0, len(hit.files))
	for _, candidate := range hit.files {
		files = append(files, findFileChoice{Path: candidate.Path, Token: home.Token(32), file: candidate})
	}
	review, err := a.findReviews.start(target, mode, files)
	if findReviewFailed(w, ctx, err) {
		return
	}
	reply(w, struct {
		Text   string           `json:"text"`
		Ticket string           `json:"ticket"`
		Mode   string           `json:"mode"`
		Files  []findFileChoice `json:"files"`
	}{hit.text, review.ticket, mode, files}, nil)
}

func (a *api) reviewFindPreview(w http.ResponseWriter, r *http.Request, target findReviewTarget, token string) {
	ctx := r.Context()
	query, mode, err := a.pendingFind(ctx, target)
	if err == nil && mode != "ask" {
		err = policy.ErrDenied
	}
	if findReviewFailed(w, ctx, err) {
		return
	}
	review, file, err := a.findReviews.previewCandidate(target, token)
	if findReviewFailed(w, ctx, err) {
		return
	}
	result, err := a.readReviewFile(ctx, file)
	if findReviewFailed(w, ctx, err) {
		return
	}
	q, liveMode, err := a.pendingFind(ctx, target)
	if err == nil && (q != query || liveMode != mode) {
		err = engine.ErrConflict
	}
	if findReviewFailed(w, ctx, err) {
		return
	}
	snapshot, err := a.findReviews.setPreview(target, review, result)
	if findReviewFailed(w, ctx, err) {
		return
	}
	reply(w, snapshot, nil)
}

func (a *api) readReviewFile(ctx context.Context, file pathsearch.Candidate) (string, error) {
	result, err := localSearch(ctx, a.searchSlot, 5*time.Second, func(read context.Context) string {
		result, err := pathsearch.ReadCandidate(read, file)
		if err != nil {
			return ""
		}
		return result
	})
	if errors.Is(err, errSearchBusy) {
		return "", err
	}
	if err != nil || !pathsearch.ValidShared(result) {
		return "", engine.ErrConflict
	}
	return result, nil
}

func (a *api) findDisclosure(w http.ResponseWriter, r *http.Request, decision engine.FindDecision) {
	target := findReviewTarget{decision.RunID, decision.TaskID, decision.Seq}
	if !a.localFindAllowed() {
		a.findReviews.discard(target)
		reply(w, nil, policy.ErrDenied)
		return
	}
	request := r.Context()
	var claimed *findReview
	view, text, err := a.commands(r).DecideFindDisclosure(policy.Operator, decision, func(run context.Context, mode string) (string, error) {
		if run.Err() != nil || request.Err() != nil {
			return "", engine.ErrConflict
		}
		if !a.localFindAllowed() {
			return "", policy.ErrDenied
		}
		review, file, result, err := a.findReviews.claim(target, mode, decision.Scope, decision.Token)
		if err != nil {
			return "", err
		}
		claimed = review
		if decision.Scope == "share" && mode == "selected" {
			ctx, cancel := context.WithCancel(request)
			defer cancel()
			stop := context.AfterFunc(run, cancel)
			defer stop()
			result, err = a.readReviewFile(ctx, file)
			if err != nil {
				return "", err
			}
		}
		return result, nil
	}, func() bool {
		return claimed != nil && request.Err() == nil && a.localFindAllowed() && a.findReviews.stillClaimed(target, claimed)
	})
	if claimed != nil {
		a.findReviews.finish(target, claimed, err == nil)
	}
	if errors.Is(err, policy.ErrDenied) || errors.Is(err, engine.ErrMissing) {
		a.findReviews.discard(target)
	}
	if findReviewFailed(w, r.Context(), err) {
		return
	}
	if !a.localFindAllowed() {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	reply(w, struct {
		Text string      `json:"text"`
		View engine.View `json:"view"`
	}{text, view}, nil)
}
