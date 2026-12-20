package builtin

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"tuktuk/internal/home"
)

var plannerPlugin = Plugin{
	ID:          "omt-planner",
	Title:       "Planner",
	Permission:  "omt-planner:local-plans",
	Description: "Create, edit, reorder and track private plans without reading workspace files or calling a model.",
	Open:        openOMTPlanner,
}

const (
	omtPlanFile    = "omt-plans.json"
	omtPlanInitial = "empty"
	omtPlanLimit   = 32
	omtStepLimit   = 24
	omtTitleBytes  = 120
	omtGoalBytes   = 1200
	omtStepBytes   = 240
	omtStoreBytes  = 64 << 10
)

var (
	omtPlanID      = regexp.MustCompile(`^[a-f0-9]{32}$`)
	omtPlanStale   = errors.New("plan changed or was deleted; reopen the planner and review the current revision")
	omtPlanStorage = errors.New("cannot access private plans; check that omt-plans.json is intact and private")

	// The service owns the home lock. Both modules share this transaction lock
	// so a concurrent edit cannot replace the revision being pinned for review.
	omtPlanMu sync.Mutex
)

type omtPlanStore struct {
	Version  int       `json:"version"`
	Revision string    `json:"revision"`
	Plans    []omtPlan `json:"plans"`
}

type omtPlan struct {
	ID       string    `json:"id"`
	Revision string    `json:"revision"`
	Title    string    `json:"title"`
	Goal     string    `json:"goal"`
	Steps    []omtStep `json:"steps"`
}

type omtStep struct {
	Text   string `json:"text"`
	Status string `json:"status"`
}

var omtStepStatuses = [...]string{"todo", "doing", "blocked", "done"}

func openOMTPlanner(ctx context.Context, host Host, req Request) (Page, error) {
	var fields, maxInput int
	switch req.Op {
	case "open":
	case "create":
		fields, maxInput = 1, omtTitleBytes
	case "view":
		fields = 1
	case "rename":
		fields, maxInput = 2, omtTitleBytes
	case "set-goal":
		fields, maxInput = 2, omtGoalBytes
	case "add-step":
		fields, maxInput = 2, omtStepBytes
	case "delete-plan":
		fields = 2
	case "edit-step":
		fields, maxInput = 3, omtStepBytes
	case "view-step", "delete-step", "move-up", "move-down", "todo", "doing", "blocked", "done":
		fields = 3
	default:
		return Page{}, ErrInvalid
	}

	if len(req.Key) > 72 || maxInput == 0 && req.Input != "" {
		return Page{}, ErrInvalid
	}
	if len(req.Input) > maxInput {
		return Page{}, fmt.Errorf("input must be at most %d bytes", maxInput)
	}
	input := strings.TrimSpace(strings.ReplaceAll(req.Input, "\r\n", "\n"))
	if maxInput > 0 && !omtPlanTextValid(input, maxInput, req.Op == "set-goal", req.Op == "set-goal") {
		return Page{}, errors.New("enter valid UTF-8 text without control characters; titles and steps must be nonblank single lines")
	}
	var key []string
	if fields == 0 {
		if req.Key != "" {
			return Page{}, ErrInvalid
		}
	} else {
		key = strings.Split(req.Key, ":")
		if len(key) != fields || !omtPlanID.MatchString(key[0]) && !(req.Op == "create" && key[0] == omtPlanInitial) ||
			fields > 1 && !omtPlanID.MatchString(key[1]) {
			return Page{}, ErrInvalid
		}
	}

	omtPlanMu.Lock()
	defer omtPlanMu.Unlock()
	if err := ctx.Err(); err != nil {
		return Page{}, err
	}
	store, err := loadOMTPlans(host.Root)
	if err != nil {
		return Page{}, err
	}
	if req.Op == "open" {
		return omtPlanListPage(store), nil
	}
	if req.Op == "create" {
		if key[0] != store.Revision {
			return Page{}, omtPlanStale
		}
		if len(store.Plans) >= omtPlanLimit {
			return Page{}, errors.New("planner is full; delete a plan before creating another")
		}
		item := omtPlan{ID: home.Token(16), Revision: home.Token(16), Title: input}
		store.Plans = append(store.Plans, item)
		if err := saveOMTPlans(ctx, host.Root, &store); err != nil {
			return Page{}, err
		}
		return omtPlanPage(item), nil
	}

	i := store.index(key[0])
	if i < 0 || fields > 1 && store.Plans[i].Revision != key[1] {
		return Page{}, omtPlanStale
	}
	item := &store.Plans[i]
	if req.Op == "view" {
		return omtPlanPage(*item), nil
	}

	if fields == 3 {
		n, err := strconv.Atoi(key[2])
		if err != nil || n < 1 || n > len(item.Steps) || strconv.Itoa(n) != key[2] {
			return Page{}, ErrInvalid
		}
		j := n - 1
		switch req.Op {
		case "view-step":
			return omtStepPage(*item, j), nil
		case "edit-step":
			item.Steps[j].Text = input
		case "delete-step":
			item.Steps = slices.Delete(item.Steps, j, j+1)
		case "move-up", "move-down":
			k := j + 1
			if req.Op == "move-up" {
				k = j - 1
			}
			if k < 0 || k >= len(item.Steps) {
				return Page{}, ErrInvalid
			}
			item.Steps[j], item.Steps[k] = item.Steps[k], item.Steps[j]
		default:
			item.Steps[j].Status = req.Op
		}
	} else {
		switch req.Op {
		case "rename":
			item.Title = input
		case "set-goal":
			item.Goal = input
		case "add-step":
			if len(item.Steps) >= omtStepLimit {
				return Page{}, errors.New("plan has 24 steps; delete one before adding another")
			}
			item.Steps = append(item.Steps, omtStep{Text: input, Status: "todo"})
		case "delete-plan":
			store.Plans = slices.Delete(store.Plans, i, i+1)
			if err := saveOMTPlans(ctx, host.Root, &store); err != nil {
				return Page{}, err
			}
			return omtPlanListPage(store), nil
		}
	}
	item.Revision = home.Token(16)
	if err := saveOMTPlans(ctx, host.Root, &store); err != nil {
		return Page{}, err
	}
	return omtPlanPage(*item), nil
}

