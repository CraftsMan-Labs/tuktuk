# Milestone 4: parallel work

Work in `tuktuk/` with the existing Go standard library, embedded TypeScript UI and per-run JSONL store. No external effects or models. Preserve all earlier workflows and journals. Use synthetic data.

## 4.0 Plan and ownership

Add version 1 step `{"id":"split","type":"parallel","children":["a","b"],"join":"allSettled","next":"finish"}`. Children are ordered entry step IDs, each ending at its own end step. Require 2–16 distinct children. Preserve the 64-step acyclic reachable graph, strict fields and unique signal pairs. Assign each step one static owner task: empty string for root, child entry ID otherwise. Within one owner branches may converge. Reject edges crossing scopes, reused child entries and cycles. Nested forks allowed. `plan.Step.Children []string`, `Join, NextStep string` (wire `next`, avoid method Next); `plan.Plan.Owners map[string]string` keyed by step ID. SignalFrom follows only same-owner edges including parallel continuation, not child edges. Children accept signals only once spawned.

Runtime root ID is run ID. Child ID is entry ID prefixed `c-` (reserve room by limiting child entry IDs to 62 chars). `parentId` is ownership; join dependencies are the ordered child IDs of this fork, not all historical children.

## 4.1–4.2 Atomic spawn and bounded scheduling

One synced event must park the parent and create all children. Reuse store.Append. Keep v1 task.transition records readable. New transition kinds `parallel.spawn`, `parallel.join`, `task.cancelled`, `task.completing` use the existing task.transition envelope (kind/taskId/from/to); include `children` (ordered runtime IDs), `join` and `winnerId` when applicable. Validate against the pinned plan on replay. Serialize commits under run.mu. Bound concurrent pure phase computation (at most four workers per run and no unbounded goroutines), never hold the run lock during parallel computation, revalidate claims before commit. Drain runnable tasks to quiescence on commands and restart. No worker per parked task.

## 4.3–4.5 Joins, cancellation and recovery

`allSettled` collects all outcomes and continues even on rejection or failure. `failFast` propagates first non-success by committed sequence, cancelling remaining owned children before settling. `any` continues on first terminal outcome by committed sequence, retaining ownership; remaining children keep running. Before any parent becomes terminal it waits in completing for all outstanding owned children. Track each join's outcomes via ordered child IDs and their terminal task states. Persist winners or derive deterministically from committed sequence, never wall time. Operator cancellation of any nonterminal task cancels only its owned subtree, leaves first. A crash cannot lose cancellation intent or resume cancelled work. Reject late commands and stale approvals. Recover every intermediate prefix, including child receipts, sleeping deadlines, rejection and completion. Stop a run after uncertain writes.

## 4.6 Consumer contract and review findings

Current View.task, approval, timer and signal routing assume one root. Preserve root fields, add `View.Tasks []Task` JSON `tasks` (root first, stable order). Each Task has existing ID, checkpoint and optional until plus `ParentID string`, `Approval *Approval`, `Children []string`, `Join string`, `WinnerID string` (camelCase, optional). Use waiting/join, completing/cleanup and cancelled/done. Summary.status adds cancelled; pending if any approval otherwise running until terminal. Keep View.approval root only. Approval sequence already uniquely identifies task in a run; use it without changing decision schema. CLI decide must search tasks. Signal taskId selects exact task, CLI `signal <run-id> <signal> <key> <file> [task-id]`. Preserve redaction, retry scope and bearer-only ingress. Timer must scan children too.

`Engine.Cancel(actor,id string,c CancelRequest) (View,error)` with `TaskID,CommandID string` JSON taskId,commandId. `policy.Check(actor,"task:cancel",id)`. POST `/api/runs/{id}/cancel` accepts authorized same-origin browser session or operator bearer like decision. CLI `cancel <run-id> [task-id]` defaults to root. Return 200 View, 409 terminal/stale, 404 unknown, 400 malformed, 403 denied. UI shows hierarchy, joins, winners, outcomes, approvals, deadlines and explicit confirmed cancellation. Preserve SSE cursor semantics and keyboard focus.

## 4.7 Acceptance

Review each Sol worker's files and focused tests, return corrections to the original worker and verify again. Test nested ownership, scope rejection, atomic spawn, all policies, concurrent decisions, race with cancellation, interrupted joins, deadlines, repeated restart, CLI and browser at desktop and 390px. Run `npm run check`, `npm run build:web`, `go test -race ./internal/engine ./internal/server`, `go test ./...`, `go build ./cmd/tuktuk` and `go list -m all` (only tuktuk). Never weaken legacy tests to accommodate parallel flows.
