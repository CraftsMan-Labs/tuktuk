package tui

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"tuktuk/internal/agent"
	"tuktuk/internal/builtin"
	"tuktuk/internal/engine"
	"tuktuk/internal/extensions"
	"tuktuk/internal/model"
	"tuktuk/internal/plan"
)

// Sender is the CLI's loopback-only, no-redirect transport.
type Sender func(*http.Request, time.Duration) (*http.Response, error)
type api struct {
	url, secret string
	send        Sender
}

const pageSize = 16

type update struct {
	runs     []engine.Summary
	plans    []string
	view     *engine.View
	accounts []model.Account
	options  model.LoginOptions
	link     string
	err      error
	partial  string
	toolCall *agent.Observation
	sessions engine.PageResult[engine.SessionSummary]
	activity engine.PageResult[engine.Activity]
	session  engine.Session
	cards    []extensions.CardInfo
	preview  extensions.Preview
	tools    []builtin.Info
	toolPage builtin.Page
	findText string

	findScan    *findScanReply
	findPreview *findPreviewReply
}

type query struct {
	kind           string
	id             string
	after          int
	command        *action
	setup          bool
	search, taskID string
	decisions      bool
	plugin         *pluginRequest
	tool           builtin.Request
	find           findRequest
	findDecision   engine.FindDecision
	findReview     findReviewRequest
	chat           *chatPreview
}

func (s api) open(ctx context.Context, path string, body []byte, stream bool) (*http.Response, error) {
	return s.openPath(ctx, "v1/"+path, body, stream, "")
}

func (s api) openPath(ctx context.Context, path string, body []byte, stream bool, revision string) (*http.Response, error) {
	method, timeout := "GET", 15*time.Second
	if body != nil {
		method, timeout = "POST", 15*time.Minute
	}
	if stream {
		timeout = 0
	}
	req, err := http.NewRequestWithContext(ctx, method, s.url+"/api/"+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+s.secret)
	req.Header.Set("Content-Type", "application/json")
	if revision != "" {
		req.Header.Set("X-TukTuk-Revision", revision)
	}
	if path == "plugins/import" || path == "plugins/preview" || strings.HasSuffix(path, "/update") {
		req.Header.Set("Content-Type", "application/zip")
	}
	res, err := s.send(req, timeout)
	if err != nil {
		return nil, errors.New("cannot reach server")
	}
	return res, nil
}

func (s api) request(ctx context.Context, path string, body []byte, dest any) error {
	res, err := s.open(ctx, path, body, dest == nil)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d %s", res.StatusCode, http.StatusText(res.StatusCode))
	}
	if dest == nil {
		var notification [10]byte
		if _, err := io.ReadFull(res.Body, notification[:]); err != nil || string(notification[:]) != "data: {}\n\n" {
			return errors.New("live stream interrupted")
		}
		return nil
	}
	reader := io.LimitedReader{R: res.Body, N: 16 << 20}
	if json.UnmarshalRead(&reader, dest) != nil || reader.N == 0 {
		return errors.New("invalid or oversized server reply")
	}
	return nil
}

func (s api) fetch(ctx context.Context, q query) (u update) {
	switch q.kind {
	case "find":
		u.findText, u.err = s.findPaths(ctx, q.find)
	case "provider":
		u.err = s.saveProvider(ctx, q.command.body)
	case "catalog", "permission", "tool", "distribution":
		u.err = s.fetchBuiltin(ctx, q, &u)
	case "plugins":
		u.err = s.pluginAction(ctx, q.plugin, &u)
	case "sessions", "activity", "resume":
		s.fetchWorkspace(ctx, q, &u)
	case "login", "logout":
		u.err = s.request(ctx, "models/accounts", nil, &u.options)
	case "disconnect":
		u.err = s.disconnect(ctx, q.id)
	case "runs":
		u.err = s.request(ctx, "runs", nil, &u.runs)
	case "plans":
		u.err = s.request(ctx, "plans", nil, &u.plans)
	case "find-decision":
		u = s.sendFindDecision(ctx, q.findDecision)
	case "find-review":
		u = s.reviewFind(ctx, q.findReview)
	case "models", "find-models":
		u.err = s.request(ctx, "models", nil, &u.accounts)
	case "submit", "find-cancel":
		var v engine.View
		if q.command.verb == "signal" {
			var reply struct {
				Run engine.View `json:"run"`
			}
			u.err = s.request(ctx, q.command.path+"?summary=1", q.command.body, &reply)
			v = reply.Run
		} else {
			u.err = s.request(ctx, q.command.path+"?summary=1", q.command.body, &v)
		}
		if u.err == nil {
			u.view = &v
		}
	case "watch", "page":
		if !plan.ValidID(q.id) {
			u.err = errors.New("invalid run ID")
			return
		}
		path := "runs/" + q.id
		if q.kind == "watch" {
			u.err = s.request(ctx, fmt.Sprintf("%s/events?notify=1&after=%d", path, q.after), nil, nil)
			if u.err != nil {
				return
			}
			q.after = max(0, q.after+1-pageSize)
		}
		var v engine.View
		u.err = s.request(ctx, fmt.Sprintf("%s?after=%d&limit=%d", path, q.after, pageSize), nil, &v)
		if u.err == nil {
			u.view = &v
		}
	}
	if v := u.view; v != nil && (!plan.ValidID(v.ID) || q.id != "" && q.id != v.ID || len(v.Tasks) == 0 || v.LastSeq < 1) {
		u.err = errors.New("invalid run response")
	}
	return
}

