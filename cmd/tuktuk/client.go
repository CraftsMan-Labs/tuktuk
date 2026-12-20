package main

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"time"

	"tuktuk/internal/agent"
	"tuktuk/internal/engine"
	"tuktuk/internal/extensions"
	"tuktuk/internal/home"
	"tuktuk/internal/model"
	"tuktuk/internal/plan"
	"tuktuk/internal/tui"
)

const usage = `usage: tuktuk serve | tui | web | run <plan-id> <input.json> | decide <run-id> <approval-seq> approve|reject | version
       tuktuk signal <run-id> <signal> <key> <value-json-file> [task-id]
       tuktuk deliver <source> <event.json>
       tuktuk inspect-review <run-id> <task-id>
       tuktuk review <run-id> <task-id> <approval-seq> approve|reject|edit [body.json]
       tuktuk resolve <run-id> <task-id> <intent-seq> <applied|notApplied>
       tuktuk cancel <run-id> [task-id]
       tuktuk models [login|logout <account>]
       tuktuk models add [--responses|--anthropic] <account> <base-url> <model-id>...  (API key on stdin, server stopped)
       tuktuk model <run-id> <task-id> <seq> <binding>
       tuktuk workspace <run-id> <task-id> <seq> approve|reject
       tuktuk agent-review <run-id> <task-id> <seq> accept|reject|revise [feedback-file]
       tuktuk export plugin <id> <file.tuk> | import <file.tuk>
       tuktuk plugin install|update|remove <oh-my-tuktuk[/minimal|developer|agents|research|full]|omt-<name>>
       tuktuk plugin list | plugin enable <id|card/<id>|omt-<name>>
       tuktuk plugin disable <omt-<name>|usage|git|files|agents|memory|mcp>
       tuktuk plugin grant-transform|revoke-transform <id>
       tuktuk storage verify | compact <days> | export <run-id> <file> | restore <file> <sha256>`

const (
	apiTimeout = 15 * time.Second
	// A 64-step workflow can run 63 serial effects at up to 3 seconds each.
	runAdvanceTimeout = apiTimeout + 63*3*time.Second
)

type client struct{ url, secret string }

func serverURL(root *os.Root) (string, error) {
	addr, err := home.Read(root, "address", 64)
	if err != nil {
		return "", errors.New("server unavailable; start tuktuk serve")
	}
	endpoint, err := netip.ParseAddrPort(string(addr))
	if err != nil || endpoint.Addr().String() != "127.0.0.1" || endpoint.Port() == 0 {
		return "", errors.New("invalid server address")
	}
	return "http://" + endpoint.String(), nil
}

