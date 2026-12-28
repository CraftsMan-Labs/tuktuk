package main

import (
	"bufio"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"

	"tuktuk/internal/engine"
	"tuktuk/internal/home"
	"tuktuk/internal/model"
	"tuktuk/internal/plan"
	"tuktuk/internal/tui"
	"tuktuk/internal/workspace"
)

func addModelAccount(root *os.Root, args []string) error {
	mode := "custom"
	if len(args) > 0 && strings.HasPrefix(args[0], "--") {
		switch args[0] {
		case "--responses":
			mode = "custom-responses"
		case "--anthropic":
			mode = "anthropic"
		default:
			return errors.New(usage)
		}
		args = args[1:]
	}
	if len(args) < 3 || strings.HasPrefix(args[0], "--") {
		return errors.New(usage)
	}
	if err := model.AddCustom(root, args[0], args[1], args[2:], mode, tui.ReadAPIKey); err != nil {
		return err
	}
	_, err := fmt.Printf("Added %s to models.json (connected). Open /model in TukTuk to select a model.\n", args[0])
	return err
}

func (c client) models(args []string) error {
	if len(args) == 0 {
		data, err := c.call(http.MethodGet, "models", nil)
		if err != nil {
			return err
		}
		_, err = fmt.Println(string(data))
		return err
	}
	if len(args) != 2 || (args[0] != "login" && args[0] != "logout") || !plan.ValidID(args[1]) {
		return errors.New(usage)
	}
	body, err := json.Marshal(struct {
		Account string `json:"account"`
	}{args[1]})
	if err != nil {
		return err
	}
	data, err := c.call(http.MethodPost, "models/"+args[0], body)
	if err != nil || args[0] == "logout" {
		return err
	}
	var login struct {
		URL string `json:"url"`
	}
	if json.Unmarshal(data, &login) != nil || login.URL == "" {
		return errors.New("invalid model login response")
	}
	_, err = fmt.Println(login.URL)
	return err
}

func (c client) model(args []string, confirm io.Reader, preview io.Writer) error {
	runID, taskID, binding := args[0], args[1], args[3]
	seq, err := strconv.Atoi(args[2])
	if err != nil || seq < 1 || !plan.ValidID(runID) || !plan.ValidID(taskID) || !model.ValidBinding(binding) {
		return errors.New(usage)
	}
	path := "runs/" + runID
	data, err := c.call(http.MethodGet, path, nil)
	if err != nil {
		return err
	}
	var v taskView
	if err := json.Unmarshal(data, &v); err != nil {
		return err
	}
	var pending *engine.ModelPreview
	for _, task := range v.Tasks {
		if task.ID == taskID && task.State == "waiting" && task.Phase == "model" {
			pending = task.Model
			break
		}
	}
	if pending == nil || pending.Seq != seq {
		return errors.New("not the active model request")
	}
	if pending.Binding != "" && pending.Binding != binding {
		return errors.New("retry requires the original model account binding")
	}
	if v.ModelAttemptsRemaining != nil {
		if *v.ModelAttemptsRemaining == 0 {
			return errors.New("no model attempts remain for this run")
		}
		if _, err := fmt.Fprintf(preview, "Remaining model attempts for this run: %d\n", *v.ModelAttemptsRemaining); err != nil {
			return err
		}
	}
	if v.OutputTokensRemaining != nil {
		if _, err := fmt.Fprintf(preview, "Output tokens available to reserve across this run: %d\n", *v.OutputTokensRemaining); err != nil {
			return err
		}
	}

	data, err = c.call(http.MethodGet, "models", nil)
	if err != nil {
		return err
	}
	var accounts []model.Account
	if err := json.Unmarshal(data, &accounts); err != nil {
		return err
	}
	for _, account := range accounts {
		if account.Account == pending.Account && account.Status == "ready" &&
			account.Binding == binding && slices.Contains(account.Models, pending.Model) {
			if err := confirmModel(confirm, preview, runID, taskID, pending, account); err != nil {
				return err
			}
			command := engine.ModelRequest{TaskID: taskID, Seq: seq, Binding: binding, CommandID: home.Token(16)}
			if agent := pending.Agent; agent != nil {
				if slices.ContainsFunc(agent.Tools, workspace.IsTool) {
					command.Workspace = account.Workspaces[pending.Model].ID
				}
				command.MaxTurns = agent.MaxTurns
			}
			if err := printCommandID(command.CommandID); err != nil {
				return err
			}
			return c.post(path+"/model", command)
		}
	}
	return errors.New("model account, binding or model is no longer available; run tuktuk models to refresh")
}