func omtPlanTextValid(text string, limit int, empty, multiline bool) bool {
	if len(text) > limit || !utf8.ValidString(text) || strings.TrimSpace(text) != text || !empty && text == "" {
		return false
	}
	for _, r := range text {
		if (unicode.IsControl(r) || r == '\u2028' || r == '\u2029') && !(multiline && (r == '\n' || r == '\t')) {
			return false
		}
	}
	return true
}

func (s omtPlanStore) index(id string) int {
	return slices.IndexFunc(s.Plans, func(p omtPlan) bool { return p.ID == id })
}

func loadOMTPlans(root *os.Root) (omtPlanStore, error) {
	data, err := home.ReadPrivateConfig(root, omtPlanFile)
	if errors.Is(err, fs.ErrNotExist) {
		return omtPlanStore{Version: 1, Revision: omtPlanInitial}, nil
	}
	var store omtPlanStore
	if err != nil || json.Unmarshal(data, &store, json.RejectUnknownMembers(true)) != nil ||
		store.Version != 1 || !omtPlanID.MatchString(store.Revision) || len(store.Plans) > omtPlanLimit {
		return omtPlanStore{}, omtPlanStorage
	}
	seen := make(map[string]bool, len(store.Plans))
	for _, p := range store.Plans {
		if !omtPlanID.MatchString(p.ID) || seen[p.ID] || !omtPlanID.MatchString(p.Revision) ||
			!omtPlanTextValid(p.Title, omtTitleBytes, false, false) || !omtPlanTextValid(p.Goal, omtGoalBytes, true, true) || len(p.Steps) > omtStepLimit {
			return omtPlanStore{}, omtPlanStorage
		}
		seen[p.ID] = true
		for _, step := range p.Steps {
			if !slices.Contains(omtStepStatuses[:], step.Status) || !omtPlanTextValid(step.Text, omtStepBytes, false, false) {
				return omtPlanStore{}, omtPlanStorage
			}
		}
	}
	return store, nil
}

