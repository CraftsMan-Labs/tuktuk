package tui

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"tuktuk/internal/agent"
	"tuktuk/internal/engine"
	"tuktuk/internal/home"
	"tuktuk/internal/model"
	"tuktuk/internal/plan"
	"tuktuk/internal/workspace"
)

// Once the review opens, do not look up a newer sequence, grant or digest.
type action struct {
	verb, path, id string
	body           []byte
}

func (a *console) review(verb, path, id string, cmd any, details ...string) {
	body, err := json.Marshal(cmd)
	if err != nil {
		a.notice = "Invalid command"
		return
	}
	a.overlay("confirm")
	a.action = &action{verb, path, id, body}
	if path != "runs" {
		t := a.selected()
		a.lines = append(a.lines, "Run   "+a.view.ID, "Task  "+t.ID+"  /  "+t.StepID)
	}
	a.lines = append(a.lines, details...)
	a.lines = append(a.lines, "Command  "+id)
	a.rebuild()
}

func (a *console) decide(verb string) {
	t := a.selected()
	id := home.Token(16)
	base := "runs/" + a.view.ID + "/"
	switch {
	case verb == "cancel":
		a.review(verb, base+"cancel", id, engine.CancelRequest{TaskID: t.ID, CommandID: id}, "Stop this task and its children. External writes cannot be undone.")
	case t.Approval != nil:
		p := t.Approval
		a.review(verb, base+"decision", id, engine.Decision{RunID: a.view.ID, StepID: p.StepID, ApprovalSeq: p.ApprovalSeq, Decision: verb, CommandID: id}, "Prompt  "+quote(p.Prompt))
	case t.Review != nil:
		a.effectReview(verb, "")
	case t.Model != nil && t.Model.Agent != nil && t.Phase == "workspace" && t.Model.Agent.Proposal != nil:
		m := t.Model
		p := m.Agent.Proposal
		details := []string{m.Account + " / " + m.Model, "Workspace  " + m.Agent.Workspace, "File  " + quote(p.Path), "SHA-256  " + p.SHA256}
		if p.Check != nil {
			details = append(details, "Entire file on stdin to: "+encoded(p.Check))
		} else if p.WholeFile {
			details = append(details, "Replace entire file  "+quote(p.Old), "With  "+quote(p.New))
		} else {
			details = append(details, "Replace once  "+quote(p.Old), "With  "+quote(p.New))
		}
		if verb == "approve" {
			details = append(details, fmt.Sprintf("Apply and continue for up to %d further model calls.", m.Agent.MaxTurns-m.Agent.Turn))
		}
		a.review(verb, base+"workspace", id, engine.WorkspaceDecision{TaskID: t.ID, Seq: m.Seq, CommandID: id, Decision: verb}, details...)
	case t.Phase == "answer" && t.Model != nil && t.Model.Agent != nil:
		if verb == "approve" {
			verb = "accept"
		}
		a.agentReview(verb, "")
	default:
		a.notice = "No active decision on this task"
	}
}

func (a *console) effectReview(verb, edit string) {
	t := a.selected()
	r := t.Review
	cmd := engine.ReviewRequest{TaskID: t.ID, StepID: r.StepID, ApprovalSeq: r.ApprovalSeq, Digest: r.Digest, PolicyDigest: r.PolicyDigest, Decision: verb, CommandID: home.Token(16)}
	details := []string{"Action  " + r.Action, "Destination  " + encoded(r.Target), "Policy  " + r.PolicyVersion + " / " + r.PolicyDigest, "SHA-256  " + r.Digest, "Body  " + quote(r.Body)}
	if verb == "edit" {
		cmd.Body = jsontext.Value(edit)
		details = append(details, "Replacement (requires new review)  "+quote(edit))
	}
	a.review(verb, "runs/"+a.view.ID+"/review", cmd.CommandID, cmd, details...)
}

func (a *console) agentReview(verb, feedback string) {
	t := a.selected()
	m := t.Model
	cmd := engine.AgentReview{TaskID: t.ID, Seq: m.Seq, CommandID: home.Token(16), Decision: verb, Feedback: feedback}
	details := []string{m.Account + " / " + m.Model}
	if t.Phase == "answer" {
		details = append(details, "Draft  "+quote(m.Agent.Draft))
	} else {
		details = append(details, "Proposal  "+encoded(m.Agent.Proposal))
	}
	if verb == "revise" {
		details = append(details, "Feedback  "+quote(feedback), "Revision requires fresh model consent.")
	}
	a.review(verb, "runs/"+a.view.ID+"/agent-review", cmd.CommandID, cmd, details...)
}

func billingMode(mode string) string {
	switch mode {
	case "local":
		return "Local inference"
	case "api":
		return "Separate API billing"
	case "anthropic":
		return "Anthropic Messages (provider pricing)"
	case "custom", "custom-responses":
		return "Custom API key (provider pricing)"
	case "chatgpt":
		return "ChatGPT subscription usage"
	}
	return ""
}