func clientCommand(root *os.Root, args []string) error {
	if len(args) == 0 {
		return errors.New(usage)
	}
	if args[0] == "deliver" {
		if len(args) != 3 || !plan.ValidID(args[1]) {
			return errors.New(usage)
		}
		return deliver(root, args[1], args[2])
	}
	url, err := serverURL(root)
	if err != nil {
		return err
	}
	secret, err := home.Read(root, "secret", 64)
	if err != nil || len(secret) != 64 {
		return errors.New("invalid server secret")
	}
	c := client{url, string(secret)}
	switch {
	case args[0] == "tui" && len(args) == 1:
		return tui.Run(c.url, c.secret, sendLocal)
	case args[0] == "models":
		return c.models(args[1:])
	case args[0] == "model" && len(args) == 5:
		return c.model(args[1:], os.Stdin, os.Stderr)
	case args[0] == "workspace" && len(args) == 5:
		return c.workspace(args[1:], os.Stdin, os.Stderr)
	case args[0] == "agent-review":
		return c.agentReview(args[1:], os.Stdin, os.Stderr)
	case args[0] == "plugin":
		return c.plugin(args[1:])
	case len(args) == 4 && args[0] == "export" && args[1] == "plugin" && plan.ValidID(args[2]) && strings.HasSuffix(args[3], ".tuk"):
		data, err := c.call("GET", "plugins/"+args[2]+"/export", nil)
		if err != nil {
			return err
		}
		file, err := os.OpenFile(args[3], os.O_EXCL|os.O_CREATE|os.O_WRONLY, 0600)
		if err != nil {
			return err
		}
		_, err = file.Write(data)
		if closeErr := file.Close(); err == nil {
			err = closeErr
		}
		if err != nil {
			os.Remove(args[3])
		}
		return err
	case len(args) == 2 && args[0] == "import" && strings.HasSuffix(args[1], ".tuk"):
		data, err := readFile(args[1], extensions.MaxArchive)
		if err != nil {
			return err
		}
		response, err := c.call("POST", "plugins/import", data)
		if err != nil {
			return err
		}
		_, err = fmt.Println(string(response))
		return err
	case args[0] == "web" && len(args) == 1:
		fmt.Printf("%s\nLogin code: %s\n", c.url, c.secret)
		return nil
	case args[0] == "run" && len(args) == 3:
		data, err := readFile(args[2], plan.MaxInput)
		if err != nil {
			return err
		}
		if _, err := plan.ParseInput(data); err != nil {
			return err
		}
		command := engine.Start{PlanID: args[1], Input: data, CommandID: home.Token(16)}
		if err := printCommandID(command.CommandID); err != nil {
			return err
		}
		return c.post("runs", command)
	case args[0] == "decide" && len(args) == 4:
		seq, err := strconv.Atoi(args[2])
		if err != nil || seq < 1 || !plan.ValidID(args[1]) || (args[3] != "approve" && args[3] != "reject") {
			return errors.New(usage)
		}
		path := "runs/" + args[1]
		data, err := c.call("GET", path, nil)
		if err != nil {
			return err
		}
		var v engine.View
		if err := json.Unmarshal(data, &v); err != nil {
			return err
		}
		for _, task := range v.Tasks {
			if a := task.Approval; a != nil && a.ApprovalSeq == seq {
				d := engine.Decision{RunID: v.ID, StepID: a.StepID, ApprovalSeq: seq, Decision: args[3], CommandID: home.Token(16)}
				return c.post(path+"/decision", d)
			}
		}
		return errors.New("not the active approval request")
	case args[0] == "review" && (len(args) == 5 || len(args) == 6):
		return c.review(args[1:])
	case args[0] == "inspect-review" && len(args) == 3 && plan.ValidID(args[1]) && plan.ValidID(args[2]):
		r, err := c.activeReview(args[1], args[2])
		if err != nil {
			return err
		}
		_, err = fmt.Printf("Run: %s\nTask: %s\nStep: %s\nApproval sequence: %d\n"+
			"Action: %s\nTarget: %s (%s, ttl=%ds)\nPolicy: %s\nPolicy digest: %s\nDigest: %s\nAllow edit: %t\nBody:\n%s\n",
			args[1], args[2], r.StepID, r.ApprovalSeq, r.Action, r.Target.URL, r.Target.Strategy, r.Target.TTLSeconds, r.PolicyVersion, r.PolicyDigest, r.Digest, r.AllowEdit, r.Body)
		return err
	case args[0] == "resolve" && len(args) == 5:
		id, taskID, resolution := args[1], args[2], args[4]
		seq, err := strconv.Atoi(args[3])
		if err != nil || seq < 1 || !plan.ValidID(id) || !plan.ValidID(taskID) || (resolution != "applied" && resolution != "notApplied") {
			return errors.New(usage)
		}
		return c.post("runs/"+id+"/resolve", engine.ResolveRequest{TaskID: taskID, IntentSeq: seq, Resolution: resolution, CommandID: home.Token(16)})
	case args[0] == "cancel" && (len(args) == 2 || len(args) == 3):
		id, taskID := args[1], args[1]
		if len(args) == 3 {
			taskID = args[2]
		}
		if !plan.ValidID(id) || !plan.ValidID(taskID) {
			return errors.New(usage)
		}
		return c.post("runs/"+id+"/cancel", engine.CancelRequest{TaskID: taskID, CommandID: home.Token(16)})
	case args[0] == "signal" && (len(args) == 5 || len(args) == 6):
		id, signal, key, taskID := args[1], args[2], args[3], args[1]
		if len(args) == 6 {
			taskID = args[5]
		}
		if !plan.ValidID(id) || !plan.ValidID(signal) || !plan.ValidID(key) || !plan.ValidID(taskID) {
			return errors.New(usage)
		}
		data, err := readFile(args[4], plan.MaxInput)
		if err != nil {
			return err
		}
		value := jsontext.Value(data)
		if value.Kind() != '{' || !value.IsValid() {
			return errors.New("signal value must be a JSON object")
		}
		command := engine.SignalRequest{TaskID: taskID, Signal: signal, Key: key, Version: 1, Value: value, CommandID: home.Token(16)}
		if err := printCommandID(command.CommandID); err != nil {
			return err
		}
		return c.post("runs/"+id+"/signals", command)
	}
	return errors.New(usage)
}

