# Milestone 6: action-bound review

Prove that the receiver can only get the bytes reviewed for this exact action. Use trusted, declarative hooks in the private `effects.json`, not plugin code. Keep the single operator, Go standard library, v1 workflows, ordinary approvals and milestone 5 journals. No model, cloud endpoint, role system or arbitrary script execution.

## 1. Define the gate

An existing effect grant can add `"gate":{"version":"v1","allowEdit":true,"hooks":[{"type":"set","field":"queue","value":"support"},{"type":"denyIf","field":"blocked","equals":true},{"type":"review"}]}`. Grant applies to every workflow using that action. Ungated grants retain their existing behavior. Gate version is a valid ID. Require explicit boolean allowEdit and 1–16 ordered hooks ending in exactly one mandatory review. Set writes a top-level field; denyIf rejects a matching scalar (including explicit null, not absence); review freezes the final proposal. Forbid unknown or irrelevant fields, non-scalar hook operands, invalid field IDs, duplicate keys and oversize results. Reapply all hooks on replacement input. A human cannot remove mandatory edits or override a denial. Use deterministic JSON object ordering, preserve numbers without float conversion. Changes in target, gate contents or version invalidate prior approval.

`internal/effect` owns `LoadGrants(root *os.Root) (Registry, map[string]Gate,error)` using the existing strict reader; keep `Load` for current callers. `Gate` has Version string, AllowEdit bool, Hooks []Hook and `Valid() bool`; `Gate.Apply(body jsontext.Value) (jsontext.Value,error)` returns final compact bytes or error. `Gate.Digest() string` returns lowercase SHA-256 over canonical gate JSON. Journal uses identical gate schema. `internal/policy` grants `effect:review` and `effect:edit` separately.

## 2. Journal and enforce

Park each gated task at `waiting/review` with a pending run status. Do not expose a generic approval. `Task.Review` contains `{stepId,approvalSeq,action,target,body,digest,policyVersion,policyDigest,allowEdit}`. The body is an exact compact JSON **string** so browser review never rounds numbers. The lowercase SHA-256 digest binds the run, task, step, proposal sequence, action, target and exact body. `policyDigest` covers all rules, including the version and edit permission.

| Transition | Committed evidence and result |
| --- | --- |
| `review.requested` | Record the gate and proposal. Use the event sequence as `approvalSeq`. |
| `review.edited` | Record the old sequence, actor, command ID, replacement and new proposal. Stay parked until a separate decision. A forbidden edit leaves the original review unchanged. |
| `review.invalidated` | Record the changed gate and new proposal. Discard the edited input if edit permission was removed. |
| `review.decided` | Bind actor, command ID and decision to the proposal. Reject stops the task; approve returns to execution for reauthorization. |
| `effect.intent` | Reference the approved sequence. Check current grants again after sync, immediately before dispatch. Use the exact reviewed bytes for dispatch and recovery. |

Validate historical evidence against recorded gates, not current grants. Preserve cancellation, joins, signal receipts and timers. A decision can commit only once. A denied action fails without dispatch.

Recheck current grants on decision, before intent and recovery I/O. Reload from disk at authorization boundaries, not from workflow or browser. Missing gate or grant on previously reviewed work denies. A changed valid gate/target must demand a new review; stale requests return conflict. On reopen inspect pending reviews and approved work before advancing. Never resend an unmatched intent under different policy: require reconciliation, including pre-gate intents when a gate was added. Validate all journals before network I/O. Never treat a signal, resolve or generic approval as review authority. Gate removal on a fresh run intentionally restores an ungated grant; revoke the grant to deny all runs. Install configuration by atomic replacement; a committed dispatch claim may already be in flight.

## 3. Clients

`Engine.Review(actor, id string, c ReviewRequest) (View, error)` handles authenticated `POST /api/runs/{id}/review` requests. Require `{taskId,stepId,approvalSeq,digest,policyDigest,decision,commandId,body?}`. Only `edit` takes a raw JSON object up to 64 KiB; allow 2048 additional bytes for the envelope. Return 403 for forbidden, 409 for stale and 400 for invalid requests.

Use [`inspect-review` and `review`](../../README.md#require-review-before-sending) to inspect and decide a specific sequence. Never silently substitute a newer review. The browser must show the exact evidence, keep review distinct from reconciliation and preserve drafts across unrelated updates. Retire stale controls when the binding changes.

## 4. Acceptance

Test hook order, strict variants, numeric fidelity, missing gates, changed targets and same-version policy edits, forged/stale decisions, expiry of old approvals after edit, denied edits, parallel cancellation, crash after approval and after intent, and recovery of earlier journals. Use counting loopback receivers. Run focused checks per slice, then Go suite, race checks, TypeScript check/build, binary and module inventory, CLI and desktop/mobile browser smoke. Document behavior and security limits. Milestone 7 owns general connectors; deployment isolation remains mandatory before classified use.
