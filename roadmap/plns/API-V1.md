# TukTuk HTTP API v1

Use v1 for new local operator clients. `GET /api` on the running server needs no credential and returns a JSON list of supported versions and their base paths:

```json
{"versions":[{"version":"v1","basePath":"/api/v1"}]}
```

Pin `v1` in your client and use the advertised `basePath`. The server does not negotiate API versions through headers or query parameters. An unsupported version returns `404`; it never falls back to another version. Use literal, case-sensitive paths without escapes, dot segments, repeated slashes, or a trailing slash. Send an origin-form target such as `/api/v1/runs?summary=1`, not an absolute URL in the HTTP request line. Malformed API paths return `400` before a command can run.

## Authentication and auditing

Use `Authorization: Bearer <operator code>` for local non-browser clients. The server requires its exact listening `Host`. If you send `Origin`, send exactly one header with the server's HTTP origin. There is no cross-origin access.

A local browser can `POST /api/v1/login` with `{"code":"…"}` and the matching `Origin`. Login returns `204` and an HTTP-only, SameSite=Strict `tuktuk` session cookie scoped to `/api/`. The same session works on versioned and unversioned routes and expires on restart. Cookie-authenticated writes require the matching `Origin`. Model discovery with a cookie also requires `X-TukTuk-Discovery: 1`. Operator signals and [local search](#unversioned-local-search) require a bearer credential, even when a session cookie is present.

Both route families enforce the same profile and grants. Audited actions record an intent and HTTP outcome under the same action name, without recording request bodies, credentials, or run IDs. A missing audit result or HTTP response does not tell you whether a command took effect. Inspect the run and reconcile any external write before retrying. An authentication failure may occur before audit recording begins.

## Routes and bodies

These paths are relative to `/api/v1`. Send JSON objects in request bodies. Unknown or duplicate body fields are rejected. IDs are case-sensitive; use the run and task IDs and sequence numbers returned by the server. The root task ID is the run ID.

| Method and path | Request and successful response |
| --- | --- |
| `POST /login` | `code`; `204` and a session cookie. |
| `GET /plans` | Array of available workflow IDs. |
| `GET /models` | Model-account previews with `account`, `mode`, `identity`, `url`, `models`, `binding`, `status` and optional metadata. Discovery may contact configured providers. |
| `GET /models/accounts` | Bearer only. `accounts` lists permitted ChatGPT labels without discovery. `setup` indicates first-use enrollment is available. |
| `POST /models/connect` | Bearer only. `account`, `setup` (explicitly `true` for first use). Returns newline-delimited JSON: a private browser `url`, then the selected account preview or a non-ready `status`. Close the connection to cancel a pending attempt. |
| `POST /models/custom` | Bearer only. Send `account`, `mode` (`custom`, `custom-responses` or `anthropic`), base `url`, `models` (array of exact IDs) and `key` in a JSON body. `204` adds a private account without discovery. `403` for disabled access, `409` for an existing name or unusable config, `413` for a request or new config over 64 KiB. |
| `POST /models/login` | `account`; `{ "url": "…" }` for completing provider sign-in. |
| `POST /models/logout` | `account`; `204`. |
| `POST /chat` | Bearer only. `account`, `model`, `commandId`, `prompt` (JSON-encoded alternating user and assistant strings ending with a user); optional `tools` and `maxTurns`. [Pins a preview](#pin-and-authorize-a-chat-run) without dispatch. |
| `POST /sessions` | Same preview as `/chat`. Requires `Content-Type: application/json` and `X-TukTuk-Chat: 1`. Supports authenticated same-origin browsers. |
| `GET /sessions` | Page of completed chat checkpoints. Each item has `id`, `created`, `account`, `model`, `title` and `turns`. |
| `GET /sessions/{id}` | A completed chat checkpoint with `messages`, the original `binding` and optional `toolCalls` from this run. No login or model discovery. A missing or unfinished checkpoint returns `404`. |
| `GET /activity` | Page of active tasks. Each item has `id` (run), `taskId`, `planId`, `stepId`, `phase` and `decision`. Use `decisions=1` for reviews only. |
| `GET /runs` | Array of run summaries, newest first. A summary includes `id`, `planId`, `status`, `created` and, when present, `connector`. |
| `POST /runs` | `planId`, `input` (object), `commandId`; returns a run view. |
| `GET /runs/{id}` | Run view, optionally paged with `after` and `limit`. |
| `GET /runs/{id}/events` | Server-sent events; see below. |
| `POST /runs/{id}/decision` | `runId`, `stepId`, `approvalSeq`, `decision` (`approve` or `reject`), `commandId`; returns a run view. Copy the step and sequence from the task's approval. |
| `POST /runs/{id}/review` | `taskId`, `stepId`, `approvalSeq`, `digest`, `policyDigest`, `decision` (`approve`, `reject` or `edit`), `commandId`; include a `body` object only for `edit`. Copy both digests from the active review. Returns a run view. |
| `POST /runs/{id}/model` | `taskId`, `seq`, `binding`, `commandId`; include `maxTurns` for an agent and `workspace` when authorizing workspace use. Use the values in the model review. Returns a run view. |
| `POST /runs/{id}/workspace` | `taskId`, `seq`, `commandId`, `decision` (`approve` or `reject`); returns a run view. |
| `POST /runs/{id}/agent-review` | `taskId`, `seq`, `commandId`, `decision` (`accept`, `reject` or `revise`); include `feedback` only for `revise`. Returns a run view. |
| `POST /runs/{id}/resolve` | `taskId`, `intentSeq`, `resolution` (`applied` or `notApplied`), `commandId`; returns a run view. This records a verified outcome; it does not resend the request. |
| `POST /runs/{id}/cancel` | `taskId`, `commandId`; returns a run view. Cancellation does not undo a prior write. |
| `POST /runs/{id}/signals` | `taskId`, `signal`, `key`, `version` (`1`), `value` (object), `commandId`. Returns `{ "result": "delivered" \| "duplicate", "run": … }`. This body version is independent of the HTTP API version. |

Successful JSON responses use `200` and `Content-Type: application/json`. A success can leave the run pending. Write requests are bounded; invalid JSON or arguments return `400`, and an oversized request body returns `413`. Expect `401` for missing or invalid login credentials, `403` for a forbidden origin or operation, `404` for missing resources and `409` for stale state or a conflicting command. `502` can indicate unconfirmed provider sign-out, `503` unavailable service or audit, and `507` exhausted service resource budgets. Error bodies are plain text; use the HTTP status, not the exact message, as the contract.

`/models/connect` streams `application/x-ndjson`. Its initial `200` is not proof of sign-in. Wait for a valid `ready` account before offering a model, and never log the URL. With first-use consent the server creates a private allowlist from the visible ChatGPT catalog only if no configuration exists. It never replaces existing grants.

`GET /sessions` and `GET /activity` return `{ "items": [], "more": false }` when empty. Use `limit` (1–100, default 30), `offset` (nonnegative, default 0) and `q` (up to 256 UTF-8 bytes). Results are newest first. Search terms can contain private text. Do not log query strings. Refresh from offset zero after changes. An activity item is not an approval: fetch the current run before reviewing or acting.

Use a fresh `commandId` for a new action. Identical previously accepted starts resolve to the same run; identical signals return `duplicate`, even after completion. Other commands may report `409` after a successful commit consumed the targeted decision. If you resend a command, reuse the original ID and body. Do not mint a new ID to retry an uncertain outcome. A `507` can occur during execution: read the run before retrying rather than assuming nothing was committed.

## Pin and authorize a chat run

A chat run pins the conversation up to its last user question. `prompt` is a JSON string containing a JSON array of alternating user and assistant strings; it must end with a user and fit 16 KiB encoded. Omit `tools` and `maxTurns` for one text-only model request. To opt in, send a nonempty `tools` list and `maxTurns` from 2 to 8. For example, send this to `POST /api/v1/chat` with bearer authentication, or to `POST /api/v1/sessions` with the headers above:

```json
{"account":"lab","model":"demo","commandId":"chat-1","prompt":"[\"Use calculate to multiply 123 by 37.\"]","tools":["calculate"],"maxTurns":4}
```

The bundled clients start with tools on for a fresh model selection, but the wire default is still text-only. The clients offer `calculate`, `text_stats`, `find_path` if the account preview has `localFind: true`, then the allowed staged read tools in grant order. Use `workspaces[model]` on the ready account preview for a local grant's ID, paths and tool list. Never derive access from a previous run or the prompt. Review the exact account, model, binding, prompt, ordered tools, granted paths and maximum inference requests before authorizing. The bundled clients preview up to four requests.

Verify a fresh preview: `task.model.prompt` must equal the original encoded prompt byte for byte. A native chat run has `task.model.agent.turn: 1`, empty history (possibly omitted), and exactly the requested `maxTurns` and ordered `tools`. There must be no authorized workspace yet. Submit `taskId`, the preview's `task.model.seq` as `seq`, the selected account's `binding` and a fresh `commandId` to `POST /api/v1/runs/{id}/model`. For tools, send the pinned total `maxTurns`; send the reviewed `workspace` grant ID only when staged tools are included. Pinning the preview alone calls no model and grants no workspace access.

Each committed request intent spends an attempt, even if no reply arrives. The model can finish early; otherwise it can select one native tool per attempt until the last, which accepts text only. A budget of four allows at most three tools and four inference requests. This is not a token or currency limit. Tools can neither change the binding nor widen a grant. The server rechecks authority before dispatch. Unsupported, unsolicited or malformed calls do not execute. There is no automatic retry, provider fallback or execution of printed JSON or slash commands. Non-chat `agent` steps keep their [existing text protocol](../../README.md#run-a-bounded-agent).

| Native tool | Arguments | Authority and result |
| --- | --- | --- |
| `calculate`, `text_stats` | `{"input":"…"}` | Bounded integer arithmetic or text counts. |
| `find` | `{"pattern":"**/*.go"}` | Relative path glob against staged grant entries only. Supports `*`, `?`, character classes and `**` as a path segment. A bare pattern matches basenames at any depth; a trailing `/` matches only ancestor directories of granted files. Patterns are limited to 512 bytes. No host walk. |
| `ls` | `{"path":"."}` | Lists immediate entries under a staged directory, derived only from granted paths. Use `.` at the root. |
| `read`, `read_file`, `go_diagnostics` | `{"path":"add.go"}` | Granted relative path. Returns bounded text or Go syntax diagnostics. Each name requires its own grant. |
| `grep` | `{"pattern":"^func "}` | Go regular expression matched against lines in granted staged files. |
| `search` | `{"query":"synthetic text"}` | Literal text search across granted staged files. Returns paths, line numbers and matching lines. |
| `find_path` | `{"kind":"file","name":"gummy.py"}` | [Pauses for operator review](#decide-a-chat-lookup). The model receives a fixed status or one explicitly shared file result. The model cannot supply a path, scope or sharing decision. |

Staged reads require the exact local model's workspace grant and have [workspace limits](../../README.md#workspace-limits-and-trust), including at most 32 files and 4,096 result bytes. Compute and staged observations can appear in plaintext in the journal and are eligible for transmission to the same provider during the run, subject to inspection. Chat cannot request edits, checks or arbitrary execution.

For live text, add `?summary=1&stream=1` to `POST /api/v1/runs/{id}/model`. Check the response type. Providers without deltas and replays can return the ordinary JSON view. `application/x-ndjson` can deliver provisional `{"delta":"..."}` and committed `{"tool":{...}}` records before a terminal `{"view":...}` or `{"error":"..."}`. A `tool` record contains one observation; clear provisional text at this boundary and reconcile tool rows with the terminal view. A terminal view may still be waiting for a Find decision. Only recorded task output is the final reply; never interpret a delta as action or authorization. A disconnected stream, terminal error or missing view leaves the outcome unconfirmed. Inspect the run; a disconnect does not cancel an accepted command.

Completed calls appear in `task.toolCalls` (and in the corresponding entry in `tasks`) and in the completed checkpoint's `toolCalls`. An observation has `tool`, `input`, `result` and a provider `callId` (1–128 bytes, ASCII letters, digits, `_`, `-`, `.` or `:`). `input` is the selected scalar argument, except that `find_path` stores the JSON-encoded kind and name. Display these records as literal tool rows, separate from `messages`, before the final assistant message. A checkpoint exposes the tool calls of its run only. Do not insert observations into the next encoded prompt.

Each completed chat run is a checkpoint, not an open provider connection. To branch, copy only complete message pairs through the chosen turn, append the next user message and pin a new run. Match the original account, model and binding before continuing. A saved binding is not a grant.

## Run views and event cursors

A run view includes its summary, `task` (the root), `tasks`, `events`, and `lastSeq` (the highest committed sequence). Tasks include `id`, `state`, `stepId`, `phase` and applicable review, ownership and result fields. The top-level `approval` mirrors the root approval when present. `modelAttemptsRemaining` and `outputTokensRemaining`, when present, describe remaining run budgets, not provider billing. `executionDeadline`, when present, is the absolute timestamp that bounds execution across restarts. A committed deadline stop appears as a `task.transition` event with `payload.kind` of `task.completing` and `payload.expiredAt` set to the time the stop was recorded. This does not establish the outcome of an external write already in flight.

- An unpaged snapshot returns the full event history. For long runs use `GET /api/v1/runs/{id}?after=0&limit=64`. `limit` is 1–128 (default 128 for paged reads). Use the last event you received as the next `after`, not `lastSeq` unless you reached it. Run commands that return a view accept `?summary=1` to leave `events` empty without omitting current state.
- Open `GET /api/v1/runs/{id}/events?after=N` to stream `text/event-stream` after sequence `N`. The server uses the greater of `after` and `Last-Event-ID` (nonnegative integers). A full stream sends one `id: <seq>` and one `data: <JSON event>` per committed event. The stream closes after draining a terminal run or on disconnect. Reconnect from the last event you applied; disconnecting does not stop the run.
- `?notify=1` sends one `data: {}` notification without an ID when new events are available. Fetch and apply the next page separately. If a terminal run is already caught up, notification mode returns `204` to stop reconnects.
- Events expose `seq`, `type`, `payload`, `prevHash` and `hash`. Payloads vary by event type and journal generation. Signal receipts expose metadata and a digest, not the delivered value; use the protected journal, not projected HTTP payloads, to verify the stored hash chain.

## Version policy and migration

Within v1, existing documented methods, request fields, HTTP statuses and cursor meanings remain compatible. A release may add endpoints, optional request fields that leave existing calls unchanged, response fields and event variants. Ignore unrecognized response fields and display unknown event or status values without interpreting them as permission to act. Check availability before sending new optional request fields to an older server; its request decoder rejects unknown fields. A breaking change needs a new published version and migration guidance, not new semantics behind `/api/v1`.

Existing CLI and browser clients keep their unversioned paths. To migrate another client, discover v1, change the route prefix, and keep the same credentials, bodies, command IDs and event cursors. UI routes (including layout, cards and local search under `/api/ui/*`), packages (`/api/plugins/*`) and signed delivery (`/hooks/{source}`) remain unversioned and are not v1 aliases. Changing API paths does not migrate journals, workflows, packages, or signed deliveries.

Both clients use the same unversioned card endpoints. `GET /api/ui/widgets` returns the current display cards. `GET /api/ui/events` sends `ui.updated` on connection and on changes. Refetch widgets after each notification. Locked profiles return no cards and `204` for the event stream.

Management under `/api/plugins` requires a bearer credential. `GET /cards` lists packages. `GET /{id}/preview` returns a package’s state, permissions, text and revision. `POST /preview` accepts archive bytes for inspection without installation. `POST /import` stages an archive inactive. `GET /{id}/export` returns an enabled card’s archive. Send the reviewed revision in `X-TukTuk-Revision` to `POST /{id}/enable`, `/disable`, `/update` or `/remove`. Update takes replacement archive bytes; the other actions need no body. A stale review returns `409`. The original CLI can still enable a staged v1 card by ID without a revision. Transform grants remain offline.

`GET /api/plugins/builtins` lists the local modules with separate `installed` and `enabled` states. Send `{"action":"install","name":"oh-my-tuktuk/minimal"}` to `POST /api/plugins/builtins/distribution` to select a [bundle or individual module](../../README.md#install-oh-my-tuktuk-modules). `update` reconciles the selection with the running build. `remove` revokes all selected grants, including shared bundle members. None of these actions downloads code.

Use the exact catalog ID in `POST /api/plugins/builtins/{id}/permission` with `enabled` and the reviewed `permission`. Open the module with `{"op":"open"}` at `POST /api/plugins/builtins/{id}/run`. Use only actions returned by the current page. Never retry a change after a connection failure without inspecting its outcome. These routes require the operator bearer and are unavailable in locked profiles.

The workspace uses `POST /api/ui/deliver/{source}` with operator authentication **and** the same source signature, timestamp and exact event bytes as [the bridge protocol](../../README.md#bridge-protocol). It shares delivery IDs with `/hooks/{source}`. The bridge route still rejects browser credentials and `Origin`.

## Unversioned local search

`POST /api/ui/find` accepts a direct lookup or a decision on a pending chat lookup. `POST /api/ui/find/review` prepares an optional file-sharing review without advancing the run. Both routes require `Authorization: Bearer <operator code>`; a browser cookie alone is not enough. Prompt the browser operator for the code on each submission and clear it immediately; do not remember it in browser state or storage. Never preselect a scope or infer it from a prompt. Keep credentials out of URLs, request bodies and transcripts.

### Direct operator lookup

A client opens direct review only for an explicit operator command such as `/find folder gummy`. Review the kind and name and choose **Home** or **Machine**, or dismiss the review. A direct lookup creates no run and makes no provider call. Local scans are available when `TUKTUK_PROFILE` is unset or `connected`. The `restricted` and `air-gapped` profiles deny scans and omit `find_path` from provider schemas.

Send a JSON object such as `{"kind":"folder","name":"gummy","scope":"machine"}`. `kind` is `folder`, `file` (regular files) or `any`. `name` is one printable UTF-8 base name of at most 255 bytes, with no `/` or surrounding whitespace; `.` and `..` are not names. Matching is case-insensitive and literal, with no wildcard expansion. `scope` is `home` (the server user’s home directory, not `TUKTUK_HOME`) or `machine` (from `/`, excluding `/proc`, `/sys`, `/dev` and `/run`). The search respects filesystem permissions, skips symlink entries and does not read file contents.

Success returns `200` with `{"text":"…"}`. Display it as plain text with control characters escaped, not as Markdown. Results can be partial due to skipped directories or the limits of 45 seconds, 10 million entries and 20 exact matches. Do not treat no matches as proof of absence. To stop a direct lookup, abort the HTTP request and discard any late response.

The clients keep up to eight recent local searches inline, in memory only. Clear them when starting a new chat, branching, resuming or switching conversations or model/account targets, but not when selecting the first model. Direct request text, review data and results never enter model prompts, saved chat history, sessions, runs or workflows.

Expect `400` for invalid JSON or arguments, `401` without a valid bearer, `403` for blocked scans, `413` for a body over 2 KiB, `429` if another lookup is running, and `503` if the server cannot determine its home directory for a direct home search. The audit records the `local.find` action and HTTP outcome, not the search body or results.

### Decide a chat lookup

When `task.phase` is `find`, render the pending `task.model.agent.find` observation as a review. Show the exact kind and name from its JSON-encoded `input`. Read the sequence from `task.model.seq`, not `lastSeq`. A pending review survives disconnect and restart; fetching it does not scan. Use the [file-sharing review](#review-and-share-one-file) if supported, or submit the original scope decision to `POST /api/ui/find`:

```json
{"runId":"run-id","taskId":"task-id","seq":7,"commandId":"find-1","scope":"home"}
```

Copy the actual run and task IDs and review sequence. The original scopes are `home`, `machine` and `reject`; do not include `token` with these scopes. Do not send a name, kind or root; the server resolves the pinned call. `reject` declines without scanning and can clear a pending review even in a locked deployment. To stop the entire run instead, use the existing cancel command. Closing the review is not a decision.

The response is ordinary JSON `{ "text": "…", "view": … }`; `?summary=1` omits historical events from the view. The decision can continue inference within the original budget. Its recorded observation is a fixed non-disclosing status: privately shown to the operator, declined or incomplete. The journal retains the decision enum for command deduplication, not the resolved root, match paths or match counts. None of these data reach the model. The first response can include partial private text on an incomplete scan; a rejection, identical replay or scan without usable output returns empty text. A replay returns the current view without rescanning or dispatching inference. Stale or conflicting decisions return `409`.

A deployment profile that blocks scanning rejects approval and leaves the review pending. After recording an approval, the server checks the live account binding before scanning. A changed binding before or during a scan prevents scanning or suppresses disclosure and records an incomplete result. Inference does not resume without fresh consent under the original binding.

Keep any returned text only in client memory; do not log it, save it or place it in a model prompt. After an interrupted response, inspect the run instead of resubmitting to recover matches. A restart never reruns an accepted scan; if execution was interrupted, review the recorded outcome and authorize any remaining inference separately.

### Review and share one file

When `localFind` is available, account discovery can return `fileSharing`, a map keyed by available model ID. The [account’s `file_sharing` setting](../../README.md#set-file-sharing-approvals) sets the effective mode: `ask` by default, `selected` or `private`. For a `file` or `any` proposal with mode `ask` or `selected`, offer the review flow. For a `folder` proposal, `private` mode or a missing model key (including older servers), use the original scope decision. This metadata is a presentation hint, not an authorization; the server rechecks the live deployment, binding and mode.

1. After the operator chooses a scope, `POST /api/ui/find/review` with `{"runId":"run-id","taskId":"task-id","seq":7,"scope":"home"}` (or `machine`). The server scans using the query pinned to the pending call, without reading file contents or advancing the run. The response is `{ "text": "…", "ticket": "…", "mode": "ask", "files": [{"path": "…", "token": "…"}] }`. `mode` is `ask` or `selected`. `files` lists only exact eligible file matches shown in the private search output; there can be no eligible file even when `text` lists matches. `ticket` permits finishing privately, including on no match.
2. In `ask` mode, after the operator chooses an exact path, `POST /api/ui/find/review` with `{"runId":"run-id","taskId":"task-id","seq":7,"token":"file-token"}`. The response `{ "result": "…", "token": "…" }` contains the exact immutable bounded result and a new snapshot token. Show the entire result with the account, model and plaintext journal warning before asking for consent. In `selected` mode, show an explicit share action for the chosen path rather than previewing it.
3. To finish, `POST /api/ui/find` with `{"runId":"run-id","taskId":"task-id","seq":7,"commandId":"find-2","scope":"share","token":"…"}`. Use the snapshot token in `ask` mode or the selected file token in `selected` mode. For `scope: "private"`, use the original scan's `ticket` instead. Reject using the original `reject` decision. The share and private response uses `{ "text": "", "view": … }`; retain the earlier private text locally. The run can resume inference only within the budget already authorized.

Keep paths, private result text, tickets and preview tokens only in client memory. Render paths and excerpts as literal text with unsafe controls escaped, not as Markdown or HTML. Do not log them or add them to a conversation prompt. The review rejects unknown or mixed fields and is bound to the pending task, sequence, scope and account binding. Review tokens expire after five minutes and are held in memory; the server retains up to 64 active reviews. A fresh scan replaces the earlier review for that target, and a new preview replaces the earlier snapshot. On expiry or restart, prepare a fresh review only if the task is still pending.

Expect `400` for malformed input, `401` without a valid bearer, `403` for blocked sharing or deployment, and `409` for an invalid or stale token, conflicting decision or unreadable or ineligible file. Scan limits remain those of [direct lookup](#direct-operator-lookup). An unchanged retry cannot scan, disclose or dispatch a second time. Inspect the run after losing a final response; repeat an uncertain command only with its original ID and body.

Clients should treat the approved result as opaque text. TukTuk validates the whole source file (nonempty, up to 256 KiB) before clipping it to a result of at most 8,192 bytes, including its label and any truncation notice. The server commits the result before continuing and correlates it using the original native call ID and arguments. The approved result can be read back in tool history and may go to the bound provider; account and governance checks still apply. No selected path, match list, unapproved preview or review token is added to the journal or provider request. A path written in the file itself is part of its text. Replay uses the recorded result and never opens the file again.

## Verify an upgrade and retain a rollback pair

1. Stop intake and the old service. Check unresolved external writes with their receivers. Save the exact old executable, launch configuration and a complete stopped-home backup together. Keep private modes and protect all copies. Save the old binary's `tuktuk audit checkpoint` separately from the backed-up home. Use `TUKTUK_HOME` to select the correct home for each command.
2. Verify the backup against an independently stored digest or backup inventory. With the service stopped, run the old binary's `tuktuk audit verify < trusted-checkpoint.json` against the backup. Restore a separate disposable copy and repeat the audit check with the candidate binary. Run the candidate's `tuktuk storage verify` on that stopped copy to check journal integrity and replay without starting a server. Never run a rehearsal on the only backup.
3. Start the candidate on the disposable copy, isolated from real receivers and model providers. Startup validates journals before resuming work, but successful startup can otherwise dispatch pending work. Confirm representative pending and terminal runs, compare their committed histories and deduplication behavior, and check that the expected inspector packages still load or import as inactive. Exercise the historical journal and v1 package tests with pinned fixtures unchanged. Qualify the executable with the [offline release procedure](../../release/README.md). Investigate any failed validation rather than rewriting history.
4. If you must roll back, stop the new service and preserve its current home and audit evidence separately. Restore the verified pre-upgrade home with the exact matching old executable and configuration. Do not point an older binary at journals written by a newer one. Verify the restored audit anchor and reconcile all post-backup activity with outside systems before reopening intake; restoring a home cannot undo external effects or retain newer command receipts.

To stop new sharing without a binary rollback, set the model's `file_sharing` mode to `private`, or turn chat tools off for text-only requests. Cancel any pending run you do not intend to finish. Neither option removes approved text from existing journals or recalls a request sent to a provider.
