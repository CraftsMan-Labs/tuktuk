# TukTuk

Run a JSON workflow from the terminal, review it in the browser and resume it after a server restart. The Linux executable includes the server, CLI and web assets. No Pi, Node.js, model or external service is required at runtime.

**Use synthetic data.** The local journal stores the workflow, full input and signal values in plaintext for its lifetime. This release does not provide worker isolation, model access controls, PII screening, authenticated audit or approval for classified use.

## Build and start

On Linux, use Go 1.27, Node.js 22.19 or newer, npm and Make. From the project root:

```sh
npm ci --ignore-scripts
make
./tuktuk serve
```

`make` runs `npm run build:web` before `go build ./cmd/tuktuk`. Build the web assets before `go test ./...` too. The compiler is pinned in the npm lockfile. The Go module uses only the standard library.

The server binds a random port on `127.0.0.1`. It creates `~/.tuktuk` with mode `0700`. An existing home must be private, owned by you and free of symlinks. To isolate an installation, set `TUKTUK_HOME` to the same absolute path in every terminal. Only one server can hold that home at a time.

In a second terminal, run `./tuktuk web`. Open the printed URL and enter the login code. Treat the code as a credential: it also authorizes CLI operations. Never put it in a URL. The server issues an in-memory browser session. After a restart, run `./tuktuk web` again for the new URL and code.

## Route a synthetic case

In the second terminal, create a workflow and submit a case:

```sh
umask 077
home=${TUKTUK_HOME:-"$HOME/.tuktuk"}
cat > "$home/workflows/case-routing.json" <<'JSON'
{
  "version": 1,
  "id": "case-routing",
  "start": "priority",
  "steps": [
    {"id":"priority","type":"branch","field":"priority","equals":"high","onTrue":"review","onFalse":"resolved"},
    {"id":"review","type":"approval","prompt":"Approve this synthetic case?","onApprove":"resolved"},
    {"id":"resolved","type":"end"}
  ]
}
JSON
printf '%s\n' '{"priority":"high","case":"SUP-1042"}' > "$home/case.json"
./tuktuk run case-routing "$home/case.json"
```

Select the run in the browser. Inspect its pinned workflow and input, then choose **Approve** or **Reject**. Alternatively, copy the run's `id` and `approval.approvalSeq` from the CLI output. The active `approval` also contains `stepId` and `prompt`. Use the original request sequence even if later events arrive. For this plan the sequence is `3`:

```sh
./tuktuk decide <run-id> 3 approve
```

Approval advances to `resolved`. Rejection ends the run. Neither action sends anything to a case system. Closing the page leaves the decision pending. A stale or repeated decision returns HTTP 409.

Choose **New run** and submit `{"priority":"low"}` for direct completion or `{}` for a failed run. A missing field differs from JSON `null`. Branches compare a top-level input field to a scalar without type coercion.

Plans must fit in 256 KiB and contain 1–64 reachable steps, no cycles and a reachable end. IDs use 1–64 ASCII letters, digits, underscores or hyphens. The filename must match the plan ID. Input must be a JSON object of at most 64 KiB. Only valid plans appear in **New run**.

## Wait for a signal

In the example above, change `onApprove` to `confirmation` and insert this step before `resolved`:

```json
{"id":"confirmation","type":"signal","signal":"confirmed","key":"case","onSignal":"resolved"}
```

Start a new high-priority run. After approval, `task.state` becomes `sleeping`. Deliver a JSON object of at most 64 KiB from the CLI:

```sh
printf '%s\n' '{"source":"synthetic"}' > "$home/value.json"
./tuktuk signal <run-id> confirmed case "$home/value.json"
```

Each signal name and key pair must be unique within the plan. A receipt can arrive before approval while the step is still reachable. It never grants approval. To set a deadline, add both `until` (an absolute UTC timestamp such as `2030-01-01T00:00:00Z`) and `onTimeout` (a successor step ID). A receipt accepted before the deadline wins even if consumed later. At the deadline or later, timeout wins. Restarting never extends a wait.

The CLI prints a fresh command ID to stderr before sending. If the response is lost, retry `POST /api/runs/{id}/signals` with the bearer credential, not a browser cookie. Send `taskId` (the run ID for the root), `signal`, `key`, `version: 1`, `value` and the same `commandId`. An identical retry returns `duplicate` even after completion. Changed content or a new command for a used key returns 409. API responses and event streams show receipt metadata and a digest instead of the value. Verify hashes against the local journal, not these projections.

## Run parallel tasks

Save this as `workflows/checks.json` under the private home. Run `./tuktuk run checks "$home/case.json"` with the synthetic input above.

```json
{
  "version": 1,
  "id": "checks",
  "start": "split",
  "steps": [
    {"id":"split","type":"parallel","children":["review","stock"],"join":"allSettled","next":"done"},
    {"id":"review","type":"approval","prompt":"Accept the order?","onApprove":"accepted"},
    {"id":"accepted","type":"end"},
    {"id":"stock","type":"signal","signal":"confirmed","key":"order","onSignal":"available"},
    {"id":"available","type":"end"},
    {"id":"done","type":"end"}
  ]
}
```

The browser shows two independent tasks. Decide the review in the browser or use its `tasks[].approval.approvalSeq` with `decide`. Deliver the stock confirmation with `./tuktuk signal <run-id> confirmed order "$home/value.json" c-stock`. A child can receive signals only after it exists. Use the task ID from `tasks`, not the current step ID.

| Join | When the parent resumes |
| --- | --- |
| `allSettled` | After every child finishes, even if one failed, was rejected or was cancelled. Inspect individual outcomes before treating the result as success. |
| `failFast` | After all succeed. The first non-success stops remaining owned work and propagates to the parent. |
| `any` | After the first committed outcome, including a rejection. Other children continue. The parent cannot finish until they settle. |