func (c client) activeReview(runID, taskID string) (*engine.Review, error) {
	data, err := c.call("GET", "runs/"+runID, nil)
	if err != nil {
		return nil, err
	}
	var v struct {
		Tasks []engine.Task `json:"tasks"`
	}
	if err := json.Unmarshal(data, &v); err != nil {
		return nil, err
	}
	for _, task := range v.Tasks {
		if task.ID == taskID && task.State == "waiting" && task.Phase == "review" && task.Review != nil {
			return task.Review, nil
		}
	}
	return nil, errors.New("no active review for this task")
}

func (c client) review(args []string) error {
	runID, taskID, decision := args[0], args[1], args[3]
	seq, err := strconv.Atoi(args[2])
	edit := decision == "edit"
	if err != nil || seq < 1 || !plan.ValidID(runID) || !plan.ValidID(taskID) ||
		(!edit && decision != "approve" && decision != "reject") || edit != (len(args) == 5) {
		return errors.New(usage)
	}
	var body jsontext.Value
	if edit {
		body, err = readFile(args[4], plan.MaxInput)
		if err != nil {
			return err
		}
		if body.Kind() != '{' || !body.IsValid() {
			return errors.New("review body must be a JSON object")
		}
	}
	r, err := c.activeReview(runID, taskID)
	if err != nil {
		return err
	}
	if r.ApprovalSeq != seq {
		return errors.New("not the active review sequence")
	}
	command := engine.ReviewRequest{
		TaskID: taskID, StepID: r.StepID, ApprovalSeq: seq, Digest: r.Digest, PolicyDigest: r.PolicyDigest,
		Decision: decision, CommandID: home.Token(16), Body: body,
	}
	if err := printCommandID(command.CommandID); err != nil {
		return err
	}
	return c.post("runs/"+runID+"/review", command)
}

func printCommandID(id string) error {
	_, err := fmt.Fprintf(os.Stderr, "Command ID: %s\n", id)
	return err
}

func readFile(path string, limit int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("file exceeds %d bytes", limit)
	}
	return data, err
}

func (c client) post(path string, v any) error {
	body, err := json.Marshal(v)
	if err != nil {
		return err
	}
	data, err := c.call("POST", path, body)
	if err != nil {
		return err
	}
	_, err = fmt.Println(string(data))
	return err
}

func (c client) call(method, path string, body []byte) ([]byte, error) {
	req, err := http.NewRequest(method, c.url+"/api/"+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.secret)
	if path == "plugins/import" {
		req.Header.Set("Content-Type", "application/zip")
	} else {
		req.Header.Set("Content-Type", "application/json")
	}
	timeout := apiTimeout
	if method == http.MethodPost && (path == "runs" || strings.HasPrefix(path, "runs/")) {
		timeout = runAdvanceTimeout
		if strings.HasSuffix(path, "/model") || strings.HasSuffix(path, "/workspace") {
			timeout += agent.MaxTurns * time.Minute // Includes catalog preflight on every turn.
		}
	}
	resp, err := sendLocal(req, timeout)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if path == "models/logout" && resp.StatusCode == http.StatusBadGateway {
		return nil, model.ErrRevocation
	}
	if resp.StatusCode/100 != 2 {
		return nil, errors.New(resp.Status)
	}
	return io.ReadAll(resp.Body)
}

func sendLocal(req *http.Request, timeout time.Duration) (*http.Response, error) {
	c := http.Client{
		Timeout:       timeout,
		Transport:     &http.Transport{DisableKeepAlives: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return c.Do(req)
}
