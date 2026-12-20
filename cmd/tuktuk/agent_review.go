package main

import (
	"bufio"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"

	"tuktuk/internal/agent"
	"tuktuk/internal/engine"
	"tuktuk/internal/home"
	"tuktuk/internal/model"
	"tuktuk/internal/plan"
)

type taskView struct {
	Tasks                  []engine.Task `json:"tasks"`
	ModelAttemptsRemaining *int          `json:"modelAttemptsRemaining"`
	OutputTokensRemaining  *int          `json:"outputTokensRemaining"`
}

func (c client) agentReview(args []string, input io.Reader, out io.Writer) error {
	if len(args) < 4 || len(args) > 5 {
		return errors.New(usage)
	}
	runID, taskID, decision := args[0], args[1], args[3]
	seq, err := strconv.Atoi(args[2])
	if err != nil || seq < 1 || !plan.ValidID(runID) || !plan.ValidID(taskID) {
		return errors.New(usage)
	}
	var feedback string
	switch decision {
	case "accept", "reject":
		if len(args) != 4 {
			return errors.New(usage)
		}
	case "revise":
		if len(args) != 5 {
			return errors.New(usage)
		}
		text, err := readFile(args[4], agent.MaxFeedbackBytes)
		if err != nil {
			return fmt.Errorf("cannot read feedback file (maximum %d bytes)", agent.MaxFeedbackBytes)
		}
		feedback = string(text)
		if !agent.ValidFeedback(feedback) {
			return errors.New("feedback must be nonblank UTF-8 without NUL")
		}
	default:
		return errors.New(usage)
	}

	path := "runs/" + runID
	data, err := c.call(http.MethodGet, path, nil)
	if err != nil {
		return err
	}
	var view taskView
	if json.Unmarshal(data, &view) != nil {
		return errors.New("invalid run response")
	}
	for _, task := range view.Tasks {
		m := task.Model
		if task.ID != taskID || task.State != "waiting" || m == nil || m.Seq != seq || m.Agent == nil {
			continue
		}
		switch task.Phase {
		case "answer":
		case "workspace":
			if m.Agent.Proposal == nil {
				continue
			}
			if decision != "revise" {
				return errors.New("use tuktuk workspace to approve or reject a workspace proposal")
			}
		default:
			continue
		}
		if err := confirmAgentReview(input, out, runID, task, decision, feedback, view.ModelAttemptsRemaining); err != nil {
			return err
		}
		cmd := engine.AgentReview{TaskID: taskID, Seq: seq, CommandID: home.Token(16), Decision: decision, Feedback: feedback}
		if _, err := fmt.Fprintf(out, "Command ID: %s\n", cmd.CommandID); err != nil {
			return err
		}
		return c.submitAgentReview(out, runID, cmd)
	}
	return errors.New("not the active agent review")
}

func confirmAgentReview(input io.Reader, out io.Writer, runID string, task engine.Task, decision, feedback string, runRemaining *int) error {
	m := task.Model
	a := m.Agent
	remaining := a.MaxTurns - a.Turn
	if runRemaining != nil {
		remaining = min(remaining, *runRemaining)
	}
	if decision == "revise" && remaining <= 0 {
		return errors.New("no model turns remain for revision")
	}
	if _, err := fmt.Fprintf(out, "Run: %s\nTask: %s\nSequence: %d\nAccount: %+q\nModel: %+q\nRemaining model requests: %d\n",
		runID, task.ID, m.Seq, m.Account, m.Model, remaining); err != nil {
		return err
	}
	if task.Phase == "answer" {
		if _, err := fmt.Fprintf(out, "Draft (quoted):\n%+q\n", a.Draft); err != nil {
			return err
		}
	} else {
		if _, err := fmt.Fprintf(out, "Unapplied workspace proposal\nWorkspace: %+q\n", a.Workspace); err != nil {
			return err
		}
		if err := printProposal(out, a.Proposal); err != nil {
			return err
		}
	}
	var question string
	switch decision {
	case "accept":
		question = "Accept this draft as task output and continue the workflow? Type accept:"
	case "revise":
		if _, err := fmt.Fprintf(out, "Feedback (quoted):\n%+q\n", feedback); err != nil {
			return err
		}
		question = "Return this for revision? This does not authorize another model request. Type revise:"
	default:
		return nil
	}
	if _, err := fmt.Fprintln(out, question); err != nil {
		return err
	}
	line, err := bufio.NewReaderSize(input, 16).ReadSlice('\n')
	if err != nil || (string(line) != decision+"\n" && string(line) != decision+"\r\n") {
		return errors.New("agent review not confirmed")
	}
	return nil
}

func (c client) submitAgentReview(out io.Writer, runID string, cmd engine.AgentReview) error {
	body, err := json.Marshal(cmd)
	if err != nil {
		return errors.New("cannot encode agent review")
	}
	data, err := c.call(http.MethodPost, "runs/"+runID+"/agent-review", body)
	if err != nil {
		return err
	}
	switch cmd.Decision {
	case "accept":
		_, err = fmt.Fprintln(out, "Draft accepted.")
	case "reject":
		_, err = fmt.Fprintln(out, "Draft rejected.")
	case "revise":
		if _, err := fmt.Fprintln(out, "Revision recorded. No model request was authorized."); err != nil {
			return err
		}
		var view taskView
		if json.Unmarshal(data, &view) != nil {
			return errors.New("invalid review response; check the current run before retrying")
		}
		for _, task := range view.Tasks {
			if m := task.Model; task.ID == cmd.TaskID && task.State == "waiting" && task.Phase == "model" && m != nil && model.ValidBinding(m.Binding) {
				_, err = fmt.Fprintf(out, "To preview and authorize the next request: tuktuk model %s %s %d %s\n", runID, cmd.TaskID, m.Seq, m.Binding)
				return err
			}
		}
	}
	return err
}
