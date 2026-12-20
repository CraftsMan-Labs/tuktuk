package engine

import (
	"cmp"
	"container/list"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	agentMonitorPageSize = 48
	agentMonitorResults  = 24
	agentMonitorBytes    = 8 << 10
)

// AgentID identifies one executed agent step, even after its task advances.
// A workflow is acyclic and each step belongs to only one task.
type AgentID struct{ RunID, StepID string }

type AgentSummary struct {
	AgentID
	PlanID, TaskID, Phase            string
	Attempts, MaxTurns, Observations int
}

type AgentDetails struct {
	AgentSummary
	Warning, LastTool, Answer string
	Truncated                 bool
}

type AgentMonitorPage struct {
	Active, Results []AgentSummary
	ActiveCount     int
	Next            AgentID
}

type monitoredAgent struct {
	id     AgentID
	run    *run
	taskID string
}

type agentResultPreview struct {
	AgentDetails
	created time.Time
	seq     int
}

// The index covers live agents and a bounded set of results. It is reconstructed
// by normal engine replay; reading it never traverses runs or reads journals.
// Writers hold the run lock, so readers must drop mu before taking a run lock.
type agentMonitor struct {
	mu     sync.RWMutex
	active list.List
	byID   map[AgentID]*list.Element
	recent []agentResultPreview
}

func (r *run) trackAgent(t *task, previous *modelState, seq int, c change) {
	if c.Kind == "agent.requested" {
		id := AgentID{r.ID, t.StepID}
		m := r.agents
		m.mu.Lock()
		if m.byID == nil {
			m.byID = make(map[AgentID]*list.Element)
		}
		m.byID[id] = m.active.PushFront(monitoredAgent{id, r, t.ID})
		m.mu.Unlock()
		return
	}
	if previous == nil || previous.agent == nil || t.model == previous {
		return
	}

	id := AgentID{r.ID, c.From.StepID}
	phase := c.Outcome
	if phase == "" {
		phase = c.To.State
	}
	var answer string
	if c.Kind == "agent.completed" || c.Kind == "agent.accepted" {
		phase, answer = "completed", *t.output
	}
	preview := agentResultPreview{created: r.Created, seq: seq, AgentDetails: AgentDetails{
		AgentSummary: r.agentSummary(t, id, phase, previous.agent),
		LastTool:     lastAgentTool(previous.agent),
		Warning:      c.Error,
	}}
	m := r.agents
	m.mu.Lock()
	defer m.mu.Unlock()
	m.active.Remove(m.byID[id])
	delete(m.byID, id)
	// Events do not carry timestamps. Order results by run creation time and
	// committed sequence, rather than depending on journal recovery order.
	i := sort.Search(len(m.recent), func(i int) bool {
		b := m.recent[i]
		return cmp.Or(preview.created.Compare(b.created), cmp.Compare(id.RunID, b.RunID), cmp.Compare(seq, b.seq)) > 0
	})
	if i == agentMonitorResults {
		return
	}
	if len(m.recent) == agentMonitorResults {
		m.recent = m.recent[:agentMonitorResults-1]
	}
	preview.Answer, preview.Truncated = agentAnswerPreview(answer)
	if preview.Truncated {
		preview.Answer = strings.Clone(preview.Answer)
	}
	m.recent = slices.Insert(m.recent, i, preview)
}

func (r *run) agentSummary(t *task, id AgentID, phase string, a *agentState) AgentSummary {
	return AgentSummary{
		AgentID: id, PlanID: r.PlanID, TaskID: t.ID, Phase: phase,
		Attempts: a.attempts, MaxTurns: r.plan.Steps[id.StepID].MaxTurns, Observations: len(a.history),
	}
}

func lastAgentTool(a *agentState) string {
	if n := len(a.history); n != 0 {
		return a.history[n-1].Tool
	}
	return ""
}

func agentAnswerPreview(text string) (string, bool) {
	if len(text) <= agentMonitorBytes {
		return text, false
	}
	end := agentMonitorBytes
	for !utf8.RuneStart(text[end]) {
		end--
	}
	return text[:end], true
}

func (a monitoredAgent) snapshot(detail bool) (AgentDetails, bool) {
	r := a.run
	r.mu.Lock()
	defer r.mu.Unlock()
	t := r.byID[a.taskID]
	m := t.model
	if t.StepID != a.id.StepID || m == nil || m.agent == nil {
		return AgentDetails{}, false
	}
	phase := t.Phase
	switch {
	case r.fault != nil:
		phase = "halted"
	case t.Blocked():
		phase = "stopping"
	case phase == "infer" && r.activeWork[t] == nil:
		phase = "queued"
	}
	out := AgentDetails{AgentSummary: r.agentSummary(t, a.id, phase, m.agent)}
	if detail {
		out.Warning, out.LastTool = m.warning, lastAgentTool(m.agent)
		out.Answer, out.Truncated = agentAnswerPreview(m.agent.draft)
	}
	return out, true
}

// AgentMonitor lists a page of live agents and, on the first page, recent run
// results. A vanished page cursor returns to the start of the live list.
func (e *Engine) AgentMonitor(start AgentID) AgentMonitorPage {
	var buffer [agentMonitorPageSize]monitoredAgent
	out, refs := e.agents.page(start, buffer[:0])
	out.Active = make([]AgentSummary, 0, len(refs))
	for _, a := range refs {
		if view, ok := a.snapshot(false); ok {
			out.Active = append(out.Active, view.AgentSummary)
		}
	}
	return out
}

func (m *agentMonitor) page(start AgentID, refs []monitoredAgent) (AgentMonitorPage, []monitoredAgent) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := AgentMonitorPage{ActiveCount: m.active.Len()}
	at := m.byID[start]
	if at == nil {
		at = m.active.Front()
		out.Results = make([]AgentSummary, 0, len(m.recent))
		for _, result := range m.recent {
			out.Results = append(out.Results, result.AgentSummary)
		}
	}
	for at != nil && len(refs) < cap(refs) {
		refs = append(refs, at.Value.(monitoredAgent))
		at = at.Next()
	}
	if at != nil {
		out.Next = at.Value.(monitoredAgent).id
	}
	return out, refs
}

// InspectAgent reads the committed progress or a retained result. Selection of
// a live agent continues to work when it finishes and its task moves on.
func (e *Engine) InspectAgent(id AgentID) (AgentDetails, bool) {
	m := e.agents
	m.mu.RLock()
	elem := m.byID[id]
	if elem != nil {
		a := elem.Value.(monitoredAgent)
		m.mu.RUnlock()
		if view, ok := a.snapshot(true); ok {
			return view, true
		}
		m.mu.RLock()
	}
	defer m.mu.RUnlock()
	for _, result := range m.recent {
		if result.AgentID == id {
			return result.AgentDetails, true
		}
	}
	return AgentDetails{}, false
}
