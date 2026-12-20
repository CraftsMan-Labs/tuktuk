package builtin

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"time"

	"tuktuk/internal/engine"
	"tuktuk/internal/home"
	"tuktuk/internal/plan"
	"tuktuk/internal/policy"
)

const (
	researchPrefix = "omt-research-"
	researchConfig = "omt-research.json"
	researchSetup  = `Autoresearch · bounded experiments

Create a private (0600 or 0400) omt-research.json in TukTuk home. Example:
{"variants":[{"id":"trim","steps":["trim"]},{"id":"normalized","steps":["collapse-space","lower"]}],"cases":[{"input":"  HELLO   WORLD  ","expected":"hello world"},{"input":"already clean","expected":"already clean"}],"iterations":64}

For a custom benchmark, add "image" with a full local sha256: image ID and use variants like {"id":"candidate","steps":["fast"]}. Requires rootless Podman with delegated cgroup v2. In a fresh offline container per variant, /benchmark receives the steps as arguments and a JSON object on stdin with inputs (strings) and iterations (integer). Run the requested repetitions and print one JSON array of final result strings in input order. No checkout or host mounts. Each trial has a five-second limit. Wall time includes container startup. Never use credentials in fixtures or arguments.

Choose 2–4 variants, 2–4 cases, and 1–256 iterations. Without an image, use up to four steps from trim, lower, upper, and collapse-space (collapse whitespace). Each fixture string can be at most 384 bytes. Review and run explicitly. A workflow compares actual and expected values exactly, ranking by matches then runtime. The journal retains fixtures, results and timings in plaintext.`
)

var researchPlugin = Plugin{
	ID:          "omt-research",
	Title:       "Autoresearch",
	Permission:  "research:local-and-isolated-benchmarks",
	Description: "Compare reviewed variants on local fixtures or run a pinned benchmark image offline with rootless Podman. Keep scores and timings.",
	Open:        openResearch,
}

type researchVariant struct {
	ID    string   `json:"id"`
	Steps []string `json:"steps"`
}

type researchCase struct {
	Input    *string `json:"input"`
	Expected *string `json:"expected"`
}

type researchSettings struct {
	Image      string            `json:"image,omitempty"`
	Variants   []researchVariant `json:"variants"`
	Cases      []researchCase    `json:"cases"`
	Iterations int               `json:"iterations"`
}

type researchTrial struct {
	Variant   researchVariant `json:"variant"`
	ElapsedNS int64           `json:"elapsedNs"`
}

type researchTrials struct {
	Cases      []researchCase  `json:"cases"`
	Iterations int             `json:"iterations"`
	Variants   []researchTrial `json:"variants"`
}

func readResearch(host Host) (researchSettings, string, error) {
	var c researchSettings
	raw, err := home.ReadPrivateConfig(host.Root, researchConfig)
	if err != nil {
		return c, "", err
	}
	if json.Unmarshal(raw, &c, json.RejectUnknownMembers(true)) != nil || len(c.Variants) < 2 || len(c.Variants) > 4 ||
		len(c.Cases) < 2 || len(c.Cases) > 4 || c.Iterations < 1 || c.Iterations > 256 {
		return c, "", errors.New("invalid omt-research.json: expected 2–4 variants, 2–4 cases and 1–256 iterations")
	}
	if c.Image != "" {
		if !omtRuntimeImage.MatchString(c.Image) {
			return c, "", errors.New("use a full sha256: image ID for the benchmark")
		}
		if _, err := validateRuntimeImage(c.Image); err != nil {
			return c, "", err
		}
	}
	ids := make(map[string]bool, len(c.Variants))
	for _, variant := range c.Variants {
		if len(variant.ID) > 24 || !plan.ValidID(variant.ID) || ids[variant.ID] || len(variant.Steps) < 1 || len(variant.Steps) > 4 {
			return c, "", errors.New("expected unique variant IDs of up to 24 characters and 1–4 steps")
		}
		ids[variant.ID] = true
		for _, step := range variant.Steps {
			if c.Image != "" {
				if !vibeText(step, 128) {
					return c, "", errors.New("invalid benchmark argument")
				}
				continue
			}
			switch step {
			case "lower", "upper", "trim", "collapse-space":
			default:
				return c, "", errors.New("unsupported experiment step; use lower, upper, trim or collapse-space")
			}
		}
	}
	for _, fixture := range c.Cases {
		if fixture.Input == nil || fixture.Expected == nil || len(*fixture.Input) > 384 || len(*fixture.Expected) > 384 {
			return c, "", errors.New("every fixture needs input and expected strings of at most 384 bytes")
		}
	}
	return c, omtDigest(raw), nil
}

