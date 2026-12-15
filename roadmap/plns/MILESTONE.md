# TukTuk milestones 2 and 3: durable tasks and signals

## Context

Implement the next two TukTuk milestones in `tuktuk/`: durable task checkpoints/atomic transitions, then persistent single-use signals and absolute deadlines. Existing branch → approval → end plans, CLI, browser review, per-run JSONL logs and event-stream semantics must continue working, including journals created by the current release. Do not add model calls, API connectors, arbitrary plugin code, parallel child tasks, or third-party runtime dependencies; these belong to later phases in `roadmap/durable-execution.md`.

## Execution and review

Work from `tuktuk/`. The integration owner owns `internal/engine`, `internal/plan`, integration tests and README updates. Freeze the contracts below before dispatch. Use `functions.task` for independent slices in each milestone. Keep each assignment through review:

| Owner | Files and tests | Milestone 2 | Milestone 3 |
| --- | --- | --- | --- |
| A | `internal/store` | Journal integrity, sync failures and torn tails | Verify large receipts and recovery boundaries |
| B | `internal/policy`, `internal/server`, `cmd/tuktuk` | Approval compatibility and SSE | Bearer ingress, CLI and scheduler lifecycle |
| C | `web/src` | Render both journal formats and pending approvals | Render signal waits, receipts, deadlines and outcomes |

Request `gpt-6.2-sol` through `agent://<id>/model` immediately after spawning each agent. Use the fallback in Assumptions if unavailable. Review each diff and its focused test results against the contracts. Send file/line findings and expected behavior via `write agent://<id>`. Have the original agent correct and retest, then review again. No full builds mid-slice. The integration owner verifies each gate before proceeding.

## Milestone 2: durable task kernel

### 2.0 Freeze compatibility fixtures

Capture synthetic journals from the current release before changing the writer. Include creation only, committed branch, pending approval, approve before completion, reject before `run.rejected`, and all terminal states. Keep these fixtures independent of the new writer. Preserve `Engine.Start`, `Decide`, `Snapshot`, `List`, existing HTTP routes and `store.Event` fields `seq,type,payload,prevHash,hash`.

### 2.1 Commit one transition at a time

Keep `run.created` with the pinned plan and input. For each subsequent change append one `task.transition` using `store.Append`. Its version 1 payload has `version`, `taskId` (run ID), `kind`, `from` and `to`. Both checkpoints contain `{state,stepId,phase}`. `from` identifies the source step; `to` identifies the successor or the same step when parked or terminal. Start at the plan entry in `pending/execute`.

| Kind | Destination state/phase | Additional fields |
| --- | --- | --- |
| `branch` | `pending/execute` at selected successor | None |
| `approval.requested` | `waiting/approval` | `prompt` from pinned plan; record sequence is the approval ID |
| `approval.decided` | `pending/execute` at `onApprove` or `rejected/done` | `approvalSeq`, `actor`, `commandId`, `decision` (`approve` or `reject`) |
| `failed` | `failed/done` | `error` for branch failure |
| `completed` | `completed/done` | None; only from an end step |

Validate version, exact fields, source checkpoint, legal successor and kind-specific constraints before writing. Reject unknown fields and impossible transitions on replay. Sync before applying the validated change and notifying subscribers. An uncertain write faults the run until reopen: stop scheduling it, surface the error and publish no speculative event. Never retry the write in process.

### 2.2 Recover and preserve approvals

Replay the legacy prefix using the existing event rules. Map its final state to a checkpoint without rewriting history. Finish an interrupted legacy rejection with `run.rejected` before scheduling anything else. After the first `task.transition`, reject legacy records. Never repeat a committed branch. Preserve start deduplication and stale-decision conflicts.

Add `View.task = {id,state,stepId,phase,until?}` and `View.approval = {stepId,approvalSeq,prompt}` only while approval is pending. Map waiting for approval to `Summary.status=pending`, executable and sleeping tasks to `running`, and terminal states to their existing status. Keep `POST /api/runs/{id}/decision` bound to run, step and original request sequence. CLI `decide` and browser controls must use the active approval, not the last event. Render both old and new event kinds. Preserve keyboard controls and inspector.