func confirmModel(input io.Reader, output io.Writer, runID, taskID string, pending *engine.ModelPreview, account model.Account) error {
	var provider, billing string
	switch account.Mode {
	case "local":
		provider, billing = "Local inference", "Local endpoint (no OpenAI billing)"
	case "api":
		provider, billing = "OpenAI API key", "Separate OpenAI API billing"
	case "anthropic":
		provider, billing = "Anthropic-compatible Messages API", "Provider pricing applies"
	case "custom", "custom-responses":
		provider, billing = "Custom API key", "Provider pricing applies"
	case "chatgpt":
		provider, billing = "OpenAI (Sign in with ChatGPT)", "ChatGPT plan usage"
	default:
		return errors.New("unknown model account mode")
	}
	name := strconv.Quote(pending.Model)
	if label := account.Labels[pending.Model]; label != "" && label != pending.Model {
		name += " (" + strconv.Quote(label) + ")"
	}
	if _, err := fmt.Fprintf(output, "Run: %s\nTask: %s\nSequence: %d\nAccount: %q\nProvider: %s\nIdentity: %q\nDestination: %q\nModel: %s\nBilling: %s\nPrompt (quoted):\n%q\n",
		runID, taskID, pending.Seq, account.Account, provider, account.Identity, model.Endpoint(account.Mode, account.URL), name, billing, pending.Prompt); err != nil {
		return err
	}
	if _, err := fmt.Fprintln(output, "The prompt is shown before any policy redaction."); err != nil {
		return err
	}
	if pending.Warning != "" {
		if _, err := fmt.Fprintf(output, "Warning: %q\n", pending.Warning); err != nil {
			return err
		}
	}
	answer := "yes"
	question := "Authorize this one model request? Type yes:"
	if agent := pending.Agent; agent != nil {
		if slices.ContainsFunc(agent.Tools, workspace.IsTool) {
			g, ok := account.Workspaces[pending.Model]
			if !ok || account.Mode != "local" || !g.Allows(agent.Tools) || (agent.Workspace != "" && agent.Workspace != g.ID) {
				return errors.New("workspace tools are not granted for this local model")
			}
			if _, err := fmt.Fprintf(output, "Workspace: %q\nFiles: %q\nEach edit, write or check requires separate approval.\n", g.ID, g.Files); err != nil {
				return err
			}
			if slices.Contains(agent.Tools, "run_check") {
				if err := printCheck(output, g.Check); err != nil {
					return err
				}
			}
		}
		if agent.ReviewFinal {
			if _, err := fmt.Fprintln(output, "Final answers pause as drafts for review before the workflow continues."); err != nil {
				return err
			}
		}
		for _, item := range agent.History {
			if item.Feedback != "" {
				if _, err := fmt.Fprintln(output, "This request sends the returned draft or unapplied proposal and review feedback in the history to this provider."); err != nil {
					return err
				}
				break
			}
		}
		remaining := agent.MaxTurns - agent.Turn + 1
		answer = "yes " + strconv.Itoa(remaining)
		disclosure := "Tool inputs and results return to this provider."
		if slices.Contains(agent.Tools, "find_path") {
			disclosure = "Local Find requires separate approval. Only its status returns to this provider, not matching paths or search scope."
			if len(agent.Tools) > 1 {
				disclosure += " Other tool inputs and results return to this provider."
			}
		}
		question = fmt.Sprintf("Agent turn %d of %d. Tools: %q. %s\nAuthorize up to %d model requests? Type %s:",
			agent.Turn, agent.MaxTurns, agent.Tools, disclosure, remaining, answer)
	}
	if _, err := fmt.Fprintln(output, question); err != nil {
		return err
	}
	line, err := bufio.NewReaderSize(input, 16).ReadSlice('\n')
	if err != nil || (string(line) != answer+"\n" && string(line) != answer+"\r\n") {
		return errors.New("model request not authorized")
	}
	return nil
}
