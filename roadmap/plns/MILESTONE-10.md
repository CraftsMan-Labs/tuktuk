# Milestone 10 — Bounded agent loop

Add an opt-in `agent` step to the acyclic workflow. The loop is local to one task, not a graph back edge. Leave existing `model` turns unchanged.

1. **Plan and protocol.** Require `id,type,account,model,prompt,tools,maxTurns,next`. Allow 2–8 turns and an explicit nonempty subset of `calculate` and `text_stats`. Both are pure, bounded Go functions. The model chooses a single tool or finishes with text. Never execute arbitrary code or grant file, network, effect or sibling access.
2. **Runtime.** One operator confirmation authorizes up to the displayed turn limit against one exact account binding. Recheck grants and inspect the entire assembled prompt each turn. Record each model intent before sending, then commit the reply and deterministic observation before continuing. Reject malformed or ungranted tool requests. Stop at the budget, cancellation or failure. Do not repeat work automatically after restart; require explicit continuation and warn on uncertain requests.
3. **Operator.** Use the existing model endpoint and confirmation flow. Show tools, total budget, current turn, exact input, observations and final answer in the CLI and browser. Treat all text as untrusted. Do not store hidden reasoning.
4. **Join.** Review each worker’s changes and return corrections. Exercise a counting local provider through the real operator flow, including replay, malformed output, exhaustion and denied requests. Verify the race-sensitive packages, UI, static build and dependency inventory. No paid calls.

## Native chat follow-on

The [foundation freeze decision](../decision.md#native-tools-in-chat) reuses this step for native chat tools. Preserve the non-chat JSON protocol and old replay fixtures. A tool-enabled chat pins the original message array, tools and budget, and sends structured calls and correlated results through the provider adapter. It accepts one tool per attempt and requires text on the last. The bundled clients default to previewing up to four requests, with a text-only toggle; the API still requires an explicit list and budget for tools. No text, including a printed `/find`, dispatches a tool. See the [chat API](API-V1.md#pin-and-authorize-a-chat-run) for the wire contract.