// Give each request a private mailbox. A response already queued when the
// operator leaves a screen can never replace a newer selection or review.
func (a *console) load(q query) {
	a.stopRequest()
	ctx, cancel := context.WithCancel(a.ctx)
	out := make(chan update, 2) // sign-in has one progress event before the final result
	a.pending, a.cancel, a.results = q, cancel, out
	if q.kind == "submit" && a.screen == "chat" && q.command.verb == "authorize" {
		go a.api.streamChat(ctx, q, out)
		return
	}
	if q.kind == "connect" {
		go a.api.connect(ctx, q, out)
		return
	}
	go func(s api) { out <- s.fetch(ctx, q) }(a.api)
}

func (a *console) stopRequest() {
	if a.cancel != nil {
		a.cancel()
		a.cancel = nil
	}
	a.results = nil
	a.pending = query{}
}

func (a *console) page(after int) { a.load(query{kind: "page", id: a.view.ID, after: after}) }

func (a *console) watch() {
	if a.results == nil && a.layer == "" && a.screen == "detail" && a.live() {
		a.load(query{kind: "watch", id: a.view.ID, after: a.view.LastSeq})
	}
}

func (a *console) receive(u update) {
	q := a.pending
	if u.toolCall != nil {
		a.chat.partial = ""
		a.chat.addToolCall(u.toolCall, len(a.chat.messages))
		a.transcript()
		return
	}
	if u.partial != "" {
		a.chat.partial = u.partial
		a.transcript()
		return
	}
	if q.kind == "connect" && u.link != "" {
		a.browserLogin(u.link)
		return
	}
	a.stopRequest()
	if q.kind == "catalog" || q.kind == "permission" || q.kind == "tool" || q.kind == "distribution" {
		a.builtinResult(q, u)
		return
	}
	if q.kind == "plugins" {
		a.pluginResult(q.plugin, u)
		return
	}
	if a.screen == "chat" && q.kind != "runs" && q.kind != "page" {
		a.chatResult(q, u)
		return
	}
	if u.err != nil {
		a.notice = u.err.Error() + "  /  r refresh"
		if q.command != nil {
			a.notice = "Check receipt " + q.command.id + " before retry: " + u.err.Error()
		}
		return
	}
	switch q.kind {
	case "runs", "plans":
		keep := ""
		if q.kind == "runs" {
			keep = a.view.ID
		}
		a.runs, a.plans = u.runs, u.plans
		a.rows, a.lines = nil, nil
		a.view = engine.View{Summary: engine.Summary{ID: keep}}
		a.history = false
		a.screen = q.kind
		a.filter = ""
		a.filterList(keep)
		a.scroll = 0
	case "models":
		if err := a.modelConsent(u.accounts); err != nil {
			a.notice = err.Error()
			a.watch()
		}
	case "page", "submit", "watch":
		v := u.view
		if v.ID != a.view.ID {
			a.task = 0
			for i, t := range v.Tasks {
				if t.Approval != nil || t.Review != nil || t.Model != nil || t.Phase == "reconcile" {
					a.task = i
					break
				}
			}
		}
		if q.taskID != "" {
			for i, t := range v.Tasks {
				if t.ID == q.taskID {
					a.task = i
					break
				}
			}
		}
		a.task = min(a.task, len(v.Tasks)-1)
		if a.screen == "chat" {
			a.layer = ""
			a.browser = workspaceBrowser{}
		}
		a.screen, a.view, a.scroll = "detail", *v, 0
		if q.kind == "submit" {
			a.notice = "Recorded  /  " + q.command.id
		}
		if q.kind == "submit" || !a.history && len(v.Events) > 0 && v.Events[len(v.Events)-1].Seq < v.LastSeq {
			a.lines, a.rows = nil, nil
			a.history = false
			a.page(max(0, v.LastSeq-pageSize))
			return
		}
		a.rebuild()
		if !a.history {
			a.watch()
		}
	}
}
