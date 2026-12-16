# Milestone 12 — Resume an agent with review feedback

An operator can return a proposed workspace action for revision without applying it. A workflow author can also require review of each final answer before the next step runs. Feedback never authorizes another request.

## Execution order

1. **Protocol and policy.** Add optional `reviewFinal: true` to version 1 `agent` steps. Omission keeps automatic completion. Keep prompts and replay unchanged for existing runs. Retain each returned answer or unexecuted tool request and the operator’s feedback in task-local history. Inspect raw feedback, draft text, decoded edit fields and the assembled prompt before provider contact. Feedback is data, never a callable tool or a grant.
2. **Engine.** Park a reviewable answer in `answer` without publishing task output. Only acceptance advances the workflow. Rejection ends the task. Allow revision at `answer` or `workspace` only with turns left. Reject revisions whose next prompt exceeds 16 KiB. Commit one decision against the exact task and sequence. Rebuild command deduplication on restart. Return to `model` for explicit authorization with the same binding, workspace, tools and remaining budget. Never reopen a terminal task.
3. **Operator API and CLI.** Add audited `POST /api/runs/{id}/agent-review` with `{taskId,seq,commandId,decision,feedback?}`. Use `accept` or `reject` for answers, `revise` with nonblank UTF-8 feedback (1–2048 bytes, no NUL) for either review. Add `tuktuk agent-review <run-id> <task-id> <seq> accept|reject|revise [feedback-file]`. Show the target and exact contents before confirming. Keep feedback out of arguments, errors and routine audit logs. The private journal retains it in plaintext.
4. **Console.** Show the draft, destination, remaining budget and review history. Offer revision on workspace proposals without weakening existing approval. Preserve typed feedback across unrelated updates. Bind retries to the same review, command and text. Render all text literally. Never imply that a returned action ran.
5. **Integration.** Review each workstream, return defects for correction and exercise both clients against a counting synthetic local provider. Check restart before and after revision, duplicate and competing commands, rejection, final-turn limits, oversized prompts, raw inspection, task isolation, cancellation and unchanged legacy behavior. Run focused Go race tests, TypeScript checks, web and static builds and inspect the module list.

## Boundary

One authenticated local operator. No automatic continuation after feedback, cross-task messages, extra budget, new dependency or live cloud calls. Review cannot undo an earlier approved action. Use synthetic data only.
