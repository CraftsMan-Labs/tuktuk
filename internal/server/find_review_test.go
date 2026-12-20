package server

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"tuktuk/internal/agent"
	"tuktuk/internal/engine"
	"tuktuk/internal/home"
	"tuktuk/internal/model"
)

const fileReviewURL = "/api/ui/find/review"
const fileDecisionURL = "/api/ui/find?summary=1"

type fileReviewResult struct {
	Text   string           `json:"text"`
	Ticket string           `json:"ticket"`
	Mode   string           `json:"mode"`
	Files  []findFileChoice `json:"files"`
}

func TestFindFileReviewApproval(t *testing.T) {
	root := contractHome(t)
	userHome := filepath.Dir(root.Name())
	configuredState := filepath.Join(userHome, "other-state")
	t.Setenv("HOME", userHome)
	t.Setenv("TUKTUK_HOME", configuredState)
	const name = "gummy.py"
	const original = "def gummy():\n    return 'original excerpt'\n"
	const other = "def gummy():\n    return 'unselected excerpt'\n"
	const replacement = "def gummy():\n    return 'replacement excerpt'\n"
	write := func(dir, source string) string {
		t.Helper()
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(source), 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	first := write(filepath.Join(userHome, "alpha"), original)
	second := write(filepath.Join(userHome, "beta"), other)
	for _, dir := range []string{root.Name(), configuredState, filepath.Join(userHome, ".hidden")} {
		write(dir, "do_not_show_or_share = True\n")
	}
	outputs := make(chan string, 10)
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "GET /v1/models":
			io.WriteString(w, `{"data":[{"id":"demo"}]}`)
		case "POST /v1/responses":
			var request struct {
				Input []struct {
					Type   string `json:"type"`
					CallID string `json:"call_id"`
					Output string `json:"output"`
				} `json:"input"`
			}
			wire, err := io.ReadAll(r.Body)
			if err != nil || json.Unmarshal(wire, &request) != nil || strings.Contains(string(wire), userHome) {
				t.Error("provider received invalid input or a private path", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			for _, item := range request.Input {
				if item.Type == "function_call_output" {
					if item.CallID != "find-call" {
						t.Error("file completion lost its Find call association")
					}
					select {
					case outputs <- item.Output:
					default:
						t.Error("unexpected repeated inference after Find")
					}
					io.WriteString(w, `{"model":"demo","status":"completed","usage":{"output_tokens":8},"output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Done."}]}]}`)
					return
				}
			}
			fmt.Fprintf(w, `{"model":"demo","status":"completed","usage":{"output_tokens":8},"output":[{"type":"function_call","id":"fc_1","call_id":"find-call","name":"find_path","arguments":%q,"status":"completed"}]}`, `{"kind":"file","name":"`+name+`"}`)
		default:
			t.Error("unexpected provider request", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer provider.Close()
	configure := func(mode string) {
		t.Helper()
		if err := home.Atomic(root, "models.json", fmt.Appendf(nil, `{"accounts":{"lab":{"mode":"local","url":%q,"models":["demo"],"file_sharing":{"demo":%q}}}}`, provider.URL+"/v1", mode)); err != nil {
			t.Fatal(err)
		}
	}
	open := func() (http.Handler, func()) {
		t.Helper()
		ctx, cancel := context.WithCancel(t.Context())
		h, e, err := newHandler(ctx, root, host, pathSearchCode)
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		stop := sync.OnceFunc(func() {
			cancel()
			e.Stop()
			e.Wait()
			<-h.watchDone
		})
		t.Cleanup(stop)
		return h, stop
	}
	configure("ask")
	h, stop := open()
	call := func(method, path string, cmd, dest any, status int) {
		t.Helper()
		data, err := json.Marshal(cmd)
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest(method, path, strings.NewReader(string(data)))
		r.Header.Set("Authorization", "Bearer "+pathSearchCode)
		w := contractResponse(t, h, r, status)
		if dest != nil {
			if err := json.Unmarshal(w.Body.Bytes(), dest); err != nil {
				t.Fatal(err)
			}
		}
	}
	pin := func(id string) findReviewTarget {
		t.Helper()
		var models []model.Account
		call(http.MethodGet, "/api/models", nil, &models, http.StatusOK)
		if len(models) != 1 || !models[0].LocalFind {
			t.Fatal("local Find account missing")
		}
		var preview, pending engine.View
		call(http.MethodPost, "/api/chat?summary=1", engine.ChatRequest{
			CommandID: "chat-" + id, Account: "lab", Model: "demo", Prompt: `["Explain gummy.py"]`, Tools: []string{"find_path"}, MaxTurns: 2,
		}, &preview, http.StatusOK)
		call(http.MethodPost, "/api/runs/"+preview.ID+"/model?summary=1", engine.ModelRequest{
			CommandID: "pin-" + id, TaskID: preview.Tasks[0].ID, Seq: preview.Tasks[0].Model.Seq, Binding: models[0].Binding, MaxTurns: 2,
		}, &pending, http.StatusOK)
		if len(pending.Tasks) != 1 || pending.Tasks[0].Phase != "find" || pending.Tasks[0].Model == nil {
			t.Fatal("Find proposal not pending", pending)
		}
		return findReviewTarget{pending.ID, pending.Tasks[0].ID, pending.Tasks[0].Model.Seq}
	}
	request := func(target findReviewTarget, key, value string) map[string]any {
		return map[string]any{"runId": target.RunID, "taskId": target.TaskID, "seq": target.Seq, key: value}
	}
	scan := func(target findReviewTarget, mode string) fileReviewResult {
		t.Helper()
		var result fileReviewResult
		call(http.MethodPost, fileReviewURL, request(target, "scope", "home"), &result, http.StatusOK)
		if result.Mode != mode || result.Ticket == "" || strings.Contains(result.Text, "excerpt") {
			t.Fatal("invalid response to private scan", result)
		}
		return result
	}
	choice := func(review fileReviewResult, path string) string {
		t.Helper()
		for _, file := range review.Files {
			if file.Path == path && file.Token != review.Ticket && file.Token != "" {
				return file.Token
			}
		}
		t.Fatal("exact eligible file not in review", path)
		return ""
	}
	decision := func(target findReviewTarget, scope, token, id string) engine.FindDecision {
		return engine.FindDecision{RunID: target.RunID, TaskID: target.TaskID, Seq: target.Seq, Scope: scope, Token: token, CommandID: id}
	}
	expectOutput := func(want string) {
		t.Helper()
		select {
		case got := <-outputs:
			if got != want || want == "" {
				t.Fatalf("unexpected provider continuation: got %q, want %q", got, want)
			}
		default:
			if want != "" {
				t.Fatal("expected provider continuation")
			}
		}
	}

	target := pin("ask")
	query := request(target, "scope", "home")
	body, err := json.Marshal(query)
	if err != nil {
		t.Fatal(err)
	}
	login := pathSearchRequest(h, "/api/login", `{"code":"`+pathSearchCode+`"}`, origin, "", nil)
	if login.Code != http.StatusNoContent {
		t.Fatal(login.Code, login.Body)
	}
	for _, auth := range []struct {
		origin, bearer string
		cookie         *http.Cookie
		status         int
	}{
		{origin, "", nil, http.StatusUnauthorized},
		{origin, "", login.Result().Cookies()[0], http.StatusForbidden},
		{"http://example.org", pathSearchCode, nil, http.StatusForbidden},
	} {
		w := pathSearchRequest(h, fileReviewURL, string(body), auth.origin, auth.bearer, auth.cookie)
		if w.Code != auth.status || strings.Contains(w.Body.String(), userHome) {
			t.Fatal(w.Code, w.Body)
		}
	}
	for field, value := range map[string]any{"name": name, "token": nil, "path": first, "root": userHome} {
		query[field] = value
		call(http.MethodPost, fileReviewURL, query, nil, http.StatusBadRequest)
		delete(query, field)
	}
	t.Setenv("TUKTUK_PROFILE", "restricted")
	call(http.MethodPost, fileReviewURL, query, nil, http.StatusForbidden)
	t.Setenv("TUKTUK_PROFILE", "connected")
	stale := scan(target, "ask")
	review := scan(target, "ask")
	if len(review.Files) != 2 || strings.Contains(review.Text, root.Name()) || strings.Contains(review.Text, configuredState) {
		t.Fatal("a private state or unsafe file was offered for disclosure", review)
	}
	firstToken, secondToken := choice(review, first), choice(review, second)
	call(http.MethodPost, fileDecisionURL, decision(target, "private", stale.Ticket, "stale"), nil, http.StatusConflict)
	call(http.MethodPost, fileDecisionURL, decision(target, "share", firstToken, "not-previewed"), nil, http.StatusConflict)
	call(http.MethodPost, fileReviewURL, request(target, "token", review.Ticket), nil, http.StatusConflict)
	var earlier, snapshot findSnapshot
	call(http.MethodPost, fileReviewURL, request(target, "token", secondToken), &earlier, http.StatusOK)
	call(http.MethodPost, fileReviewURL, request(target, "token", firstToken), &snapshot, http.StatusOK)
	if !strings.Contains(snapshot.Result, original) || strings.Contains(snapshot.Result, userHome) || snapshot.Token == firstToken {
		t.Fatal("scan choice did not yield a path-free snapshot of the chosen file")
	}
	call(http.MethodPost, fileDecisionURL, decision(target, "share", earlier.Token, "superseded-preview"), nil, http.StatusConflict)
	expectOutput("")
	journal := "runs/" + target.RunID + "/events.jsonl"
	unapproved := string(contractFile(t, root, journal))
	for _, private := range []string{userHome, "original excerpt", "unselected excerpt", snapshot.Token, review.Ticket} {
		if strings.Contains(unapproved, private) {
			t.Fatal("unapproved content entered the journal")
		}
	}
	write(filepath.Dir(first), replacement)
	approve := decision(target, "share", snapshot.Token, "explicit-approval")
	approvalJSON, err := json.Marshal(approve)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	req := httptest.NewRequest(http.MethodPost, fileDecisionURL, strings.NewReader(string(approvalJSON))).WithContext(ctx)
	req.Header.Set("Authorization", "Bearer "+pathSearchCode)
	contractResponse(t, h, req, http.StatusRequestTimeout)
	expectOutput("")
	var response struct {
		Text string      `json:"text"`
		View engine.View `json:"view"`
	}
	call(http.MethodPost, fileDecisionURL, approve, &response, http.StatusOK)
	if response.Text != "" || response.View.Status != "completed" {
		t.Fatal("approved Find did not complete without returning private search text", response)
	}
	expectOutput(snapshot.Result)
	stop()
	h, _ = open()
	call(http.MethodPost, fileDecisionURL, approve, &response, http.StatusOK)
	if response.Text != "" || response.View.Status != "completed" {
		t.Fatal("replay lost the committed command", response)
	}
	wrongToken := approve
	wrongToken.Token = earlier.Token
	call(http.MethodPost, fileDecisionURL, wrongToken, nil, http.StatusConflict)
	call(http.MethodPost, fileDecisionURL, decision(target, "share", snapshot.Token, "reused-token"), nil, http.StatusConflict)
	expectOutput("")
	audited := string(contractFile(t, root, "audit.jsonl"))
	if !strings.Contains(audited, `"action":"local.find.review"`) {
		t.Fatal("review was not audited")
	}
	for _, entry := range []string{audited, string(contractFile(t, root, journal))} {
		for _, private := range []string{userHome, pathSearchCode, "unselected excerpt", "replacement excerpt", review.Ticket, snapshot.Token} {
			if strings.Contains(entry, private) {
				t.Fatal("private data entered a routine record")
			}
		}
	}

	configure("selected")
	selected := pin("selected")
	selectedReview := scan(selected, "selected")
	selectedToken := choice(selectedReview, first)
	call(http.MethodPost, fileReviewURL, request(selected, "token", selectedToken), nil, http.StatusForbidden)
	call(http.MethodPost, fileDecisionURL, decision(selected, "private", review.Ticket, "wrong-review"), nil, http.StatusConflict)
	// Identical bytes at the exact path still don't confer authority to a new file.
	swap := write(filepath.Join(userHome, "swap"), replacement)
	if err := os.Rename(swap, first); err != nil {
		t.Fatal(err)
	}
	call(http.MethodPost, fileDecisionURL, decision(selected, "share", selectedToken, "replaced-file"), nil, http.StatusConflict)
	expectOutput("")
	call(http.MethodPost, fileDecisionURL, decision(selected, "private", selectedReview.Ticket, "keep-private"), nil, http.StatusOK)
	expectOutput(agent.FindPrivate)

	selected = pin("direct-selected")
	selectedReview = scan(selected, "selected")
	call(http.MethodPost, fileDecisionURL, decision(selected, "share", choice(selectedReview, second), "direct-share"), nil, http.StatusOK)
	select {
	case output := <-outputs:
		if !strings.Contains(output, other) || strings.Contains(output, userHome) {
			t.Fatal("selected mode did not disclose the current chosen file only")
		}
	default:
		t.Fatal("explicit selection did not continue the model")
	}

	cancelled := pin("cancelled")
	cancelledReview := scan(cancelled, "selected")
	call(http.MethodPost, "/api/runs/"+cancelled.RunID+"/cancel", engine.CancelRequest{TaskID: cancelled.TaskID, CommandID: "cancel"}, nil, http.StatusOK)
	call(http.MethodPost, fileDecisionURL, decision(cancelled, "share", choice(cancelledReview, first), "cancelled-share"), nil, http.StatusConflict)
	expectOutput("")

	for _, path := range []string{first, second} {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	unmatched := pin("no-match")
	unmatchedReview := scan(unmatched, "selected")
	if len(unmatchedReview.Files) != 0 {
		t.Fatal("no-match review returned selectable files")
	}
	call(http.MethodPost, fileDecisionURL, decision(unmatched, "private", unmatchedReview.Ticket, "nothing-to-share"), nil, http.StatusOK)
	expectOutput(agent.FindPrivate)

	write(filepath.Dir(first), original)

	revoked := pin("revoked")
	revokedReview := scan(revoked, "selected")
	configure("private")
	call(http.MethodPost, fileDecisionURL, decision(revoked, "share", choice(revokedReview, first), "revoked-share"), nil, http.StatusForbidden)
	expectOutput("")
}

func TestFindReviewExpiryAndCapacity(t *testing.T) {
	var reviews findReviewStore
	t.Cleanup(reviews.close)
	var first *findReview
	for seq := 1; seq <= maxFindReviews; seq++ {
		review, err := reviews.start(findReviewTarget{Seq: seq}, "ask", nil)
		if err != nil {
			t.Fatal(err)
		}
		if seq == 1 {
			first = review
		}
	}
	if _, err := reviews.start(findReviewTarget{Seq: maxFindReviews + 1}, "ask", nil); err != errFindReviewCapacity {
		t.Fatal("active unexpired reviews exceeded their cap", err)
	}
	target := findReviewTarget{Seq: 1}
	claimed, _, _, err := reviews.claim(target, "ask", "private", first.ticket)
	if err != nil || !reviews.stillClaimed(target, claimed) {
		t.Fatal("fresh ticket could not enter decision", err)
	}
	if _, err := reviews.start(target, "ask", nil); err != engine.ErrConflict {
		t.Fatal("new review replaced an in-flight decision", err)
	}
	reviews.mu.Lock()
	first.until = time.Now().Add(-time.Second)
	reviews.mu.Unlock()
	if reviews.stillClaimed(target, claimed) {
		t.Fatal("expired ticket retained authority during a decision")
	}
	if _, _, _, err := reviews.claim(target, "ask", "private", first.ticket); err != engine.ErrConflict {
		t.Fatal("expired review authorized a decision", err)
	}
	if _, err := reviews.start(findReviewTarget{Seq: maxFindReviews + 1}, "ask", nil); err != nil {
		t.Fatal("expired review prevented another scan", err)
	}
}