func (a *console) modelConsent(accounts []model.Account) error {
	t := a.selected()
	m := t.Model
	native := a.view.PlanID == "chat" && m.Agent != nil
	if native && m.Warning != "" {
		return errors.New("Native chat did not confirm this attempt. Do not resend; inspect the recorded run.")
	}
	for _, account := range accounts {
		if account.Account != m.Account || account.Status != "ready" || !model.ValidBinding(account.Binding) || !slices.Contains(account.Models, m.Model) || m.Binding != "" && m.Binding != account.Binding {
			continue
		}
		cmd := engine.ModelRequest{TaskID: t.ID, Seq: m.Seq, Binding: account.Binding, CommandID: home.Token(16)}
		billing := billingMode(account.Mode)
		if billing == "" {
			continue
		}
		details := []string{m.Account + " / " + m.Model + "  -  " + billing, "Identity  " + quote(account.Identity), "Destination  " + quote(model.Endpoint(account.Mode, account.URL))}
		calls := 1
		if p := m.Agent; p != nil {
			cmd.MaxTurns = p.MaxTurns
			calls = p.MaxTurns - p.Turn + 1
			details = append(details, "Tools  "+strings.Join(p.Tools, ", "))
			if native {
				if slices.Contains(p.Tools, "find_path") {
					if !account.LocalFind {
						return errors.New("Private local search is not allowed")
					}
					details = append(details, "Local searches require separate review.", findPrivacyNotice(sharesFiles(account.FileSharing[m.Model])))
				}
				details = append(details, "Subsequent requests can include staged tool inputs and results.")
			} else {
				details = append(details, "Subsequent prompts include tool inputs, results and review feedback.")
			}
			if slices.ContainsFunc(p.Tools, workspace.IsTool) {
				g, ok := account.Workspaces[m.Model]
				if !ok || account.Mode != "local" || !g.Allows(p.Tools) || p.Workspace != "" && p.Workspace != g.ID {
					return errors.New("Workspace is not granted")
				}
				cmd.Workspace = g.ID
				if native {
					details = append(details, "Staged read-only grant  "+g.ID)
					for _, path := range g.Files {
						details = append(details, "  "+quote(path))
					}
				} else {
					details = append(details, "Workspace grant  "+encoded(g), "Each edit, write or check requires separate approval.")
				}
			}
			if p.ReviewFinal {
				details = append(details, "Final answers require review.")
			}
		}
		if n := a.view.ModelAttemptsRemaining; n != nil {
			calls = min(calls, *n)
		}
		if calls < 1 {
			return errors.New("No model attempts left")
		}
		details = append(details, fmt.Sprintf("Authorize up to %d model request(s).", calls))
		if n := a.view.OutputTokensRemaining; n != nil {
			details = append(details, fmt.Sprintf("Run token budget remaining: %d", *n))
		}
		if m.Warning != "" {
			details = append(details, "Warning  "+quote(m.Warning))
		}
		if m.Binding != "" {
			details = append(details, "Retry can incur duplicate charges.")
		}
		details = append(details, "Prompt before policy redaction  "+quote(m.Prompt))
		a.review("authorize", "runs/"+a.view.ID+"/model", cmd.CommandID, cmd, details...)
		return nil
	}
	return errors.New("No matching ready account and model")
}

func (a *console) submitInput() {
	value := a.input
	switch a.layer {
	case "filter":
		a.layer = ""
		return
	case "revise":
		if !agent.ValidFeedback(value) {
			a.notice = "Enter nonblank feedback (up to 2048 bytes)"
			return
		}
		a.agentReview("revise", value)
		return
	case "signal":
		name, key, ok := strings.Cut(value, " ")
		if !ok || !plan.ValidID(name) || !plan.ValidID(key) {
			a.notice = "Enter signal name and key separated by a space"
			return
		}
		a.signal, a.key = name, key
		a.overlay("value")
		return
	}
	if value == "" && a.layer == "start" {
		value = "{}"
	}
	data := jsontext.Value(value)
	if data.Kind() != '{' || !data.IsValid() {
		a.notice = "Expected a JSON object"
		return
	}
	id := home.Token(16)
	switch a.layer {
	case "start":
		if _, err := plan.ParseInput(data); err != nil {
			a.notice = "Invalid workflow input"
			return
		}
		cmd := engine.Start{PlanID: a.plans[a.matches[a.index]], Input: data, CommandID: id}
		a.review("start", "runs", id, cmd, "Workflow  "+cmd.PlanID, "Input  "+quote(value))
	case "edit":
		a.effectReview("edit", value)
	case "value":
		cmd := engine.SignalRequest{TaskID: a.selected().ID, Signal: a.signal, Key: a.key, Version: 1, Value: data, CommandID: id}
		a.review("signal", "runs/"+a.view.ID+"/signals", id, cmd, "Signal  "+a.signal+" / "+a.key, "Value  "+quote(value))
	}
}

func quote(s string) string { return strconv.QuoteToASCII(s) }
func encoded(v any) string  { data, _ := json.Marshal(v); return string(data) }
