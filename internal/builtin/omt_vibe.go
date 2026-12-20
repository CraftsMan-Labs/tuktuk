package builtin

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"tuktuk/internal/engine"
	"tuktuk/internal/home"
	"tuktuk/internal/plan"
	"tuktuk/internal/policy"
)

const (
	vibePrefix = "omt-vibe-"
	vibeConfig = "omt-vibe.json"
	vibeSetup  = `Vibe · persistent worker delegation

Create a private (0600 or 0400) omt-vibe.json in TukTuk home. Example:
{"batches":[[{"id":"design","account":"local","model":"demo","task":"Propose an approach."},{"id":"verify","account":"local","model":"demo","task":"Identify verification cases."}]],"attempts":4,"outputTokens":16384,"seconds":180}

Review a goal and start explicitly. Configure 1–3 batches of 2–4 workers. Workers are opened together in each batch; the next batch waits for all workers in the previous one to finish, fail, or stop. Each worker receives the goal and its own task, not sibling results. Workers have no checkout, shell or workspace tools. Review destinations and authorize model work separately. Unapproved workers are parked at the model gate. Drafts can be accepted, rejected, or steered within the shared budget. Stopping a task is final. The engine retains goals, feedback, outcomes and history in plaintext.`
)

var vibePlugin = Plugin{
	ID:          "omt-vibe",
	Title:       "Vibe workers",
	Permission:  "workers:delegate-and-control",
	Description: "Start bounded worker batches, inspect their progress, and authorize or stop individual workers.",
	Open:        openVibe,
}

type vibeWorker struct {
	ID      string `json:"id"`
	Account string `json:"account"`
	Model   string `json:"model"`
	Task    string `json:"task"`
}

type vibeSettings struct {
	Batches      [][]vibeWorker `json:"batches"`
	Attempts     int            `json:"attempts"`
	OutputTokens int            `json:"outputTokens"`
	Seconds      int            `json:"seconds"`
}

type omtWorkflow struct {
	Version             int              `json:"version"`
	ID                  string           `json:"id"`
	Start               string           `json:"start"`
	MaxModelAttempts    int              `json:"maxModelAttempts,omitzero"`
	MaxOutputTokens     int              `json:"maxOutputTokens,omitzero"`
	MaxExecutionSeconds int              `json:"maxExecutionSeconds"`
	Steps               []map[string]any `json:"steps"`
}

func (w *omtWorkflow) step(id, kind string, fields map[string]any) {
	if fields == nil {
		fields = make(map[string]any, 2)
	}
	fields["id"], fields["type"] = id, kind
	w.Steps = append(w.Steps, fields)
}

func readVibeSettings(host Host) (vibeSettings, string, error) {
	var c vibeSettings
	raw, err := home.ReadPrivateConfig(host.Root, vibeConfig)
	if err != nil {
		return c, "", err
	}
	if json.Unmarshal(raw, &c, json.RejectUnknownMembers(true)) != nil || len(c.Batches) < 1 || len(c.Batches) > 3 ||
		c.OutputTokens < 1 || c.OutputTokens > 98304 || c.Seconds < 30 || c.Seconds > 3600 {
		return c, "", errors.New("invalid omt-vibe.json: use 1–3 batches, 1–98304 output tokens and 30–3600 seconds")
	}
	ids := make(map[string]bool)
	for _, batch := range c.Batches {
		if len(batch) < 2 || len(batch) > 4 {
			return c, "", errors.New("each worker batch must contain 2–4 workers")
		}
		for _, worker := range batch {
			if len(worker.ID) > 24 || !plan.ValidID(worker.ID) || ids[worker.ID] || !plan.ValidID(worker.Account) ||
				!plan.ValidModelName(worker.Model) || !vibeText(worker.Task, 1024) {
				return c, "", errors.New("invalid worker ID, account, model or task in omt-vibe.json")
			}
			ids[worker.ID] = true
		}
	}
	if c.Attempts < len(ids) || c.Attempts > len(ids)*2 {
		return c, "", fmt.Errorf("attempt budget must be between %d and %d for these workers", len(ids), len(ids)*2)
	}
	// The current engine reserves up to 4096 output tokens per attempt.
	if c.OutputTokens <= (len(ids)-1)*4096 {
		return c, "", errors.New("the output token budget must permit at least one model attempt per worker")
	}
	return c, omtDigest(raw), nil
}

