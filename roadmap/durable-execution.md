# Durable execution

TukTuk runs a durable root task and its owned children per workflow. A restart resumes the last committed checkpoints, including pending reviews, signal receipts, deadlines and joins.

The [current release](../README.md) supports operator signals, signed bridge callbacks, reviewed local effects and operator-authorized model steps.

## What we take from Pi Durable

[Pi Durable](https://github.com/earendil-works/pi/tree/main/packages/durable) organizes work around conversations. TukTuk starts with a workflow. A conversation can be one part of a run, and a run may never involve a model.

We want Pi Durable’s recovery semantics without taking on its experimental TypeScript runtime. Keep the scheduler independent of provider SDKs, HTTP and the browser. Implement the first version with Go’s standard library and the existing journal.

| Reference | Design choice for TukTuk |
| --- | --- |
| DeepSeek Harness | The server owns execution. The browser operates it. |
| Pi | Keep the agent loop small and composable. |
| Pi Durable | Persist task progress, waits and outcomes before publishing them. |
| Oh My Pi | Keep developer tools optional and extensible. |
| SimpleCode | Express control flow as a workflow rather than a series of prompts. |

## The execution contract

A **run** owns one workflow execution. A **task** is a resumable unit of work within it. A **checkpoint** records the next phase and the data that phase needs. Recovery starts at a committed checkpoint, never at an arbitrary instruction inside a function.

| Task state | What happens next |
| --- | --- |
| Pending | The scheduler can claim the task once its prerequisites are available. |
| Running | A worker executes one phase. After a crash, the action’s recovery contract determines whether the phase can run again. |
| Waiting | A child task outcome satisfies a join condition. |
| Sleeping | A signal arrives or a persisted deadline expires. No worker or dedicated goroutine stays occupied. |
| Reconciling | An external effect has an uncertain outcome. Verify it before deciding whether to retry. |
| Completing | The outcome is known, but owned work must finish or stop before the parent becomes terminal. |
| Terminal | Success, failure or cancellation is final. Late signals cannot reopen the task. |

### Commit related changes together

A parent that starts three children must record all three children and its own wait in one logical commit. Otherwise a crash can leave children without a waiting parent, or a parent waiting for children that never existed.

Start with a versioned batch in one JSONL record per run. Sync it before updating observers. Readers must see either the whole transition or none of it. Preserve the ability to replay existing single-event journals. If a write outcome is uncertain, stop advancing that run until recovery establishes what reached storage.

### Accept signals before the task sleeps

A fast webhook can arrive before the request that triggered it returns. Persist the expected source, task, signal type, schema version and single-use wait key **before dispatch**. Authenticate the sender and validate the payload before accepting delivery.

- Store an early delivery so the task can consume it immediately when it reaches the wait.
- Distinguish durable receipt from consumption. A duplicate must never wake a task twice.
- Store an absolute deadline. Restarting must not extend it. Reject a delivery at or after the deadline even if the timer has not fired yet.
- Serialize delivery, timeout and cancellation against the same state. Record which outcome won. Expired or consumed keys cannot serve another wait.

### Own child tasks explicitly

Record ownership separately from dependencies. Waiting on a task does not grant authority to cancel it. Support `allSettled` to collect every outcome, `failFast` to cancel remaining owned children after a failure, and `any` to resume after the first outcome. An `any` join does not silently abandon the other children.

Propagate cancellation to owned children and finish cleanup from the leaves upward. A parent cannot become terminal while its children are still running. Cancellation does not undo an external write that already succeeded.

## External actions and uncertain outcomes

Suppose Salesforce accepts a case update, but TukTuk crashes before saving the response. The local journal proves that TukTuk intended to send the update. It cannot prove whether Salesforce applied it.

Before dispatch, record the authorized action, destination, request digest, recovery strategy and any idempotency key. On restart, use the strategy declared by the connector and permitted by policy.

| Action class | Recovery rule |
| --- | --- |
| Pure computation | Recompute from pinned inputs. |
| Idempotent write | Retry with the same stored key only while the destination guarantees deduplication. |
| Verifiable write | Query the destination. Record a confirmed success or retry only after confirming the write did not happen. |
| Unsafe or unverifiable write | Stop for human reconciliation. Never infer failure from a missing response. |

A local command ID deduplicates submissions to TukTuk. It does not guarantee exactly-once execution at another service.

## Approval and policy

Pi Durable’s [tool gates](https://github.com/earendil-works/pi/tree/main/packages/durable#hooks) can run again under a changed extension registry. Its documentation also warns that a later hook can rewrite arguments after approval. TukTuk should enforce these rules in the engine rather than relying on hook order:

1. Resolve proposed edits before review. Show the reviewer the exact action, input and destination.
2. Bind the decision to the run, step, approval sequence, action digest and applicable policy version. A material change requires a new review.
3. Recheck current authorization before dispatch, including after a restart. A missing mandatory control blocks the action. Removing a plugin must never turn a pending review into permission.
4. A human approval cannot override a denial. A signal can deliver a decision, but possession of a wait key alone grants no authority.

## Build order and acceptance tests

| Phase | Deliverable | Proof before moving on |
| --- | --- | --- |
| 1. Foundation — delivered | Model-free workflows, journal, CLI and web review | Restart during approval and accept one decision without repeating the branch. |
| 2. Task kernel — delivered | Checkpoints, atomic transitions and restart scheduling | Interrupt a commit. Recover the whole transition or none of it and replay an existing journal. |
| 3. Signals and timers — delivered | Durable waits and absolute deadlines | Deliver before sleep, deliver twice, restart while asleep and race a delivery against expiry. Only one outcome wins. |
| 4. Parallel work — delivered | Ownership, joins and cancellation | Restart during a join. Verify each join policy and child-first cleanup. |
| 5. External effects — delivered for [loopback HTTP](../README.md#send-a-local-effect) | Recovery contracts and operator reconciliation | Kill the worker after receiver acceptance but before local acknowledgement. Do not duplicate the write. |
| 6. Hooks and policy — delivered for [declarative effect gates](plns/MILESTONE-6.md) | Permissioned edits and action-bound review | Change approved arguments or remove a required gate. Neither case may dispatch the original approval. |
| 7. Connectors — delivered for [signed bridge events](plns/MILESTONE-7.md) | Authenticated sources and root callbacks | Route a synthetic case, handle a duplicate webhook after restart and reject an unauthorized sender. |
| 8. Models and agents — [bounded model turns](plns/MILESTONE-8.md) | [ChatGPT plan usage, API keys and local inference](architecture.md#milestone-8-model-access) on root or child tasks | Resume interrupted work under current permissions without repeating completed tools or silently changing the provider, account or billing mode. |
| 9. [Restricted deployment](plns/MILESTONE-9.md) | Profile ceilings, service isolation and release controls | Demonstrate the [required controls](feature-matrix.md#capabilities) on the target system before seeking approval. |
| 10. [Bounded agent loop](plns/MILESTONE-10.md) | Operator-approved, task-local tool use | Complete a calculation across turns. Reject stale consent and invalid tools. Reopen without repeating a provider call. |
| 11. [Coding harness](plns/MILESTONE-11.md) | Grant local models access to staged files and review edits and checks separately | Replay observations without rereading files. Reject stale approvals and never repeat an action after an unconfirmed dispatch. |
| 12. [Agent review and revision](plns/MILESTONE-12.md) | Review final answers and return drafts or workspace proposals with feedback | Restart during review and after revision. Require fresh consent without resetting the budget, publishing a draft or applying a returned action. |
| 13. Foundation audit | Review kernel boundaries and upgrade risks | Prioritize replay compatibility before moving agent behavior out of the kernel. |
| 14. [Replay compatibility](plns/MILESTONE-14.md) | Pin the agent prompt format independently of plan version | Replay archived journals through `make check`, preserve old continuations and refuse unknown versions before scheduling. |
| 15–20. [Foundation plan](plns/FOUNDATION-15-20.md) | Scope authority, bound live work, separate kernel and adapter contracts, page history and qualify the build | Revoke approval before dispatch, exhaust a shared budget across restart, replay old journals, recover a slow subscriber and reject unapproved build inputs. |
| 21–25. [Operational boundaries](plns/FOUNDATION-21-25.md) | Govern outbound data, enforce budgets, compact and restore journals, isolate inspector transforms and version the operator API | Block a changed destination, expire a run without losing intent evidence, restore a run without dispatch, reject ungranted transforms and exercise v1 alongside old clients. |
| 26–28. [Operator console and qualification](plns/FOUNDATION-26-28.md) | Measure the executable, operate runs from a terminal and collect local deployment evidence | Verify recovery after a measured workload, exercise terminal controls through a PTY and reject changes to pinned release inputs. Require separate site approval. |

Use synthetic data throughout development. No phase by itself authorizes classified use.
