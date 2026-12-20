package server

import (
	"errors"
	"sync"
	"time"

	"tuktuk/internal/engine"
	"tuktuk/internal/home"
	"tuktuk/internal/pathsearch"
)

const (
	findReviewTTL  = 5 * time.Minute
	maxFindReviews = 64
)

var errFindReviewCapacity = errors.New("Too many active local file reviews.")

// All requests to this store have already authenticated as the sole operator.
// The run, task and proposal sequence scope every token; the stores of choices,
// tickets and snapshots give each token exactly one purpose.
type findReviewTarget struct {
	RunID  string `json:"runId"`
	TaskID string `json:"taskId"`
	Seq    int    `json:"seq"`
}

type findFileChoice struct {
	Path  string `json:"path"`
	Token string `json:"token"`
	file  pathsearch.Candidate
}

type findSnapshot struct {
	Result string `json:"result"`
	Token  string `json:"token"`
}

type findReview struct {
	mode, ticket string
	files        []findFileChoice
	until        time.Time
	timer        *time.Timer
	preview      findSnapshot
	busy         bool
}

type findReviewStore struct {
	mu      sync.Mutex
	reviews map[findReviewTarget]*findReview
	closed  bool
}

func (s *findReviewStore) remove(target findReviewTarget, review *findReview) {
	review.timer.Stop()
	delete(s.reviews, target)
}

func (s *findReviewStore) discard(target findReviewTarget) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if current := s.reviews[target]; current != nil {
		s.remove(target, current)
	}
}

func (s *findReviewStore) discardTask(runID, taskID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for target, review := range s.reviews {
		if target.RunID == runID && target.TaskID == taskID {
			s.remove(target, review)
		}
	}
}

func (s *findReviewStore) close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	for target, review := range s.reviews {
		s.remove(target, review)
	}
}

func (s *findReviewStore) start(target findReviewTarget, mode string, files []findFileChoice) (*findReview, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, engine.ErrStopping
	}
	now := time.Now()
	for key, review := range s.reviews {
		if !now.Before(review.until) {
			s.remove(key, review)
		}
	}
	if current := s.reviews[target]; current != nil {
		if current.busy {
			return nil, engine.ErrConflict
		}
		s.remove(target, current)
	}
	if len(s.reviews) >= maxFindReviews {
		return nil, errFindReviewCapacity
	}
	review := &findReview{mode: mode, ticket: home.Token(32), files: files, until: now.Add(findReviewTTL)}
	if s.reviews == nil {
		s.reviews = make(map[findReviewTarget]*findReview)
	}
	s.reviews[target] = review
	review.timer = time.AfterFunc(findReviewTTL, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.reviews[target] == review {
			s.remove(target, review)
		}
	})
	return review, nil
}

func (s *findReviewStore) get(target findReviewTarget, mode string) *findReview {
	review := s.reviews[target]
	if review == nil || review.busy || !time.Now().Before(review.until) {
		return nil
	}
	if review.mode != mode {
		s.remove(target, review)
		return nil
	}
	return review
}

func (review *findReview) candidate(token string) (pathsearch.Candidate, bool) {
	for _, choice := range review.files {
		if same(choice.Token, token) {
			return choice.file, true
		}
	}
	return pathsearch.Candidate{}, false
}

func (s *findReviewStore) previewCandidate(target findReviewTarget, token string) (*findReview, pathsearch.Candidate, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if review := s.get(target, "ask"); review != nil {
		if file, ok := review.candidate(token); ok {
			return review, file, nil
		}
	}
	return nil, pathsearch.Candidate{}, engine.ErrConflict
}

func (s *findReviewStore) setPreview(target findReviewTarget, review *findReview, result string) (findSnapshot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.get(target, "ask") != review {
		return findSnapshot{}, engine.ErrConflict
	}
	review.preview = findSnapshot{Result: result, Token: home.Token(32)}
	return review.preview, nil
}

// Reserve this review until the engine has committed or rejected the new
// decision. A competing scan/preview cannot replace it during authorization.
func (s *findReviewStore) claim(target findReviewTarget, mode, scope, token string) (*findReview, pathsearch.Candidate, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if review := s.get(target, mode); review != nil {
		switch {
		case scope == "private" && same(review.ticket, token):
			review.busy = true
			return review, pathsearch.Candidate{}, "", nil
		case scope == "share" && mode == "ask" && token != "" && same(review.preview.Token, token):
			review.busy = true
			return review, pathsearch.Candidate{}, review.preview.Result, nil
		case scope == "share" && mode == "selected":
			if file, ok := review.candidate(token); ok {
				review.busy = true
				return review, file, "", nil
			}
		}
	}
	return nil, pathsearch.Candidate{}, "", engine.ErrConflict
}

func (s *findReviewStore) stillClaimed(target findReviewTarget, review *findReview) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reviews[target] == review && time.Now().Before(review.until)
}

func (s *findReviewStore) finish(target findReviewTarget, review *findReview, accepted bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.reviews[target] != review {
		return
	}
	if accepted {
		s.remove(target, review)
		return
	}
	review.busy = false
}