func vibeText(text string, limit int) bool {
	return len(text) <= limit && utf8.ValidString(text) && agentPlainText(text) == text && strings.TrimSpace(text) != ""
}

var vibeTools = []string{"calculate", "text_stats"}

func (c vibeSettings) workflow(id, goal string) omtWorkflow {
	w := omtWorkflow{Version: 1, ID: id, Start: "batch-1", MaxModelAttempts: c.Attempts, MaxOutputTokens: c.OutputTokens, MaxExecutionSeconds: c.Seconds}
	for i, batch := range c.Batches {
		name, next := fmt.Sprintf("batch-%d", i+1), "finish"
		if i+1 < len(c.Batches) {
			next = fmt.Sprintf("batch-%d", i+2)
		}
		children := make([]string, 0, len(batch))
		for _, worker := range batch {
			step, end := "worker-"+worker.ID, "done-"+worker.ID
			children = append(children, step)
			w.step(step, "agent", map[string]any{
				"account": worker.Account, "model": worker.Model,
				"prompt": "Shared goal:\n" + goal + "\n\nYour task (" + worker.ID + "):\n" + worker.Task,
				"tools": vibeTools, "maxTurns": 2, "reviewFinal": true, "next": end,
			})
			w.step(end, "end", nil)
		}
		w.step(name, "parallel", map[string]any{"children": children, "join": "allSettled", "next": next})
	}
	w.step("finish", "end", nil)
	return w
}

func openVibe(ctx context.Context, host Host, req Request) (Page, error) {
	if err := ctx.Err(); err != nil {
		return Page{}, err
	}
	if host.Engine == nil || host.Root == nil {
		return Page{}, errors.New("vibe requires a running TukTuk engine")
	}
	switch req.Op {
	case "open", "history":
		if req.Input != "" || (req.Op == "open" && req.Key != "") {
			return Page{}, ErrInvalid
		}
		p, err := omtHistory(host.Engine, vibePrefix, req.Key)
		if err != nil || req.Op == "history" {
			return p, err
		}
		p.Text = vibeSetup + "\n\n" + p.Text
		p.Actions = append([]Action{{Label: "Review a new delegation", Op: "review-launch", Prompt: "Shared goal (up to 768 bytes)"}}, p.Actions...)
		return p, nil
	case "review-launch":
		if req.Key != "" || !vibeText(req.Input, 768) {
			return Page{}, ErrInvalid
		}
		c, revision, err := readVibeSettings(host)
		if errors.Is(err, fs.ErrNotExist) {
			return Page{Text: vibeSetup}, nil
		}
		if err != nil {
			return Page{}, err
		}
		var text strings.Builder
		fmt.Fprintf(&text, "Review worker delegation\nGoal: %s\n\nShared limits: %d model attempts, %d reserved output tokens, %ds from start. Each worker can use at most two turns. Starting creates a journal and parks workers without contacting model providers.\n", req.Input, c.Attempts, c.OutputTokens, c.Seconds)
		for i, batch := range c.Batches {
			fmt.Fprintf(&text, "\nBatch %d\n", i+1)
			for _, worker := range batch {
				fmt.Fprintf(&text, "  %s · %s / %s\n    %s\n", worker.ID, worker.Account, worker.Model, worker.Task)
			}
		}
		key := home.Token(16) + "/" + revision + "/" + base64.RawURLEncoding.EncodeToString([]byte(req.Input))
		return Page{Text: text.String(), Actions: []Action{{Label: "Start delegation", Op: "launch", Key: key, Confirm: "Create this worker run with the reviewed tasks and budget?"}, {Label: "Vibe home", Op: "open"}}}, nil
	case "launch":
		return launchVibe(ctx, host, req)
	case "run", "journal", "worker", "cancel", "destination", "authorize", "accept", "reject", "revise":
		return openVibeRun(ctx, host, req)
	default:
		return Page{}, ErrInvalid
	}
}

func launchVibe(ctx context.Context, host Host, req Request) (Page, error) {
	parts := strings.SplitN(req.Key, "/", 3)
	if req.Input != "" || len(parts) != 3 || !omtHex(parts[0], 32) || !omtHex(parts[1], 64) || len(parts[2]) > 1024 {
		return Page{}, ErrInvalid
	}
	goal, err := base64.RawURLEncoding.Strict().DecodeString(parts[2])
	if err != nil || !vibeText(string(goal), 768) {
		return Page{}, ErrInvalid
	}
	return omtLaunch(ctx, host, vibePrefix+parts[0], omtDigest([]byte(req.Key)), func(context.Context) (omtWorkflow, map[string]any, error) {
		c, revision, err := readVibeSettings(host)
		if err != nil {
			return omtWorkflow{}, nil, err
		}
		if revision != parts[1] {
			return omtWorkflow{}, nil, errors.New("worker configuration changed; review the delegation again")
		}
		return c.workflow(vibePrefix+parts[0], string(goal)), map[string]any{}, nil
	}, showVibeRun)
}

