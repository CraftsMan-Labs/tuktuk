# TukTuk

Run a JSON workflow from the terminal, review it in the browser and resume it after a server restart. The Linux executable includes the server, CLI and web assets. No Pi, Node.js, model or external service is required at runtime.

**Use synthetic data.** The journal stores workflows, inputs, signals, prompts and output in plaintext. Deployment controls do not constitute approval for classified use.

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

## Receive signed events

A trusted local bridge can start a workflow and send a callback. TukTuk accepts **its own signed envelope** on loopback, not native GitHub or Salesforce webhooks. The bridge must verify upstream requests and map them into this format. Never expose the operator API or give a bridge the operator login code.

For a fresh synthetic installation, use the `case-routing` workflow with the `confirmation` step from [Wait for a signal](#wait-for-a-signal). Create `connectors.json` in the TukTuk home. It must be a regular file owned by the operator, mode `0600` or `0400`, with one link and at most 64 KiB. If it already exists, merge the grant instead of overwriting other sources. Generate a different random 32-byte key per source and encode it as 64 lowercase hex digits.

```sh
umask 077
home=${TUKTUK_HOME:-"$HOME/.tuktuk"}
key=$(od -An -N32 -tx1 /dev/urandom | tr -d ' \n')
cat > "$home/connectors.json" <<JSON
{"crm":{"secret":"$key","adapter":"salesforce","event":"case_updated","planId":"case-routing",
        "callback":{"event":"case_ack","signal":"confirmed","key":"case"}}}
JSON
unset key
```

Use `deliver` to sign a local test file. Run both commands before approving the case:

```sh
cat > "$home/start.json" <<'JSON'
{"version":1,"event":"case_updated","deliveryId":"d1","payload":{"caseId":"SUP-1042","priority":"high"}}
JSON
cat > "$home/ack.json" <<'JSON'
{"version":1,"event":"case_ack","deliveryId":"cb1","parentId":"d1","payload":{"received":true}}
JSON
./tuktuk deliver crm "$home/start.json"
./tuktuk deliver crm "$home/ack.json"
```

The first request starts a run. The callback targets the start’s `deliveryId`, not a run ID. It records an early signal but cannot approve the case. Check the source and delivery in the console, then approve. The run consumes the receipt and completes. Repeat either command with the same file to get `duplicate`, including after a restart. Use a new start ID only for a new event.

| Adapter | Required start payload fields |
| --- | --- |
| `salesforce` | Nonempty strings `caseId` and `priority` |
| `github` | Nonempty strings `repository` and `action`, positive integer `issueNumber` |
| `generic` | Any JSON object |

The start payload becomes the workflow input. Both start and callback payloads must be objects up to 64 KiB. The local journal stores both in plaintext; the browser shows only a digest and metadata for callback values. Keep secrets out of payloads. Each grant permits one workflow and optionally one root signal. The workflow can still run its authorized effects, so review its permissions before connecting a source.

### Bridge protocol

POST the exact JSON bytes to `/hooks/<source>` at the server address, without query parameters, browser credentials or an `Origin` header. Set `Content-Type: application/json` and `X-TukTuk-Timestamp` to Unix seconds within five minutes of server time. Set `X-TukTuk-Signature` to `sha256=` followed by lowercase hex HMAC-SHA256 using the **decoded key bytes**. Sign `v1`, the source ID and the timestamp, each followed by one LF, then the unchanged request body including any trailing newline.

Success returns only `runId` and `result` (`started`, `delivered` or `duplicate`). This acknowledges durable intake, not successful workflow completion. On a lost reply, sign again with a fresh timestamp and the original delivery ID and content. Start IDs are scoped to the source; callback IDs are scoped to that source and parent. Changed content conflicts. Replace the private registry atomically to rotate a key or remove access. Grant changes do not retarget existing runs. To resend under a rotated key, keep the same source and route.

The envelope is limited to 64 KiB plus 2048 bytes. Expect 400 for malformed events, 401 for unknown sources or invalid signatures, 403 for disallowed routes, 404 for unknown parents, 409 for conflicts and 413 for excess size. See the [protocol and recovery plan](roadmap/plns/MILESTONE-7.md).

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

## Run a model step

No account is needed for ordinary workflows. For local inference, start a trusted OpenAI-compatible server on loopback that implements `GET /v1/models` and `POST /v1/responses`. Replace `demo` in both files below with an ID it advertises. This example assumes a fresh TukTuk home. Merge account settings instead of overwriting an existing file.

```sh
umask 077
home=${TUKTUK_HOME:-"$HOME/.tuktuk"}
cat > "$home/models.json" <<'JSON'
{"profile":"local","accounts":{"lab":{"mode":"local","url":"http://127.0.0.1:8080/v1","models":["demo"]}}}
JSON
cat > "$home/workflows/greeting.json" <<'JSON'
{"version":1,"id":"greeting","start":"draft","steps":[
  {"id":"draft","type":"model","account":"lab","model":"demo","prompt":"Say hello","next":"done"},
  {"id":"done","type":"end"}
]}
JSON
printf '{}\n' > "$home/empty.json"
./tuktuk run greeting "$home/empty.json"
./tuktuk models
```

The run waits for an operator. Check the destination, billing mode, identity, model and exact prompt in the console or CLI. For the CLI, take `id`, `task.id` and `task.model.seq` from the run and `binding` from the matching ready account in `tuktuk models`. Then confirm the preview:

```sh
./tuktuk model <run-id> <task-id> <seq> <binding>
```

The model receives the static prompt, not workflow input, signal values, files or tool access. Output is text, never authorization. A parallel child can run a model step under the same rules. Check the task before retrying a lost reply. If dispatch was uncertain, **another attempt may incur another charge**. TukTuk never retries inference automatically or falls back to another provider.

### Cloud access

Keep `models.json` private (mode `0600`). Only use `profile: "connected"` when cloud traffic is permitted. Catalog refresh can contact configured providers. Local mode restricts TukTuk to local inference, but cannot prevent a separate loopback server from forwarding data. Enforce network isolation outside TukTuk too.

- **ChatGPT plan:** add an account such as `"personal":{"mode":"chatgpt","models":["gpt-6.2-sol"]}` under `accounts`. Run `./tuktuk models login personal`, open the sign-in URL locally and authorize plan usage. Refresh `./tuktuk models` to check availability. Only eligible [locally hosted open-source installations](https://developers.openai.com/siwc/token-sharing-open-source) qualify. Use `./tuktuk models logout personal` to disconnect.
- **Separately billed OpenAI API:** configure `mode: "api"`, an explicit `models` list and the `key` in the private account entry. Never put keys in the workflow or input. Use a different account name for each billing mode.

Set the workflow’s `account` and `model` to the intended pair before starting a new run. The [Milestone 8 plan](roadmap/plns/MILESTONE-8.md) describes recovery and verification.

## Run a bounded agent

Use an `agent` step when the model should choose a local tool, see its result and answer in another turn. A `model` step still sends one static prompt. Both use the same account setup.

Save `workflows/math.json` in your TukTuk home. Replace `lab` and `demo` with an approved account and model.

```json
{"version":1,"id":"math","start":"solve","steps":[
  {"id":"solve","type":"agent","account":"lab","model":"demo",
   "prompt":"Use calculate to multiply 123 by 37, then report the result.",
   "tools":["calculate"],"maxTurns":3,"next":"done"},
  {"id":"done","type":"end"}
]}
```

Run `./tuktuk run math input.json` with `{}` as input. Review the task in the browser or use `./tuktuk models` and `./tuktuk model <run-id> <task-id> <seq> <binding>`. For three remaining calls, type `yes 3`. A plain `yes` cannot authorize a loop. HTTP clients must include the pinned **total** `maxTurns` in the model command, even when continuing partway through.

One approval permits up to 2–8 turns in total, not just one billable request. The model must return a single JSON object, for example `{"tool":"calculate","input":"123*37"}` or `{"final":"4551"}`. `calculate` evaluates signed integer arithmetic. `text_stats` counts bytes, Unicode code points, words and lines. Only listed tools can run. Neither can access files, the network, workflow inputs or other tasks.

Each new prompt includes this task’s goal and previous tool inputs and results. The provider sees those values, and the journal retains them in plaintext. Account inspection rules check both the original fields and the assembled prompt. Keep goals within 4,096 UTF-8 bytes and tool inputs within 512 bytes. The full prompt must fit 16 KiB.

Check the timeline before continuing an interrupted turn. An intent consumes a turn even if its outcome is unknown. Restart does not grant new calls or reset the budget. A continuation uses the original account binding. Cancel the task rather than switching providers mid-loop.

## Send a local effect

Use a dedicated synthetic receiver that you control. With the server stopped, save this as `effects.json` in the TukTuk home with mode `0600`:

```json
{"notify":{"url":"http://127.0.0.1:9901/notify","strategy":"manual"}}
```

This ungated grant lets **any workflow** POST a literal JSON object to that endpoint without review. Loopback does not authenticate the receiver. Do not point a grant at a privileged service. Without a grant, the step fails without sending a request.

Save `workflows/send.json` under the same home:

```json
{"version":1,"id":"send","start":"send","steps":[
  {"id":"send","type":"effect","action":"notify","body":{"case":42},"next":"done"},
  {"id":"done","type":"end"}
]}
```

Start the receiver and TukTuk, then run `./tuktuk run send input.json` with `{}` in `input.json`. Only the step’s `body` (an object up to 64 KiB) goes to the receiver. The workflow, including the body, remains visible in the journal and inspector. Never include secrets. The receiver must return 200, 201 or 204 only after accepting the write. Any ambiguous response pauses the task for review.

### Require review before sending

To review every `notify` request, replace `effects.json` with this configuration. Write a private file in the same directory and rename it into place so readers see one complete version.

```json
{
  "notify": {
    "url": "http://127.0.0.1:9901/notify",
    "strategy": "manual",
    "gate": {
      "version": "v1",
      "allowEdit": true,
      "hooks": [
        {"type":"set","field":"queue","value":"support"},
        {"type":"denyIf","field":"blocked","equals":true},
        {"type":"review"}
      ]
    }
  }
}
```

Run `send` again. TukTuk sets `queue` to `"support"`, rejects a body with `"blocked":true`, then pauses before sending. In the browser, check the action, destination and exact JSON body. An ordinary workflow approval cannot release this request.

For the CLI, use the run ID as the root task ID. For a child, use its `c-…` ID. Inspect the proposal and use the sequence you actually reviewed:

```sh
./tuktuk inspect-review <run-id> <task-id>
./tuktuk review <run-id> <task-id> <approval-seq> approve
```

Use `reject` instead of `approve` to stop the task. When `allowEdit` is true, `edit body.json` submits a **replacement object**, not a patch. TukTuk reruns the hooks from the beginning. An accepted edit creates a new sequence and sends nothing. Inspect the resulting body before approving that sequence. The journal retains submitted edits and review evidence in plaintext.

Hooks run in order. A gate requires a version ID, an explicit `allowEdit` boolean and 1–16 hooks ending in one `review`. `set` and `denyIf` use top-level fields and scalar JSON values. A missing field does not match explicit `null`. Keep objects within 64 KiB. These are built-in operations, not scripts.

The API accepts `POST /api/runs/{id}/review`. Copy `stepId`, `approvalSeq`, `digest` and `policyDigest` from the task’s `review`, add `taskId`, a fresh `commandId` and `decision` (`approve`, `reject` or `edit`). Only `edit` includes `body`, as an object. A stale decision returns 409. Fetch the latest run instead of replaying the decision against a newer proposal.

TukTuk rechecks grants before dispatch and on restart. A changed destination or policy requires fresh review, even if the version label stays the same. If editing is no longer permitted, review starts over from the workflow body. Removing a required gate blocks the already reviewed proposal. **Remove the entire grant to disable the action**: removing only the gate makes new requests automatic. A request already in flight cannot be recalled. If the grant changes after intent and the result is unknown, reconcile the write instead of approving another send.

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

## Restricted deployment

Set `TUKTUK_PROFILE` on **the server**, not the client. Restart to change it. The trusted administrator must protect the launch configuration. Unset or empty preserves earlier behavior; an unknown value stops startup.

| Profile | Maximum service access | Extensions and signed hooks |
|---|---|---|
| `connected` | Existing grants, including cloud only if enabled separately in `models.json` | Available |
| `restricted` | Approved loopback tools and local model accounts with inspection rules | Disabled, including reload and export |
| `air-gapped` | No tool or model service requests, including loopback | Disabled |

For example, add `"pii_patterns":["[[:digit:]]{3}-[[:digit:]]{2}-[[:digit:]]{4}"]` to a model account to block prompts containing that format. Use Go regular expressions. Rules match text, not meaning: they can miss reformatted data. They do not scrub storage, model responses or tool requests. No model has a workspace reader or automatic access to prior messages. Copying text into a plan loses its provenance.

Use the [Linux service](deploy/linux/README.md) for OS controls and the [offline release procedure](release/README.md) for approved builds. A shell variable alone cannot constrain another process. Isolate receivers independently.

### Audit and disposal

After stopping the server, run `tuktuk audit checkpoint` and keep the JSON in independently protected storage. Later run `tuktuk audit verify < trusted-checkpoint.json` with the server stopped. A local head detects a missing tail, but an administrator who can replace both local files can rewrite history up to the next independent check.

The audit records action names, profile, policy version and HTTP outcomes, not bodies or credentials. A zero status precedes an action. If the result is missing, inspect the run before retrying. A successful HTTP response can represent a paused workflow. Use the run journal for individual transitions. Requests rejected before authentication and background timers are not an operator action log.

Use a separate encrypted volume and private home per retention period. Stop intake, drain or reconcile pending work, revoke credentials and stop the service before retiring a home. Preserve required checkpoints separately. Retire the whole volume and any backups under site policy; deleting individual journals also discards replay and deduplication evidence. There is no automatic expiry or secure erase.

See the [architecture](roadmap/architecture.md) and [feature matrix](roadmap/feature-matrix.md).
