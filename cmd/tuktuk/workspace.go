package main

import (
	"bufio"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"

	"tuktuk/internal/engine"
	"tuktuk/internal/home"
	"tuktuk/internal/plan"
	"tuktuk/internal/workspace"
)

func printCheck(out io.Writer, check *workspace.Check) error {
	_, err := fmt.Fprintf(out, "Checker: %+q\nArguments: %+q\nExecutable SHA-256: %+q\n", check.Path, check.Args, check.SHA256)
	return err
}

func printProposal(out io.Writer, p *workspace.Proposal) error {
	if _, err := fmt.Fprintf(out, "File: %+q\nFile SHA-256: %+q\n", p.Path, p.SHA256); err != nil {
		return err
	}
	if p.Check != nil {
		if err := printCheck(out, p.Check); err != nil {
			return err
		}
		_, err := fmt.Fprintln(out, "If approved, the checker will receive the entire file on stdin.")
		return err
	}
	if p.WholeFile {
		_, err := fmt.Fprintf(out, "Replace entire file: %+q\nWith: %+q\n", p.Old, p.New)
		return err
	}
	_, err := fmt.Fprintf(out, "Replace once: %+q\nWith: %+q\n", p.Old, p.New)
	return err
}

func (c client) workspace(args []string, input io.Reader, out io.Writer) error {
	runID, taskID, decision := args[0], args[1], args[3]
	seq, err := strconv.Atoi(args[2])
	if err != nil || seq < 1 || !plan.ValidID(runID) || !plan.ValidID(taskID) || (decision != "approve" && decision != "reject") {
		return errors.New(usage)
	}
	path := "runs/" + runID
	data, err := c.call(http.MethodGet, path, nil)
	if err != nil {
		return err
	}
	var view struct {
		Tasks []engine.Task `json:"tasks"`
	}
	if err := json.Unmarshal(data, &view); err != nil {
		return err
	}
	for _, task := range view.Tasks {
		m := task.Model
		if task.ID != taskID || task.Phase != "workspace" || m == nil || m.Seq != seq || m.Agent == nil || m.Agent.Proposal == nil {
			continue
		}
		if _, err := fmt.Fprintf(out, "Run: %s\nTask: %s\nSequence: %d\nAccount: %q\nModel: %q\nWorkspace: %q\n",
			runID, taskID, seq, m.Account, m.Model, m.Agent.Workspace); err != nil {
			return err
		}
		if err := printProposal(out, m.Agent.Proposal); err != nil {
			return err
		}
		if decision == "approve" {
			if _, err := fmt.Fprintf(out, "Apply this action and continue for up to %d more model requests? Type approve:\n", m.Agent.MaxTurns-m.Agent.Turn); err != nil {
				return err
			}
			line, err := bufio.NewReaderSize(input, 16).ReadSlice('\n')
			if err != nil || (string(line) != "approve\n" && string(line) != "approve\r\n") {
				return errors.New("workspace action not authorized")
			}
		}
		cmd := engine.WorkspaceDecision{TaskID: taskID, Seq: seq, Decision: decision, CommandID: home.Token(16)}
		if err := printCommandID(cmd.CommandID); err != nil {
			return err
		}
		return c.post(path+"/workspace", cmd)
	}
	return errors.New("not the active workspace proposal")
}