func openResearch(ctx context.Context, host Host, req Request) (Page, error) {
	if err := ctx.Err(); err != nil {
		return Page{}, err
	}
	if host.Engine == nil || host.Root == nil {
		return Page{}, errors.New("autoresearch requires a running TukTuk engine")
	}
	if req.Input != "" {
		return Page{}, ErrInvalid
	}
	switch req.Op {
	case "open", "history":
		if req.Op == "open" && req.Key != "" {
			return Page{}, ErrInvalid
		}
		p, err := omtHistory(host.Engine, researchPrefix, req.Key)
		if err != nil || req.Op == "history" {
			return p, err
		}
		p.Text = researchSetup + "\n\n" + p.Text
		p.Actions = append([]Action{{Label: "Review the experiment", Op: "review-launch"}}, p.Actions...)
		return p, nil
	case "review-launch":
		if req.Key != "" {
			return Page{}, ErrInvalid
		}
		c, revision, err := readResearch(host)
		if errors.Is(err, fs.ErrNotExist) {
			return Page{Text: researchSetup}, nil
		}
		if err != nil {
			return Page{}, err
		}
		var text strings.Builder
		fmt.Fprintf(&text, "Review experiment\n%d iterations per variant across %d fixtures. Exact comparison includes Unicode, case and whitespace.\n", c.Iterations, len(c.Cases))
		if c.Image != "" {
			fmt.Fprintf(&text, "Offline /benchmark in %s. Wall time includes startup.\n", c.Image)
		}
		for _, variant := range c.Variants {
			fmt.Fprintf(&text, "  %s: %q\n", variant.ID, variant.Steps)
		}
		for i, fixture := range c.Cases {
			fmt.Fprintf(&text, "\nFixture %d\n  Input: %q\n  Expected: %q\n", i+1, *fixture.Input, *fixture.Expected)
		}
		return Page{Text: agentPlainText(text.String()), Actions: []Action{{Label: "Start experiment", Op: "launch", Key: home.Token(16) + "/" + revision,
			Confirm: "Run all reviewed variants, compare their output, and retain the results in this TukTuk home?"}, {Label: "Autoresearch home", Op: "open"}}}, nil
	case "launch":
		nonce, revision, ok := strings.Cut(req.Key, "/")
		if !ok || !omtHex(nonce, 32) || !omtHex(revision, 64) {
			return Page{}, ErrInvalid
		}
		return omtLaunch(ctx, host, researchPrefix+nonce, omtDigest([]byte(req.Key)), func(ctx context.Context) (omtWorkflow, map[string]any, error) {
			c, current, err := readResearch(host)
			if err != nil {
				return omtWorkflow{}, nil, err
			}
			if current != revision {
				return omtWorkflow{}, nil, errors.New("experiment configuration changed; review it again")
			}
			return c.experiment(ctx, researchPrefix+nonce)
		}, showResearch)
	case "run", "journal", "trial", "stop":
		id, suffix, split := strings.Cut(req.Key, "/")
		if split != (req.Op == "journal" || req.Op == "trial") {
			return Page{}, ErrInvalid
		}
		v, err := omtRun(host.Engine, id, researchPrefix)
		if err != nil {
			return Page{}, err
		}
		if req.Op == "journal" {
			return omtJournal(host.Engine, v, suffix)
		}
		if req.Op == "trial" {
			return showResearchTrial(v, suffix)
		}
		if req.Op == "stop" && v.Status != "cancelled" {
			if _, err := host.Engine.WithoutCommandHistory().Cancel(policy.Operator, v.ID, engine.CancelRequest{
				TaskID: v.Task.ID, CommandID: "research-stop-" + v.ID,
			}); err != nil {
				return Page{}, err
			}
			v, err = omtRun(host.Engine, id, researchPrefix)
			if err != nil {
				return Page{}, err
			}
		}
		return showResearch(v)
	default:
		return Page{}, ErrInvalid
	}
}