func saveOMTPlans(ctx context.Context, root *os.Root, store *omtPlanStore) error {
	store.Revision = home.Token(16)
	data, err := json.Marshal(store)
	if err != nil {
		return omtPlanStorage
	}
	if len(data) > omtStoreBytes {
		return errors.New("private plan storage is full; shorten or delete a plan before saving")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := home.Atomic(root, omtPlanFile, data); err != nil {
		return omtPlanStorage
	}
	return nil
}

func omtPlanProgress(p omtPlan) string {
	var done int
	for _, step := range p.Steps {
		if step.Status == "done" {
			done++
		}
	}
	return fmt.Sprintf("%d/%d steps done", done, len(p.Steps))
}

func omtPlanSummary(p omtPlan) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s\nRevision: %s\nProgress: %s\n", p.Title, p.Revision, omtPlanProgress(p))
	if p.Goal != "" {
		fmt.Fprintf(&b, "\nGoal\n%s\n", p.Goal)
	}
	fmt.Fprintln(&b, "\nSteps")
	if len(p.Steps) == 0 {
		fmt.Fprintln(&b, "No steps yet.")
	}
	for i, step := range p.Steps {
		fmt.Fprintf(&b, "%d. [%s] %s\n", i+1, step.Status, step.Text)
	}
	return b.String()
}

func omtPlanListPage(s omtPlanStore) Page {
	p := Page{Text: "Planner\n\nCreate a plan, set its goal, then add, reorder and mark steps. Both clients see saved progress. No setup file is needed; plans are stored privately in omt-plans.json. Planning does not read project files, execute commands or send model requests. Enable Advisor separately to prepare an independent model review.\n"}
	if len(s.Plans) < omtPlanLimit {
		p.Actions = append(p.Actions, Action{Label: "New plan", Op: "create", Key: s.Revision, Prompt: "Plan title (up to 120 bytes)", Confirm: "Create this private plan?"})
	}
	if len(s.Plans) == 0 {
		p.Text += "\nNo plans yet."
	}
	for i := len(s.Plans) - 1; i >= 0; i-- {
		item := s.Plans[i]
		p.Actions = append(p.Actions, Action{Label: item.Title + " — " + omtPlanProgress(item), Op: "view", Key: item.ID})
	}
	return p
}

func omtPlanPage(p omtPlan) Page {
	key := p.ID + ":" + p.Revision
	view := Page{
		Text: "Planner / " + omtPlanSummary(p),
		Actions: []Action{
			{Label: "Plans", Op: "open"},
			{Label: "Rename plan", Op: "rename", Key: key, Prompt: "New title (up to 120 bytes)", Confirm: "Replace the title?"},
			{Label: "Set goal", Op: "set-goal", Key: key, Prompt: "Replacement goal (up to 1200 bytes; blank clears it)", Confirm: "Replace the goal?"},
		},
	}
	if len(p.Steps) < omtStepLimit {
		view.Actions = append(view.Actions, Action{Label: "Add step", Op: "add-step", Key: key, Prompt: "New step (one line, up to 240 bytes)", Confirm: "Add this step?"})
	}
	for i, step := range p.Steps {
		n := strconv.Itoa(i + 1)
		view.Actions = append(view.Actions, Action{Label: n + ". [" + step.Status + "] " + step.Text, Op: "view-step", Key: key + ":" + n})
	}
	view.Actions = append(view.Actions, Action{Label: "Delete plan", Op: "delete-plan", Key: key, Confirm: "Delete this plan and all its steps? Existing review runs are not deleted."})
	return view
}

func omtStepPage(p omtPlan, i int) Page {
	n := strconv.Itoa(i + 1)
	key := p.ID + ":" + p.Revision + ":" + n
	step := p.Steps[i]
	view := Page{
		Text: fmt.Sprintf("Planner / %s / Step %s\n\n[%s] %s", p.Title, n, step.Status, step.Text),
		Actions: []Action{
			{Label: "Back to plan", Op: "view", Key: p.ID},
			{Label: "Edit step", Op: "edit-step", Key: key, Prompt: "Replacement step (one line, up to 240 bytes)", Confirm: "Replace this step's text?"},
		},
	}
	for _, status := range omtStepStatuses {
		if status != step.Status {
			view.Actions = append(view.Actions, Action{Label: "Mark " + status, Op: status, Key: key, Confirm: "Change this step's status to " + status + "?"})
		}
	}
	if i > 0 {
		view.Actions = append(view.Actions, Action{Label: "Move up", Op: "move-up", Key: key, Confirm: "Move this step before the previous step?"})
	}
	if i < len(p.Steps)-1 {
		view.Actions = append(view.Actions, Action{Label: "Move down", Op: "move-down", Key: key, Confirm: "Move this step after the next step?"})
	}
	view.Actions = append(view.Actions, Action{Label: "Delete step", Op: "delete-step", Key: key, Confirm: "Delete this step?"})
	return view
}
