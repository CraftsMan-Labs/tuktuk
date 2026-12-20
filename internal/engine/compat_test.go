package engine

import (
	"bytes"
	"encoding/json/v2"
	"fmt"
	"os"
	"testing"

	"tuktuk/internal/home"
	"tuktuk/internal/store"
)

// These journals were captured from 0f8d59a using the local fake providers in
// TestAgentReviewRecovery and TestWorkspaceDecisionsAndRecovery/revise.
func TestHistoricalAgentPrefixes(t *testing.T) {
	t.Setenv("TUKTUK_PROFILE", "restricted")
	type checkpoint struct {
		phase, appended, draft string
		nextIntent             bool
	}
	for _, fixture := range []struct {
		name, id, output string
		checkpoints      []checkpoint
	}{
		{"agent-review-v1", "ea24c68970b1f9456c429c1bcfdd85a2", "2 + 3 = 5", []checkpoint{
			{phase: "model", appended: "agent.requested", nextIntent: true},
			{phase: "model", nextIntent: true},
			{phase: "model", appended: "agent.uncertain"},
			{phase: "answer", draft: "five"},
			{phase: "model", nextIntent: true},
			{phase: "done", appended: "agent.uncertain"},
			{phase: "answer", draft: "2 + 3 = 5"},
			{phase: "done", appended: "completed"},
			{phase: "done"},
		}},
		{"agent-workspace-v1", "cc80b2b9b90c53b0bb0f4f3f06220899", "left unchanged", []checkpoint{
			{phase: "model", appended: "agent.requested", nextIntent: true},
			{phase: "model", nextIntent: true},
			{phase: "model", appended: "agent.uncertain"},
			{phase: "model", appended: "agent.paused", nextIntent: true},
			{phase: "model", appended: "agent.uncertain"},
			{phase: "workspace"},
			{phase: "model", nextIntent: true},
			{phase: "done", appended: "agent.uncertain"},
			{phase: "done", appended: "completed"},
			{phase: "done"},
		}},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			data, err := os.ReadFile("testdata/" + fixture.name + ".jsonl")
			if err != nil {
				t.Fatal(err)
			}
			lines := bytes.SplitAfter(data, []byte{'\n'})
			if len(lines) != len(fixture.checkpoints)+1 || len(lines[len(lines)-1]) != 0 {
				t.Fatal("fixture must have one line per checkpoint")
			}
			offset := 0
			for i, want := range fixture.checkpoints {
				offset += len(lines[i])
				prefix := data[:offset]
				t.Run(fmt.Sprintf("seq-%d", i+1), func(t *testing.T) {
					root, err := home.Open(t.TempDir() + "/home")
					if err != nil {
						t.Fatal(err)
					}
					defer root.Close()
					dir := "runs/" + fixture.id
					if err := home.Dir(root, dir); err != nil {
						t.Fatal(err)
					}
					journal := dir + "/events.jsonl"
					if err := root.WriteFile(journal, prefix, 0600); err != nil {
						t.Fatal(err)
					}
					var settled []byte
					for restart := range 2 {
						e, err := Open(root)
						if err != nil {
							t.Fatal(err)
						}
						v, _, err := e.Snapshot(fixture.id, i+1)
						if err != nil {
							t.Fatal(err)
						}
						if want.appended == "" {
							if len(v.Events) != 0 {
								t.Fatalf("unexpected recovery events: %v", v.Events)
							}
						} else {
							if len(v.Events) != 1 {
								t.Fatalf("expected one recovery event, got %v", v.Events)
							}
							c := historicalAgentChange(t, v.Events[0])
							if c.Kind != want.appended || c.Kind == "agent.uncertain" && c.ModelReason != modelUnconfirmed {
								t.Fatalf("unexpected recovery: %s (%s)", c.Kind, c.ModelReason)
							}
						}
						status := "pending"
						if want.phase == "done" {
							status = "completed"
							if want.appended == "agent.uncertain" {
								status = "failed"
							}
						}
						if v.Task.Phase != want.phase || v.Status != status {
							t.Fatalf("got %s/%s, want %s/%s", v.Status, v.Task.Phase, status, want.phase)
						}
						if status == "completed" {
							if v.Task.Output == nil || *v.Task.Output != fixture.output {
								t.Fatalf("missing accepted output %q", fixture.output)
							}
						} else if v.Task.Output != nil {
							t.Fatalf("published unaccepted output %q", *v.Task.Output)
						}
						if want.phase != "done" {
							m := v.Task.Model
							if m == nil || m.Agent == nil || m.Agent.Draft != want.draft {
								t.Fatalf("unexpected agent review state: %+v", m)
							}
							p := m.Agent.Proposal
							if want.phase == "workspace" {
								if p == nil || p.Path != "main.go" || p.Old != "31" || p.New != "32" {
									t.Fatalf("unexpected workspace proposal: %+v", p)
								}
							} else if p != nil {
								t.Fatalf("unexpected workspace proposal: %+v", p)
							}
							if want.nextIntent {
								next := i + 1
								if i == 0 { // Recovery just appended the omitted request.
									next++
								}
								var event store.Event
								if err := json.Unmarshal(lines[next], &event); err != nil {
									t.Fatal(err)
								}
								c := historicalAgentChange(t, event)
								if c.Kind != "agent.intent" || c.Prompt == "" || m.Prompt != c.Prompt {
									t.Fatalf("prompt differs from historical intent: got %q, want %q", m.Prompt, c.Prompt)
								}
							}
						}
						got, err := root.ReadFile(journal)
						if err != nil || !bytes.HasPrefix(got, prefix) {
							t.Fatal("historical journal prefix changed", err)
						}
						if restart == 0 {
							settled = got
						} else if !bytes.Equal(got, settled) {
							t.Fatal("second restart changed settled journal")
						}
					}
				})
			}
		})
	}
}

func historicalAgentChange(t *testing.T, event store.Event) change {
	t.Helper()
	var c change
	if event.Type != "task.transition" {
		t.Fatalf("expected transition, got %s", event.Type)
	}
	if err := json.Unmarshal(event.Payload, &c); err != nil {
		t.Fatal(err)
	}
	return c
}