func (c researchSettings) experiment(ctx context.Context, id string) (omtWorkflow, map[string]any, error) {
	limit := 2 * time.Second
	if c.Image != "" {
		limit = 24 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	w := omtWorkflow{Version: 1, ID: id, Start: "experiment", MaxExecutionSeconds: 15}
	trials := researchTrials{Cases: c.Cases, Iterations: c.Iterations, Variants: make([]researchTrial, 0, len(c.Variants))}
	inputs := map[string]any{"trials": &trials}
	variants := make([]string, 0, len(c.Variants))
	for _, variant := range c.Variants {
		key := "variant-" + variant.ID
		variants = append(variants, key)
		cases := make([]string, 0, len(c.Cases))
		var results [4]string
		start := time.Now()
		if c.Image != "" {
			values, err := c.runBenchmark(ctx, variant)
			if err != nil {
				return omtWorkflow{}, nil, err
			}
			copy(results[:], values)
		} else {
			for range c.Iterations {
				if err := ctx.Err(); err != nil {
					return omtWorkflow{}, nil, err
				}
				for i, fixture := range c.Cases {
					results[i] = researchApply(*fixture.Input, variant.Steps)
				}
			}
		}
		trials.Variants = append(trials.Variants, researchTrial{Variant: variant, ElapsedNS: time.Since(start).Nanoseconds()})
		for i, fixture := range c.Cases {
			entry := researchEntry(variant.ID, i)
			pass, fail := entry+"-pass", entry+"-fail"
			cases = append(cases, entry)
			inputs[entry] = results[i]
			w.step(entry, "branch", map[string]any{"field": entry, "equals": *fixture.Expected, "onTrue": pass, "onFalse": fail})
			w.step(pass, "end", nil)
			w.step(fail, "end", nil)
		}
		end := "done-" + key
		w.step(key, "parallel", map[string]any{"children": cases, "join": "allSettled", "next": end})
		w.step(end, "end", nil)
	}
	w.step("experiment", "parallel", map[string]any{"children": variants, "join": "allSettled", "next": "finish"})
	w.step("finish", "end", nil)
	return w, inputs, ctx.Err()
}

func (c researchSettings) runBenchmark(ctx context.Context, variant researchVariant) ([]string, error) {
	inputs := make([]string, len(c.Cases))
	for i, fixture := range c.Cases {
		inputs[i] = *fixture.Input
	}
	data, err := json.Marshal(map[string]any{"iterations": c.Iterations, "inputs": inputs})
	if err != nil {
		return nil, err
	}
	job := omtRuntimeJob{id: "omt-trial-" + home.Token(16), image: c.Image, kind: "benchmark"}
	args := omtRuntimePodmanArgs(&job, append([]string{"/benchmark"}, variant.Steps...))
	cmd := omtRuntimeCommand(ctx, args...)
	cmd.Stdin = bytes.NewReader(data)
	cmd.Stdout = &job.output
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("benchmark %s failed: %w", variant.ID, err)
	}
	text, truncated := job.output.snapshot()
	return benchmarkResults(text, truncated, len(inputs))
}

func benchmarkResults(text string, truncated bool, n int) ([]string, error) {
	var values []*string
	if truncated || json.Unmarshal([]byte(text), &values) != nil || len(values) != n {
		return nil, errors.New("benchmark must return one JSON string per fixture within 8 KiB")
	}
	results := make([]string, n)
	for i, v := range values {
		if v == nil || len(*v) > 384 {
			return nil, errors.New("expected benchmark result strings of at most 384 bytes")
		}
		results[i] = *v
	}
	return results, nil
}

func researchApply(input string, steps []string) string {
	for _, step := range steps {
		switch step {
		case "lower":
			input = strings.ToLower(input)
		case "upper":
			input = strings.ToUpper(input)
		case "trim":
			input = strings.TrimSpace(input)
		case "collapse-space":
			input = strings.Join(strings.Fields(input), " ")
		}
	}
	return input
}

func researchEntry(variant string, i int) string { return fmt.Sprintf("case-%s-%d", variant, i+1) }

