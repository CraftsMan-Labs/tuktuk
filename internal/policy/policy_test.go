package policy

import (
	"testing"

	"tuktuk/internal/connector"
	"tuktuk/internal/deployment"
)

func TestUnknownAuthorityDenied(t *testing.T) {
	op := AuthenticatedOperator(Operator)
	command := CommandTarget{Run: "run"}
	for _, tc := range []struct {
		name    string
		profile deployment.Profile
		request Request
	}{
		{"unrecognized profile", "offline", Request{op, TaskCancel, command}},
		{"unrecognized operation", deployment.Connected, Request{op, "run:delete", command}},
		{"unrecognized actor", deployment.Connected, Request{AuthenticatedOperator("guest"), TaskCancel, command}},
		{"wrong resource kind", deployment.Connected, Request{op, RunStart, command}},
		{"missing resource", deployment.Connected, Request{op, EffectResolve, nil}},
		{"operator is not a task", deployment.Connected, Request{op, EffectDispatch, EffectTarget{
			TaskRef: TaskRef{"run", "run", "send"}, Action: "notify", Destination: "http://127.0.0.1:8080/send",
		}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if d := Authorize(tc.profile, tc.request); d.Permits(Approval | Inspection) {
				t.Fatal("operation authorized")
			}
		})
	}
	if !Authorize(deployment.AirGapped, Request{op, EffectResolve, command}).Permits(0) {
		t.Fatal("operator cannot reconcile in an air-gapped deployment")
	}
}

func TestSourceCannotWidenCallbackScope(t *testing.T) {
	route := connector.Route{Source: "crm", Adapter: "generic", PlanID: "flow", Event: "updated",
		Callback: &connector.Callback{Event: "ack", Signal: "received", Key: "order"}}
	source := AuthenticatedSource(SourceScope{Route: route, Parent: "start", Run: "run"})
	target := SignalTarget{TaskRef: TaskRef{"run", "run", "wait"}, Source: "crm", Name: "received", Key: "order", Event: "ack", Parent: "start"}
	if !Authorize(deployment.Connected, Request{source, SignalDeliver, target}).Permits(0) {
		t.Fatal("exact callback denied")
	}
	for _, tc := range []struct {
		name   string
		mutate func(*SignalTarget)
	}{
		{"another source", func(s *SignalTarget) { s.Source = "other" }},
		{"another run", func(s *SignalTarget) { s.Run, s.Task = "other", "other" }},
		{"owned child", func(s *SignalTarget) { s.Task = "c-branch" }},
		{"another key", func(s *SignalTarget) { s.Key = "other" }},
		{"another event", func(s *SignalTarget) { s.Event = "updated" }},
		{"another original delivery", func(s *SignalTarget) { s.Parent = "other" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			widened := target
			tc.mutate(&widened)
			if Authorize(deployment.Connected, Request{source, SignalDeliver, widened}).Allowed {
				t.Fatal("source escaped its callback grant")
			}
		})
	}
}

func TestTaskDispatchRequiresExactScopeAndControls(t *testing.T) {
	ref := TaskRef{"run", "c-left", "send"}
	destination := "http://127.0.0.1:8080/send"
	scope := TaskScope{TaskRef: ref, Action: "notify", Destination: destination, EffectReviewRequired: true}
	request := Request{ActingTask(scope), EffectDispatch, EffectTarget{ref, "notify", destination}}
	d := Authorize(deployment.Restricted, request)
	if d.Permits(0) || d.Permits(Approval) || d.Permits(Inspection) || !d.Permits(Approval|Inspection) {
		t.Fatal("approval and inspection must both be satisfied")
	}
	for _, target := range []EffectTarget{
		{TaskRef{"run", "c-right", "send"}, "notify", destination},
		{TaskRef{"run", "c-left", "other"}, "notify", destination},
		{TaskRef{"other", "c-left", "send"}, "notify", destination},
		{ref, "other", destination},
		{ref, "notify", "http://127.0.0.1:8080/other"},
	} {
		request.Resource = target
		if Authorize(deployment.Connected, request).Permits(Approval | Inspection) {
			t.Errorf("controls incorrectly widened task grant to %+v", target)
		}
	}
}

func TestWorkspaceCannotReplaceDeclaredToolWithRegistration(t *testing.T) {
	ref := TaskRef{"run", "c-child", "agent"}
	scope := TaskScope{TaskRef: ref, Workspace: "stage", Tools: []string{"read_file", "find", "find_path", "edit_file", "run_check", "calculate", "made_up"}}
	actor := ActingTask(scope)
	for _, tc := range []struct {
		profile deployment.Profile
		op      Operation
		tool    string
		want    bool
	}{
		{deployment.Restricted, WorkspacePrepare, "read_file", true},
		{deployment.Restricted, WorkspacePrepare, "find", true},
		{deployment.Connected, WorkspacePrepare, "find_path", false},
		{deployment.Restricted, WorkspaceApply, "read_file", false},
		{deployment.Restricted, WorkspaceApply, "edit_file", true},
		{deployment.Restricted, WorkspaceApply, "run_check", false},
		{deployment.Connected, WorkspaceApply, "run_check", true},
		{deployment.Connected, WorkspacePrepare, "go_diagnostics", false},
		{deployment.Connected, WorkspacePrepare, "calculate", false},
		{deployment.Connected, WorkspacePrepare, "made_up", false},
	} {
		if got := Authorize(tc.profile, Request{actor, tc.op, WorkspaceTarget{ref, "stage", tc.tool}}).Permits(Approval | Inspection); got != tc.want {
			t.Errorf("%s %s %s: allowed=%v, want %v", tc.profile, tc.op, tc.tool, got, tc.want)
		}
	}
}

func TestModelConsentCannotMoveToAnotherBinding(t *testing.T) {
	ref := TaskRef{"run", "c-child", "ask"}
	actor := ActingTask(TaskScope{TaskRef: ref, Account: "lab", Model: "demo", Binding: "reviewed"})
	request := Request{actor, ModelDispatch, ModelTarget{ref, "lab", "demo", "reviewed"}}
	connected := Authorize(deployment.Connected, request)
	restricted := Authorize(deployment.Restricted, request)
	if connected.Permits(0) || !connected.Permits(Approval) || restricted.Permits(Approval) || !restricted.Permits(Approval|Inspection) {
		t.Fatal("model dispatch did not enforce the profile's required controls")
	}
	for _, target := range []ModelTarget{
		{ref, "lab", "demo", "changed"},
		{ref, "other", "demo", "reviewed"},
		{ref, "lab", "other", "reviewed"},
	} {
		request.Resource = target
		if Authorize(deployment.Connected, request).Permits(Approval | Inspection) {
			t.Errorf("consent widened to %+v", target)
		}
	}
}

func TestRecordedActorDoesNotDependOnCurrentAuthorization(t *testing.T) {
	t.Setenv("TUKTUK_PROFILE", "air-gapped")
	if !RecordedOperator(Operator, EffectDispatch) || RecordedOperator("connector:crm", EffectReview) ||
		RecordedOperator(Operator, ModelDispatch) {
		t.Fatal("changed actor rules in the historical protocol")
	}
}