Keep `GET /api/runs/{id}/events?after=N` and `Last-Event-ID` cursor semantics. Stream one event per committed sequence, never synthetic events. Wakeups may coalesce; readers fetch the entire unseen suffix. Update new-run assertions in engine and server tests, retaining old event assertions against legacy fixtures.

### 2.3 Schedule one phase per claim

Publish the run in the registry after durable creation. Release the registry lock before advancing. Under `run.mu`, claim one executable phase, validate and commit it, then release the lock before claiming the next phase. Recheck the checkpoint on every claim. Never acquire the registry lock while holding a run lock. No persisted running flag. Start and decision calls still advance to a wait or terminal state before returning. On open validate all journals before advancing any run.

**Gate 2:** Reopen every fixture twice, including after appending a new decision to a legacy approval. Verify unchanged committed prefixes, no repeated branches, one winning concurrent decision and no terminal rescheduling. Inject interruption before write, mid-record, after write with sync failure and after sync before publication. Recover either the whole record or none. Reject corrupt complete records and hash-valid impossible transitions. Verify SSE reconnect and slow subscribers see a gap-free suffix. Exercise CLI and browser approval on both formats. Run the focused checks below before starting milestone 3.

## Milestone 3: single-use signals and deadlines

### 3.1 Pin expectations and persist receipts

Extend version 1 `plan.Step` with `{id,type:"signal",signal,key,until?,onSignal,onTimeout?}`. Require `onTimeout` iff `until` exists. Accept absolute RFC3339Nano UTC deadlines ending in `Z`, including past dates. Validate both successors, strict variant fields, ID rules and unique `(signal,key)` pairs across the acyclic plan. The pinned plan declares expectations for the local operator and schema version 1.

Implement `Engine.Signal(actor string, runID string, request SignalRequest) (SignalResult, View, error)`. Require `{taskId,signal,key,version,value,commandId}` with task ID equal to run ID, valid IDs, version 1 and a JSON object of at most 64 KiB. Authorize `policy.Check(actor,"signal:deliver",runID)` before lookup or mutation.

Under `run.mu`, check retries first. Scope signal commands by run, authenticated actor and command ID, separate from starts and decisions. Compare task, signal, key, version and value using the existing digest normalization for whitespace and object order without rounding numeric tokens. An identical accepted retry returns `duplicate` even after expiry or completion. Changed content conflicts. Rebuild this index from receipts.

For new commands, reject closed runs, used keys and steps unreachable from the current checkpoint via remaining graph edges. A branch choice closes abandoned keys; retain any earlier receipt for deduplication but never consume it on another path. A signal cannot decide an approval.

| Transition kind | Checkpoint change | Additional fields |
| --- | --- | --- |
| `signal.received` | Unchanged, including any approval | `signal:{name,key,version,value,actor,commandId,receivedAt}` |
| `signal.sleeping` | `sleeping/signal` at current step | `wait:{name,key,until?}` |
| `signal.consumed` | `pending/execute` at `onSignal` | `receiptSeq` referencing the matching unused receipt |
| `signal.timeout` | `pending/execute` at `onTimeout` | `expiredAt` |

Persist the receipt once. Consumption and successor selection share one record. Advance an active signal wait after receipt; early delivery leaves unrelated waits untouched. Use synthetic data only. Values remain in plaintext for the journal lifetime. Keep raw values out of diagnostics and browser responses, including snapshots, command replies and SSE. Return receipt metadata and a normalized value digest instead. Define these as public projections, not hash-verifiable journal copies; preserve sequence IDs and leave legacy records unchanged.

### 3.2 Arbitrate expiry and recovery

Sample UTC time under the run lock. A committed receipt accepted before `until` wins even if the task reaches the step or restarts after expiry. Otherwise `now >= until` wins. For a late first delivery to the active wait, commit timeout and advance before returning conflict. For a future step reject late delivery without advancing the current step. On reaching a signal step, consume a valid receipt first, otherwise time out if due, otherwise park. Validate recorded times on replay, never reinterpret history using today's clock.