func researchRecord(v engine.View) (omtRunRecord, error) {
	input, err := omtRunInput(v)
	if err != nil {
		return omtRunRecord{}, err
	}
	t := input.Trials
	if t == nil || len(t.Cases) < 2 || len(t.Cases) > 4 || len(t.Variants) < 2 || len(t.Variants) > 4 || t.Iterations < 1 || t.Iterations > 256 {
		return omtRunRecord{}, errors.New("experiment record is unavailable")
	}
	return input, nil
}

func showResearch(v engine.View) (Page, error) {
	input, err := researchRecord(v)
	if err != nil {
		return Page{}, err
	}
	t := input.Trials
	var text strings.Builder
	fmt.Fprintf(&text, "Autoresearch · %s\nRun: %s\n%d timing iterations × %d fixtures per variant.\n", v.Status, v.ID, t.Iterations, len(t.Cases))
	actions := []Action{{Label: "Refresh results", Op: "run", Key: v.ID},
		{Label: "Experiment history", Op: "journal", Key: v.ID + "/0"}, {Label: "Autoresearch home", Op: "open"}}
	if v.Task.Phase != "done" && v.Task.Phase != "cleanup" {
		actions = append(actions, Action{Label: "Stop experiment", Op: "stop", Key: v.ID, Confirm: "Stop the remaining trials and keep the measurements already recorded?"})
	}
	best, bestPass := -1, -1
	for i, trial := range t.Variants {
		pass, scored := 0, 0
		var details strings.Builder
		for j := range t.Cases {
			entry := researchEntry(trial.Variant.ID, j)
			task, ok := omtTask(v, "c-"+entry)
			outcome := "not scored"
			if ok && task.State == "completed" {
				switch task.StepID {
				case entry + "-pass":
					pass++
					scored++
					outcome = "match"
				case entry + "-fail":
					scored++
					outcome = "mismatch"
				}
			}
			fmt.Fprintf(&details, "  Fixture %d: %s\n", j+1, outcome)
		}
		duration := time.Duration(trial.ElapsedNS)
		fmt.Fprintf(&text, "\n%s · %d/%d matched (%d scored) · %s total · %s/fixture\n%s", trial.Variant.ID, pass, len(t.Cases), scored,
			duration, duration/time.Duration(t.Iterations*len(t.Cases)), details.String())
		if scored == len(t.Cases) && (pass > bestPass || pass == bestPass && trial.ElapsedNS < t.Variants[best].ElapsedNS) {
			best, bestPass = i, pass
		}
		actions = append(actions, Action{Label: "Inspect " + trial.Variant.ID, Op: "trial", Key: v.ID + "/" + trial.Variant.ID})
	}
	if best >= 0 {
		fmt.Fprintf(&text, "\nBest fully scored variant: %s (%d/%d matched).\n", t.Variants[best].Variant.ID, bestPass, len(t.Cases))
	} else {
		text.WriteString("\nNo fully scored variant yet.\n")
	}
	return Page{Text: agentPlainText(text.String()), Actions: actions}, nil
}

func showResearchTrial(v engine.View, variant string) (Page, error) {
	if len(variant) > 24 || !plan.ValidID(variant) {
		return Page{}, ErrInvalid
	}
	input, err := researchRecord(v)
	if err != nil {
		return Page{}, err
	}
	for _, trial := range input.Trials.Variants {
		if trial.Variant.ID != variant {
			continue
		}
		var text strings.Builder
		fmt.Fprintf(&text, "Variant: %s\nSteps: %s\nTotal measured time: %s\n", variant, strings.Join(trial.Variant.Steps, " → "), time.Duration(trial.ElapsedNS))
		for i, fixture := range input.Trials.Cases {
			var result string
			if fixture.Input == nil || fixture.Expected == nil || json.Unmarshal(input.Fields[researchEntry(variant, i)], &result) != nil {
				return Page{}, errors.New("experiment fixture record is unavailable")
			}
			fmt.Fprintf(&text, "\nFixture %d\n  Input: %q\n  Expected: %q\n  Actual: %q\n", i+1, *fixture.Input, *fixture.Expected, result)
		}
		return Page{Text: agentPlainText(text.String()), Actions: []Action{{Label: "Compare variants", Op: "run", Key: v.ID}}}, nil
	}
	return Page{}, engine.ErrMissing
}
