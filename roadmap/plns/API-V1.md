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
| `POST /chat` | Bearer only. `account`, `model`, `commandId`, `prompt` (JSON-encoded alternating user and assistant strings ending with a user). Pins one chat run without dispatch. |
| `POST /sessions` | Same preview as `/chat`. Requires `Content-Type: application/json` and `X-TukTuk-Chat: 1`. Supports authenticated same-origin browsers. |
| `GET /sessions` | Page of completed chat checkpoints. Each item has `id`, `created`, `account`, `model`, `title` and `turns`. |
| `GET /sessions/{id}` | A completed chat checkpoint with `messages` and the original `binding`. No login or model discovery. A missing or unfinished checkpoint returns `404`. |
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

Each completed chat run is a checkpoint, not an open provider connection. To branch, copy only complete message pairs through the chosen turn, append the next user message and pin a new run. Match the original account, model and binding before continuing. The encoded prompt must fit 16 KiB. Never treat a saved binding as a grant.

For a live reply, add `?summary=1&stream=1` to `POST /runs/{id}/model`. Check the response type. Providers without deltas and replays return the ordinary JSON view. `application/x-ndjson` delivers provisional `{"delta":"..."}` records followed by a terminal `{"view":...}` or `{"error":"..."}`. Only the completed view's recorded task output is a reply. A disconnected stream, terminal error or missing view leaves the outcome unconfirmed. Inspect the run before retrying. A disconnect does not cancel an accepted command.

Ordinary chat authorizes one model request. In deployments that allow local search, TukTuk may offer a compatible provider the `find_path` function (`kind` and `name` only) for lookup-related prompts. A valid completed call is recorded as a `/find` proposal, not executed. Never act on streaming deltas. The terminal and browser handle direct `/find [folder|file|any] NAME` and clear requests such as “find the folder called gummy in this machine” locally, without starting a chat run. See [local search](#unversioned-local-search) for the separate approval and request.

Use a fresh `commandId` for a new action. Identical previously accepted starts resolve to the same run; identical signals return `duplicate`, even after completion. Other commands may report `409` after a successful commit consumed the targeted decision. If you resend a command, reuse the original ID and body. Do not mint a new ID to retry an uncertain outcome. A `507` can occur during execution: read the run before retrying rather than assuming nothing was committed.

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

`POST /api/ui/find` runs one read-only lookup on the Linux server. It requires `Authorization: Bearer <operator code>`; a browser cookie alone is not enough. Before sending the request, show the exact kind and name and require the operator to choose **Home** or **Machine**, or cancel. Do not infer a scope from the prompt or accept one from a model. Never include the operator code in a prompt.

Local search is available when `TUKTUK_PROFILE` is unset or `connected`. The `restricted` and `air-gapped` profiles deny the endpoint and do not expose the `find_path` schema to providers.

Send a JSON object such as `{"kind":"folder","name":"gummy","scope":"machine"}`. `kind` is `folder`, `file` (regular files) or `any`. `name` is one printable UTF-8 base name of at most 255 bytes, with no `/` or surrounding whitespace; `.` and `..` are not names. Matching is case-insensitive and literal, with no wildcard expansion. `scope` is `home` (the server user’s home directory, not `TUKTUK_HOME`) or `machine` (from `/`, excluding `/proc`, `/sys`, `/dev` and `/run`). The search respects filesystem permissions, skips symlink entries and does not read file contents.

Success returns `200` with `{"text":"…"}` for display to the local operator. Results can be partial due to skipped directories or the limits of 45 seconds, 10 million entries and 20 exact matches. Do not treat no matches as proof of absence. A lookup creates no run, adds no results or paths to chat history and makes no provider call or follow-up model request. Keep `text` out of subsequent model prompts.

Expect `400` for invalid JSON or arguments, `401` without a valid bearer, `403` in `restricted` or `air-gapped` profiles, `413` for a body over 2 KiB, `429` if another lookup is running, and `503` if the server cannot determine its home directory for a home search. The audit records the `local.find` action and HTTP outcome, not the search body or results.

## Verify an upgrade and retain a rollback pair

1. Stop intake and the old service. Check unresolved external writes with their receivers. Save the exact old executable, launch configuration and a complete stopped-home backup together. Keep private modes and protect all copies. Save the old binary's `tuktuk audit checkpoint` separately from the backed-up home. Use `TUKTUK_HOME` to select the correct home for each command.
2. Verify the backup against an independently stored digest or backup inventory. With the service stopped, run the old binary's `tuktuk audit verify < trusted-checkpoint.json` against the backup. Restore a separate disposable copy and repeat the audit check with the candidate binary. Run the candidate's `tuktuk storage verify` on that stopped copy to check journal integrity and replay without starting a server. Never run a rehearsal on the only backup.
3. Start the candidate on the disposable copy, isolated from real receivers and model providers. Startup validates journals before resuming work, but successful startup can otherwise dispatch pending work. Confirm representative pending and terminal runs, compare their committed histories and deduplication behavior, and check that the expected inspector packages still load or import as inactive. Exercise the historical journal and v1 package tests with pinned fixtures unchanged. Qualify the executable with the [offline release procedure](../../release/README.md). Investigate any failed validation rather than rewriting history.
4. If you must roll back, stop the new service and preserve its current home and audit evidence separately. Restore the verified pre-upgrade home with the exact matching old executable and configuration. Do not point an older binary at journals written by a newer one. Verify the restored audit anchor and reconcile all post-backup activity with outside systems before reopening intake; restoring a home cannot undo external effects or retain newer command receipts.