Each parallel step starts 2–16 children. Each child starts at a distinct step ID of at most 62 characters and has its own path to an end. Children can nest parallel steps but cannot jump to a sibling or parent step.

Use `./tuktuk cancel <run-id> <task-id>` to cancel one task and its descendants, or omit the task ID to cancel the entire run. The parent’s join policy still applies. The API accepts `POST /api/runs/{id}/cancel` with `taskId` and a fresh `commandId`. Cancelling a terminal task returns 409.

## Send a local effect

Use a dedicated synthetic receiver that you control. With the server stopped, save this as `effects.json` in the TukTuk home with mode `0600`:

```json
{"notify":{"url":"http://127.0.0.1:9901/notify","strategy":"manual"}}
```

This grants **any workflow** permission to POST a literal JSON object to that endpoint. Loopback does not authenticate the receiver. Do not point a grant at a privileged service. Restart after changing grants. Without a grant, the step fails without sending a request.

Save `workflows/send.json` under the same home:

```json
{"version":1,"id":"send","start":"send","steps":[
  {"id":"send","type":"effect","action":"notify","body":{"case":42},"next":"done"},
  {"id":"done","type":"end"}
]}
```

Start the receiver and TukTuk, then run `./tuktuk run send input.json` with `{}` in `input.json`. Only the step’s `body` (an object up to 64 KiB) goes to the receiver. The workflow, including the body, remains visible in the journal and inspector. Never include secrets. The receiver must return 200, 201 or 204 only after accepting the write. Any ambiguous response pauses the task for review.

### Recover an interrupted write

TukTuk records intent before sending. If the process stops before it records an outcome, the next startup checks the grant and the receiver’s recovery contract. Every request carries the stable `X-TukTuk-Effect` key.

| Strategy | Receiver guarantee and recovery |
| --- | --- |
| `manual` | No guarantee. Pause for an operator without resending. |
| `idempotent` | Set `ttlSeconds` (1–86400) no longer than the receiver’s guaranteed deduplication period. Within that window TukTuk can repeat the POST with the same `Idempotency-Key` and body. |
| `verify` | GET the same URL with the effect key. 200 or 204 means applied. Only 404 permits another POST. Use this only when 404 rules out even a late commit of the original write. |

An expired key, changed grant or inconclusive check requires review. Restarting does not retry a recorded uncertain result. Cancellation cannot undo a write or remove the need to reconcile it.

Check the receiver’s records against the key and request digest. If the result is unknown, leave the task pending. Otherwise use the browser or `./tuktuk resolve <run-id> <task-id> <intent-seq> <applied|notApplied>`. Use the run ID for the root task. `applied` continues the workflow unless cancellation intervenes; `notApplied` fails the task. Neither resends the request. The API accepts `POST /api/runs/{id}/resolve` with `taskId`, `intentSeq`, `resolution` and a fresh `commandId`. A stale resolution returns 409.

## Add a live inspector card

Create these two files in the inactive imports directory, then enable the card:

```sh
mkdir -m 700 "$home/imports/handbook"
cat > "$home/imports/handbook/manifest.json" <<'JSON'
{"version":1,"id":"handbook","permissions":["ui:inspector"]}
JSON
cat > "$home/imports/handbook/ui.json" <<'JSON'
{"slot":"app.inspector","title":"Review policy","text":"Confirm the queue before approving."}
JSON
./tuktuk plugin enable handbook
```

Edit `"$home/plugins/handbook/ui.json"` while a review is open. The server checks enabled files every second and refreshes the card without resetting the review. Titles and body text are plain text, never HTML. Each file is limited to 64 KiB. Invalid edits keep the last valid card in memory. Correct them before restarting. This version accepts only the `ui:inspector` permission.

`plugins/enabled.json` records grants. Copying a directory into `plugins/` does not activate it. Removing its entry revokes the grant. `layouts/default.json` stores the theme and desktop inspector preference. On narrow screens the inspector starts collapsed.

## Move a card to another installation

```sh
./tuktuk export plugin handbook handbook.tuk
```

Export uses the last validated enabled version and refuses to overwrite a file. On the destination, start its server, copy the archive there and run:

```sh
./tuktuk import handbook.tuk
# Inspect imports/handbook under the destination home before granting access.
./tuktuk plugin enable handbook
```

The ZIP contains only `package.json` with SHA-256 checksums, `manifest.json` and `ui.json`. Run history, sessions, login codes and grants are not included. Do not put secrets in card text. Checksums detect changes, not publisher identity. Import refuses conflicting IDs and does not enable anything.

## Recovery and limits

`runs/<id>/events.jsonl` stores a synced chain of events. The server reconstructs state on startup without repeating completed steps. It discards an incomplete trailing record and stops on corrupt complete records. The hash chain cannot prove who wrote a record or detect replacement of the whole journal. Protect the home directory and backups accordingly.

The server reads older journals without rewriting their history. New task checkpoints use `task.transition` records. Back up the home before upgrading: older binaries cannot read those records. If a write fails, stop and restart the server to recover the affected run before retrying.

The browser and CLI share one local operator identity. `tuktuk run` prints its command ID to stderr before submission. If the reply is lost, check run history or retry `POST /api/runs` with the same `planId`, `input` and `commandId` to recover the original run. Changed content under that command ID conflicts. **Running the CLI command again creates a new run and can repeat external writes.**

See the [architecture](roadmap/architecture.md) and [feature matrix](roadmap/feature-matrix.md) for future model adapters, remote connectors, hooks, executable extensions and deployment controls.