Use one engine-owned nearest-deadline timer and a wake channel. Rescan when waits change, recheck each due task under its lock and skip faulted runs. Recover overdue waits before serving. Start the timer loop from the server context; cancel and join it before releasing the home lock, including startup errors. Use an injectable clock and explicit tick in tests. No goroutine per wait.

### 3.3 Deliver through the operator API

Add `signal:deliver` to the local operator allowlist. Protect `POST /api/runs/{id}/signals` with the bearer guard used for plugin management in `internal/server/ui.go`. Preserve Host, Origin and CSP checks. Return 200 `{result:"delivered"|"duplicate",run:View}`, 409 for conflicts, 404 for missing runs, 401 for unauthenticated sessions, 403 for cookie-only or denied requests, 400 for invalid schema or value size and 413 for an oversized HTTP envelope. Allow 2048 bytes beyond the value limit for the envelope.

Add `tuktuk signal <run-id> <signal> <key> <value-json-file>` using the bounded file reader, root task ID and a fresh command ID. Print the command ID before sending so an operator can retry through HTTP after a lost response. Document retries, plaintext retention and the new approval fields in README.

### 3.4 Render committed state

Update `web/src/{app,state}.ts` to show sleeping, absolute deadline, receipt, consumption, timeout and completion from committed views. Do not synthesize outcomes from browser time. Keep the approval card actionable after a receipt and show no approval controls for sleeping tasks.

## Critical files & anchors

- `internal/store/journal.go`: `Append`, `Load`, `read`; existing per-run sequence/hash/torn-tail contracts must survive envelope additions.
- `internal/engine/engine.go`: `Open`, `run.apply`, `run.record`, `run.advance`, `Snapshot`; all current transitions and subscription handoff are here.
- `internal/plan/plan.go`: `Step`, `Parse`; step union/graph validation and exact JSON scalar comparison.
- `internal/server/http.go`: `newHandler`, `secure`, `events`; authentication and SSE dispatch.
- `roadmap/durable-execution.md`: stages 2–3 define current scope; later stages are not implicitly implemented.

## Verification

From `tuktuk/`, run `npm ci --ignore-scripts` only if the pinned compiler is absent. Run `npm run build:web` before any Go check importing `internal/web` on a clean checkout. At each integration gate, after edits:

```sh
npm run check && npm run build:web
go test ./internal/store ./internal/engine ./internal/plan ./internal/policy ./internal/server ./cmd/tuktuk
go test -race ./internal/engine ./internal/server
```

Require every command to pass. At final join run `go test ./... && go build -o /tmp/tuktuk-durable ./cmd/tuktuk && go list -m all`. Expect only `tuktuk`. Run the binary with Node absent from PATH and a private temporary `TUKTUK_HOME`.

**Gate 3:** Repeat gate 2 and verify:

- Pause after creation outside the run lock. Deliver before the first branch, crash after receipt, reopen and confirm one consumption on the selected path. Test the abandoned path separately.
- Submit branch → approval → signal → end. Deliver during review, restart and approve using the original sequence. Repeat without early delivery, restart while sleeping and deliver by CLI. Inspect desktop and narrow browser views, approval controls and SSE reconnect.
- Race identical and competing commands against each other and expiry. Assert one winning outcome. Retry the accepted HTTP command after restart, then change its value and try a fresh ID on the used key. Expect `duplicate`, 409 and 409 respectively.
- With a fake clock test just before expiry, equality, a past deadline on arrival, receipt before expiry consumed afterward, multiple overdue waits on restart, an earlier newly added timer and shutdown without further writes.
- Reject unauthorized, cookie-only, cross-origin, wrong-task, unknown-key and invalid-schema deliveries without mutation. Test exactly 64 KiB and one byte over. Confirm no raw signal value appears in browser-visible JSON, SSE or diagnostics.

## Assumptions & contingencies

The request refers to the next two milestones (task kernel and signals/timers), not the later parallel/connector/model phases. If `gpt-6.2-sol` is not an available task model, request the nearest available GPT 6.2 Sol model, disclose the actual model used and keep the same review/feedback loop; never claim unobserved model use. Existing journal format and stable HTTP endpoints take precedence over a cleaner rewrite.
