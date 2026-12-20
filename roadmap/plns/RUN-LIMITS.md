# Run limits

Set `maxOutputTokens` and `maxExecutionSeconds` at the top level of a version 1 workflow to limit each new run. Both fields are optional positive integers; omit a field to leave that limit unset. A run keeps the limits from its recorded plan, even if you edit the workflow or restart the service.

```json
{
  "version": 1,
  "id": "draft",
  "start": "ask",
  "maxOutputTokens": 6000,
  "maxExecutionSeconds": 300,
  "steps": [
    {"id": "ask", "type": "model", "account": "lab", "model": "demo", "prompt": "Draft a status update.", "next": "done"},
    {"id": "done", "type": "end"}
  ]
}
```

## Output token budget

All model steps and agent turns, including parallel children, share the run's budget. Each committed inference intent reserves up to 4,096 output tokens. With the example budget, the first request is capped at 4,096 tokens and the second at 1,904. A short answer, a dropped response or a restart does not refund the reservation. Repeating the same command does not reserve again; authorizing a new attempt does. The model attempt limit still applies.

For a capped run, the provider must support a per-request output cap. The ChatGPT adapter cannot send that cap and will reject the call before inference. A provider can still reject the requested value. The budget measures reservations, not actual output or charges; use the provider's records for billing.

Run views report `outputTokensRemaining` for capped runs, including zero when exhausted. `modelAttemptsRemaining` reflects how many additional attempts fit under both limits. Exhaustion prevents further inference and draft revisions, but you can still accept an existing final draft.

## Execution deadline

The clock starts at recorded run creation. Time spent waiting for a work slot, approval, review, signal or service restart counts toward the limit. The run view reports the absolute `executionDeadline` when set.

At expiry, the service stops admitting new work for the run and cancels queued and active work. Cancellation cannot establish whether an external write already took effect. If the run remains pending for reconciliation, check the receiver and resolve the recorded intent before the run can settle.