func openVibeRun(ctx context.Context, host Host, req Request) (Page, error) {
	parts := strings.SplitN(req.Key, "/", 5)
	if req.Op != "revise" && req.Input != "" {
		return Page{}, ErrInvalid
	}
	v, err := omtRun(host.Engine, parts[0], vibePrefix)
	if err != nil {
		return Page{}, err
	}
	switch req.Op {
	case "run":
		if len(parts) == 1 {
			return showVibeRun(v)
		}
	case "journal":
		if len(parts) == 2 {
			return omtJournal(host.Engine, v, parts[1])
		}
	default:
		return vibeAgentAction(ctx, host, v, parts, req)
	}
	return Page{}, ErrInvalid
}

func showVibeRun(v engine.View) (Page, error) {
	var text strings.Builder
	fmt.Fprintf(&text, "Vibe delegation · %s\nRun: %s\nCommitted events: %d\n", v.Status, v.ID, v.LastSeq)
	if v.ModelAttemptsRemaining != nil && v.OutputTokensRemaining != nil {
		fmt.Fprintf(&text, "Remaining shared budget: %d model attempts, %d reserved output tokens\n", *v.ModelAttemptsRemaining, *v.OutputTokensRemaining)
	}
	if !v.ExecutionDeadline.IsZero() {
		fmt.Fprintf(&text, "Deadline: %s\n", v.ExecutionDeadline.UTC().Format(time.RFC3339))
	}
	actions := []Action{{Label: "Refresh progress", Op: "run", Key: v.ID}, {Label: "Run history", Op: "journal", Key: v.ID + "/0"}, {Label: "Vibe home", Op: "open"}}
	if v.Task.Phase != "done" && v.Task.Phase != "cleanup" {
		actions = append(actions, Action{Label: "Stop delegation", Op: "cancel", Key: v.ID + "/" + v.ID, Confirm: "Stop the director and all remaining workers?"})
	}
	for _, task := range v.Tasks {
		if task.ParentID == "" {
			fmt.Fprintf(&text, "\nDirector: %s · %s\n", task.StepID, task.Phase)
			continue
		}
		name := strings.TrimPrefix(task.ID, "c-worker-")
		fmt.Fprintf(&text, "  %s · %s / %s\n", name, task.State, agentPhase(task.Phase))
		actions = append(actions, Action{Label: "Inspect " + name, Op: "worker", Key: v.ID + "/" + task.ID})
	}
	return Page{Text: text.String(), Actions: actions}, nil
}

// The generated workflow is only a staging file; after Start, the engine's
// journal owns the exact plan and inputs. Serialize admission of reviewed
// launches so a duplicate research click cannot capture a different measurement.
var omtLaunchSlot = make(chan struct{}, 1)

func omtLaunch(ctx context.Context, host Host, id, revision string, prepare func(context.Context) (omtWorkflow, map[string]any, error), show func(engine.View) (Page, error)) (Page, error) {
	select {
	case omtLaunchSlot <- struct{}{}:
		defer func() { <-omtLaunchSlot }()
	case <-ctx.Done():
		return Page{}, ctx.Err()
	}
	for _, run := range host.Engine.List() {
		if run.PlanID == id {
			v, err := omtRun(host.Engine, run.ID, id[:len(id)-32])
			if err != nil {
				return Page{}, err
			}
			input, err := omtRunInput(v)
			if err != nil || input.Review != revision {
				return Page{}, engine.ErrConflict
			}
			return show(v)
		}
	}
	workflow, input, err := prepare(ctx)
	if err != nil {
		return Page{}, err
	}
	input["omtReview"] = revision
	raw, err := json.Marshal(input, json.Deterministic(true))
	if err != nil || len(raw) > plan.MaxInput {
		return Page{}, errors.New("experiment or delegation input exceeds the workflow limit")
	}
	data, err := json.Marshal(workflow, json.Deterministic(true))
	if err != nil {
		return Page{}, err
	}
	if _, err := plan.Parse(data); err != nil {
		return Page{}, err
	}
	if err := ctx.Err(); err != nil {
		return Page{}, err
	}
	path := "workflows/" + id + ".json"
	if err := home.Create(host.Root, path, data); err != nil {
		if !errors.Is(err, fs.ErrExist) {
			return Page{}, err
		}
		existing, err := home.Read(host.Root, path, plan.MaxPlan)
		if err != nil || !bytes.Equal(existing, data) {
			return Page{}, errors.New("workflow ID is occupied by a different plan")
		}
	}
	e := host.Engine.WithoutCommandHistory()
	v, err := e.Start(policy.Operator, engine.Start{PlanID: id, CommandID: id, Input: raw})
	if err != nil {
		return Page{}, err
	}
	if err := host.Root.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return Page{}, fmt.Errorf("run %s committed; could not remove its staging workflow: %w", v.ID, err)
	}
	v, _, err = e.Page(v.ID, 0, 1)
	if err != nil {
		return Page{}, err
	}
	return show(v)
}

func omtDigest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func omtHex(s string, n int) bool {
	return len(s) == n && strings.IndexFunc(s, func(r rune) bool { return (r < '0' || r > '9') && (r < 'a' || r > 'f') }) == -1
}

func omtWorkerPlanID(id, prefix string) bool {
	suffix, ok := strings.CutPrefix(id, prefix)
	return ok && omtHex(suffix, 32)
}

func omtRun(e *engine.Engine, id, prefix string) (engine.View, error) {
	if !omtHex(id, 32) {
		return engine.View{}, ErrInvalid
	}
	v, _, err := e.Page(id, 0, 1)
	if err != nil {
		return engine.View{}, err
	}
	if !omtWorkerPlanID(v.PlanID, prefix) || v.Connector != nil {
		return engine.View{}, engine.ErrMissing
	}
	if _, err := omtRunInput(v); err != nil {
		return engine.View{}, err
	}
	return v, nil
}

type omtRunRecord struct {
	Review string                    `json:"omtReview"`
	Trials *researchTrials           `json:"trials"`
	Fields map[string]jsontext.Value `json:"-"`
}

func omtRunInput(v engine.View) (omtRunRecord, error) {
	var creation struct {
		Actor     string         `json:"actor"`
		CommandID string         `json:"commandId"`
		Input     jsontext.Value `json:"input"`
	}
	var input omtRunRecord
	if len(v.Events) != 1 || v.Events[0].Type != "run.created" || json.Unmarshal(v.Events[0].Payload, &creation) != nil ||
		creation.Actor != policy.Operator || creation.CommandID != v.PlanID || json.Unmarshal(creation.Input, &input) != nil || !omtHex(input.Review, 64) {
		return omtRunRecord{}, engine.ErrMissing
	}
	if input.Trials != nil {
		if err := json.Unmarshal(creation.Input, &input.Fields); err != nil {
			return omtRunRecord{}, engine.ErrMissing
		}
	}
	return input, nil
}

func omtHistory(e *engine.Engine, prefix, cursor string) (Page, error) {
	if cursor != "" && !omtHex(cursor, 32) {
		return Page{}, ErrInvalid
	}
	var text strings.Builder
	text.WriteString("Recent runs\n")
	var actions []Action
	const maxRuns = 16
	started := cursor == ""
	for _, v := range e.List() {
		if !omtWorkerPlanID(v.PlanID, prefix) || v.Connector != nil {
			continue
		}
		if !started {
			started = cursor == v.ID
			continue
		}
		if len(actions) == maxRuns {
			actions = append(actions, Action{Label: "Older runs", Op: "history", Key: actions[len(actions)-1].Key})
			break
		}
		fmt.Fprintf(&text, "  %s · %s · %s\n", v.ID[:8], v.Status, v.Created.UTC().Format(time.RFC3339))
		actions = append(actions, Action{Label: "Open " + v.ID[:8], Op: "run", Key: v.ID})
	}
	if len(actions) == 0 {
		text.WriteString("  No runs on this page.\n")
	}
	if cursor != "" {
		actions = append(actions, Action{Label: "Back to newest runs", Op: "open"})
	}
	return Page{Text: text.String(), Actions: actions}, nil
}

func omtTask(v engine.View, id string) (engine.Task, bool) {
	i := slices.IndexFunc(v.Tasks, func(t engine.Task) bool { return t.ID == id })
	if i < 0 {
		return engine.Task{}, false
	}
	return v.Tasks[i], true
}
