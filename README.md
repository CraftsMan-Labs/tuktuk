# TukTuk

Chat with a model, review a workflow in the browser or resume it after a server restart. The Linux executable includes the server, CLI and web assets. You don't need Pi or Node.js at runtime.

**Use synthetic data.** The journal stores workflows, inputs, signals, prompts and output in plaintext. Deployment controls do not constitute approval for classified use.

## Build and start

TukTuk is distributed as source on GitHub. There are no public binary releases or packages. On Linux x86-64, install Git, Go 1.27, Node.js 22.19 or newer, npm and Make, then build from `main`:

```sh
git clone --branch main https://github.com/CraftsMan-Labs/tuktuk.git &&
  cd tuktuk &&
  npm ci --ignore-scripts &&
  make install
```

`make install` puts the executable in `~/.local/bin` by default. Add that directory to your `PATH` and run `tuktuk` from any directory. It opens the terminal console and reuses a running server. Otherwise it starts a local server for this session. Quitting the owning console shuts that server down, including connections from other clients. Durable runs resume on the next launch.

For independent server lifetime, run `tuktuk serve` separately. The `restricted` and `air-gapped` profiles require an existing managed server and never start one from the console. Use `make` instead of `make install` for a project-local build.

`make` rebuilds the web assets from scratch and embeds them in `./tuktuk`. The TypeScript compiler is pinned in the npm lockfile. The Go module uses only the standard library.

Run `make check` with the approved TypeScript packages installed and a C compiler for Go's race detector. It checks the Go module graph and installed compiler files before compiling the browser assets, runs Go tests with and without the race detector, and verifies a temporary static Linux amd64 v1 executable. It does not download dependencies or replace `./tuktuk`. See the [offline release procedure](release/README.md) for input approval and signed builds.

The server binds a random port on `127.0.0.1`. It creates `~/.tuktuk` with mode `0700`. An existing home must be private, owned by you and free of symlinks. To isolate an installation, set `TUKTUK_HOME` to the same absolute path in every terminal. Only one server can hold that home at a time.

In a second terminal, run `tuktuk web`. Open the printed URL and enter the login code. Treat the code as a credential: it also authorizes CLI operations. Never put it in a URL. The server issues an in-memory browser session. After a restart, run `tuktuk web` again for the new URL and code.

For a new local client, discover supported versions with `GET /api` and use the [v1 operator API](roadmap/plns/API-V1.md) at `/api/v1`. Existing `/api` clients still work. Signed webhook paths have not changed.

**Development policy:** The [foundation is frozen at milestone 28](roadmap/decision.md#foundation-freeze-after-milestone-28). Build new capabilities through workflows, [inspector packages](#add-a-live-inspector-card) or [signed integrations](#receive-signed-events) first.

## Reinstall from GitHub

Stop the old server by quitting the console that started it or by stopping the separate `tuktuk serve` process (Ctrl-C if it runs in the foreground). With the server stopped, make a private backup of the TukTuk home. Keep that directory in place: it holds your runs, workflows, settings and credentials. For a system-managed server, follow your site's approved build and deployment procedure; the local install does not update the managed binary.

From your existing checkout of the GitHub repository:

```sh
git switch main &&
  git pull --ff-only origin main &&
  npm ci --ignore-scripts &&
  make install
```

If you installed with a custom `PREFIX`, pass the same value to `make install`. If your `main` has local commits or changes, use a fresh checkout to build exactly what is on GitHub: keep the old checkout and follow [Build and start](#build-and-start) in a different parent directory.

Restart with `tuktuk` (or `tuktuk serve` if you run the server separately), using the same `TUKTUK_HOME` and launch settings as before. Reconnect browser clients with `tuktuk web`.

Keep the stopped-home backup with its matching executable and launch configuration. If you need to downgrade after starting tool-enabled chats or sharing file text, follow the [upgrade and rollback procedure](roadmap/plns/API-V1.md#verify-an-upgrade-and-retain-a-rollback-pair). Do not open the upgraded home with the older executable.

## Report an installation (optional)

TukTuk does not send installation or plugin telemetry. If you want to report an installation, run this in the checkout with the current server running:

```sh
tuktuk plugin list | go run ./release/adoption preview
```

Review the installed and enabled built-in plugin IDs in the preview. Opening the prefilled link sends the draft to GitHub; no issue is posted until you submit it. The issue and the GitHub account that posts it are public. To omit plugin details from the public report, set both lines in the draft to `Installed: -` and `Enabled: -`. Leave the title and `TukTuk adoption v1` line unchanged, and do not add any lines. Skip the report if you do not want to share it.

Edit your existing issue to update the report rather than posting another. If an account has duplicates, only its newest valid report (by issue number) is used. Close that issue to withdraw from the counts; closing does not make the issue private or restore an older report.

Maintainers can run `make adoption` with an authenticated GitHub CLI (`gh`) and write access to the repository. It prints GitHub's clone traffic for the last 14 days, not installs, and separately counts voluntary reporting accounts and their reported installed and enabled plugins. These are aggregate counts, not a census of installations or a measure of plugin use.

## Terminal console

Run `tuktuk` to open the console, or `tuktuk tui` to connect only to an existing server using the same `TUKTUK_HOME`. The console uses the local v1 API. It needs a terminal of at least 48 columns by 10 rows. Set `NO_COLOR=1` for plain text.

Drag to select text and use your terminal’s copy shortcut (usually Ctrl-Shift-C). PgUp/PgDn scroll the transcript. To let TukTuk handle the mouse wheel instead, start it with `TUKTUK_MOUSE=1 tuktuk`. In that mode, most terminals let you select text with Shift-drag.

Type `/` to see commands. Use the arrows to select, Tab to complete, Enter to run, or Esc to dismiss.

### Native chat

For a ChatGPT plan, enter `/login`. Review the account and cloud access, then press Enter to open the system browser. On the same computer, authorize TukTuk and plan usage. Press `u` for the private link if the browser doesn't open. Esc cancels a pending sign-in. After authorization, select a model with the arrows and Enter. `/logout` removes the selected account's local tokens and requests revocation. It doesn't delete runs.

On a fresh home, signing in creates private `models.json` with the `connected` profile, a `personal` account and the currently visible ChatGPT model IDs. New models aren't automatically granted. With an existing file, `/login` only offers already permitted ChatGPT accounts and never rewrites the file. Restricted and air-gapped deployments cannot enable cloud access. See [cloud access](#cloud-access) for account eligibility and managed setup.

For a provider API key, enter `/provider` or press Ctrl-N in the model picker. Choose Chat Completions, Responses or Anthropic Messages, then enter an account name, base URL and exact model IDs. Review the destination and charges, scroll to the end, type `save` and press Enter. Enter the key at the hidden prompt. Enter saves the account and refreshes the catalog. Shift-Tab goes back and Esc cancels before submission. Never paste the key into chat. See [custom accounts](#add-a-custom-account) for browser and CLI setup.

Use `/tools` for [built-in plugins](#use-built-in-plugins). Enter `/plugins` or press Ctrl-B to [manage inspector cards](#move-a-card-to-another-installation). From that list, `b` opens the built-ins and `l` shows live cards. Run details also show enabled cards below the journal.

Press Ctrl-P or enter `/model` to list models available to your [configured accounts](#run-a-model-step) and permitted by local policy. Type to filter by name, ID, account or provider. Use the arrows or PgUp/PgDn to move, Ctrl-U to clear the search, Tab to inspect the destination, and Enter to select. Esc returns to your draft. The picker keeps recent choices and a catalog in memory. Ctrl-R in the picker refreshes it. Each send still checks current access.

With a fresh model selection, [chat tools](#use-tools-in-chat) are on and Enter opens a request review. Press Ctrl-G to turn them off; then Enter authorizes one text-only request with the current conversation. Each send creates a local run. The journal retains the transcript before redaction and the reply in plaintext. Use `/find` for a [local search](#find-a-file-or-folder) without a model.

Use Shift-Enter or Ctrl-J for a newline, PgUp/PgDn to scroll, Ctrl-U to clear a draft, `/new` to clear the conversation, or `/quit` to exit. Type ahead while a reply streams; the draft stays unsent until you submit it after the reply. The encoded conversation must fit 16 KiB. Changing model or account binding resets the conversation. This does not delete previous runs.

Chat shows printable Unicode directly and displays control characters as escapes.

| In chat | Action |
| --- | --- |
| Ctrl-L or `/model lab/demo` | Open the model picker, optionally filtered by account and model. |
| `/session` or `/hotkeys` | Check the current run, history size and available tools, or show keyboard shortcuts. |
| `@` or Tab | Search or complete a staged path. Inserts text, not file contents. |
| Ctrl-R or `/resume` | Search completed conversations. Use Left/Right for more pages. An uncached destination opens read-only until you select the original model and binding. |
| `/branch` | Choose the last turn to keep. The next send starts an independent run. |
| `/fork` | Choose an earlier question to edit. Keep only the turns before it. |
| Ctrl-T or `/activity` | Find active tasks. Tab filters to decisions. Enter opens the task for review. |
| Ctrl-G | Toggle chat tools for the selected destination. |
| `/settings` | Change the model request limit for this destination until you switch models or exit. Select 1 for text only. |
| Ctrl-O | Collapse or expand tool output. |
| Ctrl-] or `/inspect` | Expand execution details or open the run inspector. |

While a reply streams, treat the text as provisional. Only a recorded answer becomes part of conversation history. If the connection breaks, inspect the run before retrying. Closing the client does not cancel an accepted request.

Enter `/runs` for the workflow console. Esc from run history returns to chat. Use `n` to choose a workflow. Enter a JSON object or leave the input empty for `{}`. Review the command, type `start` and press Enter. The console shows the selected task, remaining budgets and the latest journal page. It listens for changes while the run is open.

| Keys | Action |
| --- | --- |
| `j` / `k`, arrows, Enter | Move, scroll or open the selected item |
| `/`, `r` | Filter a list, refresh it or resume live history |
| `p` | Manage inspector cards from the workflow console |
| Tab / Shift-Tab, `[` / `]` | Switch tasks or page through history |
| `a`, `x`, `e` | Review approval, rejection or a replacement effect body |
| `m`, `v` | Discover model accounts and review consent, or return a draft or proposal with feedback |
| `s`, `c` | Supply a signal or cancel the selected task |
| `y`, `u` | Record an uncertain write as applied or not applied **after checking the receiver** |
| `?`, Esc, `q` | Help, back or quit. Ctrl-C exits during entry. |

Use bracketed paste for JSON or feedback, not confirmations. Ctrl-U clears an entry. On review screens, non-ASCII and control characters appear as escapes. Read the complete text before typing the requested word. Closing the client does not undo a command. Check run history before retrying an interrupted request. Keep the terminal, its logs and any multiplexer sessions private.

For performance measurements and deployment review, see [foundation qualification](roadmap/plns/FOUNDATION-26-28.md). Local checks cannot authorize a classified deployment.

## Browser workspace

With the server running, use `tuktuk web` to get the URL and login code. Open **Conversations** to choose a model or resume a completed turn. The browser and terminal read the same checkpoints. Search includes earlier messages, so keep search terms and request URLs private. Review the destination and prompt before authorizing a request. Workflows remain available without a model.

Open **Models** to [add an API provider](#add-a-custom-account) or **Connect ChatGPT**. Re-enter the server login code when prompted. For a new ChatGPT setup, review the grants and follow the OpenAI link on the server computer. Changing models in a conversation starts a new chat after confirmation. Your unsent draft stays, but the new provider won’t receive earlier turns.

In **Workflows**, filter runs by workflow, status or ID. Choose **New run** to search workflows, supply JSON or [deliver a signed event](#receive-signed-events). Use **Send signal** on a task to [review and deliver a signal](#wait-for-a-signal).

Use the activity button in the header to inspect active tasks or filter to approvals. Opening a task never approves it. In **Appearance**, export a layout or import one and choose **Save layout**. The JSON file contains only a version, theme, accent, density and desktop inspector preference. Use **Cards** to [move inspector cards](#move-a-card-to-another-installation) separately.

## Use tools in chat

Tools are on for a fresh model selection. Press Ctrl-G in terminal chat or use the **Tools** toggle beside the browser composer to switch to text-only chat. A different account, model or binding starts with its own default. You cannot continue an existing transcript under a different binding. No plugin is required.

Send your question, then review the destination, exact prompt, tools, staged paths (if any) and maximum model requests before accepting potential charges. In the terminal, use PgDn or End to read through the preview, then press Ctrl-S or type `authorize` and press Enter. In the browser, confirm in **Review request**. The default is **four model requests**, not four tool calls. Only one tool can run per request and the last request is text-only. In the terminal, use `/settings` to select a limit from 2 to 8 for tool-enabled chat. A model can answer early. Try `Use calculate to multiply 123 by 37, then report the result.`

- `calculate` and `text_stats` do bounded local computation. A permitted `find_path` call pauses for a [local lookup decision](#find-a-file-or-folder); it does not give the model direct filesystem access.
- For a local model with an explicit [staged workspace grant](#review-a-coding-agent), chat can offer `ls` for directory entries, `find` for path globs, `read` or `read_file` for text, `grep` for regular expressions, `search` for literal matches and `go_diagnostics` for syntax. Grant each tool by name. Review every granted path before authorizing. Native chat cannot edit files, run checks or search an unlisted path.

Responses, Chat Completions and Anthropic Messages use their native tool protocols. The selected model and endpoint must support them. TukTuk does not fall back to another model or interpret assistant text, JSON or a printed `/find` as a tool call.

Tool rows appear before the final reply. Computation results, staged reads and approved file text are journaled in plaintext and can go to the bound provider in the same run, subject to inspection. Tool rows are not copied into later chat prompts, but a final reply can quote an authorized result and become part of the next prompt. Private lookup results and unapproved previews are not journaled or sent to the provider. See the [chat API](roadmap/plns/API-V1.md#pin-and-authorize-a-chat-run) for limits and recovery.

## Find a file or folder

In terminal chat or browser **Conversations**, enter `/find folder gummy`, `/find file "meeting notes.txt"` or `/find gummy` (either kind). Use one literal base name, not a path or a glob. The request opens an inline **Local search** review. Direct `/find` works without a model and creates no run. A natural-language question such as “find a folder named gummy on this computer” is sent to the selected model as chat.

Review the exact kind and name. Choose **Home** (the server user's home, not `TUKTUK_HOME`) or **Machine** (from `/` on the server). Neither is preselected. For a direct search in the terminal, type `home` or `machine` and press Enter, or press Esc to dismiss the review or cancel the search. In the browser, choose a scope and enter the server login code in the credential field. Use **Cancel** to dismiss or stop a direct search. Never enter the code in chat.

The search reads directory entries, not file contents. It matches literal names without regard to case and skips symlinks. **Machine** excludes `/proc`, `/sys`, `/dev` and `/run` and respects the server account’s filesystem permissions. A search is limited to 45 seconds, 10 million entries and 20 exact matches; inaccessible directories, depth and output limits can also leave results incomplete. No match does not prove the file is absent.

### Look up a file from chat

With [chat tools on](#use-tools-in-chat), try “Can you tell me where `gummy.py` is and what it does?” If a local model has a staged grant for the file, it can use `find` and `read_file` within that grant. Otherwise, a model with `find_path` can propose a lookup by name. TukTuk does not turn the sentence itself into a search. The run pauses before any scan, even if you already wrote a scope in the question.

1. In the terminal, press Ctrl-T, select the pending task, press Enter to open its inspector, then press `f`. Use PgDn or End to read through the review. In the browser, open the pending task from activity and choose **Review local search**.
2. Check the kind and name, then choose a scope or decline. In the terminal, type `home`, `machine` or `reject` and press Enter. In the browser, select a scope and enter the server login code in the credential field for each submission, including scanning, previewing and deciding; never enter it in chat.
3. With sharing available, choosing a scope searches privately and leaves the run waiting. Select one exact file path. In `ask` mode, type `preview N` with the file’s number in the terminal or choose **Preview selected file** in the browser. Verify the text, account and model, then type `share` or choose **Share this text**. In `selected` mode, type `share N` or choose **Share selected file**; there is no separate preview. In either mode, type `private` or choose **Keep private** to finish without sharing, including when no file qualifies.

Folder lookups, `private` mode and older servers retain the scope-or-decline review without a sharing step. For any private decision, the model receives only a fixed status (shown privately to the operator, declined or incomplete), not the matches, count or chosen scope. It cannot explain an unstaged file from that status alone. When you share, TukTuk attaches the approved bounded text to the tool result without adding the selected path or other matches. Read the path in the inline **Local search** block and look for the explanation in the assistant reply.

Closing a client is not a decision. Reopen a pending review and search again after a disconnect, expired review or server restart. To redo an open review without deciding, use Ctrl-R in the terminal or **Start over** in the browser. To stop the run, cancel its task. If you lose the reply to a final decision, inspect the run first. A recorded decision is not repeated to recover local results or send the file again.

Clients keep up to eight recent local searches inline, in memory. Actual matches are not available in saved history or a reopened run. Starting a new chat, branching, resuming or switching conversations or model/account targets clears these searches. Selecting the first model in the current chat does not clear them.

Local search is available when `TUKTUK_PROFILE` is unset or `connected`. The `restricted` and `air-gapped` profiles disable scans and omit `find_path` from chat. An already pending request can still be declined.

### Set file sharing approvals

In the private `models.json` in your TukTuk home, merge `file_sharing` into the chosen entry under `accounts`, keeping its existing fields. Use exact model IDs from that account’s `models` list. For example, if the account permits `demo` and `other-demo`, merge:

```json
{"file_sharing":{"demo":"selected","other-demo":"private"}}
```

| Mode | What authorizes file text |
| --- | --- |
| `ask` (default for an unlisted model) | Select one exact path, review the exact bounded text and approve that snapshot. |
| `selected` | Explicitly choose to share one exact path; TukTuk reads it for that decision without showing a second preview. |
| `private` | No file text can be shared through `find_path`. Scope approval finishes the old status-only lookup. |

These settings apply only where local search is available; they do not grant staged workspace access. Changing an account’s sharing settings can invalidate its approvals. Refresh model discovery and authorize a new request if the binding changes. To stop new file sharing without disabling lookup, set the model to `private`. Turn tools off for text-only chat and cancel pending runs you do not intend to finish.

Sharing is limited to one exact eligible file per lookup, such as a regular `.py`, `.go`, `.ts` or `.md` file. Eligible files must be nonempty and no larger than 256 KiB. TukTuk excludes hidden or sensitive-name paths, its own state, system locations, links and special files. It validates the entire file as UTF-8 text and rejects unsafe controls even past the excerpt; line endings can be normalized. The result is at most 8 KiB including its label and any truncation notice. If the file becomes unreadable or fails validation, finish privately or start the review again. Eligibility checks do not detect all secrets or instructions in a file. Choose `ask` if you need to check the exact text before sharing.

**Only share synthetic text.** Approved excerpts may remain in the plaintext journal even if [inspection policy](roadmap/plns/DATA-GOVERNANCE.md) blocks their transmission. The file itself may contain secrets or paths; TukTuk does not add the selected path, but it does not scrub paths from the excerpt. A provider may retain anything it receives. Changing the sharing mode, cancelling a run or rolling back the service cannot recall text already sent or remove existing journal entries.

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

Set `maxModelAttempts` at the top of a plan to cap inference attempts across **all** its steps, parallel children and retries (1–512, default 512). Each committed intent spends one attempt, even if the provider never replies. Restart does not reset the count. The run response reports `modelAttemptsRemaining` for plans with model work. At zero, you can still review a final draft but cannot request a revision. This is not a token or currency limit.

For a shared output allowance, set `maxOutputTokens`. Each intent reserves up to 4,096 output tokens, even if the response is shorter or never arrives. The ChatGPT adapter cannot enforce this setting and refuses capped requests. `maxExecutionSeconds` sets a deadline from run creation, including human waits and downtime. See [run limits](roadmap/plns/RUN-LIMITS.md).

## Wait for a signal

In the example above, change `onApprove` to `confirmation` and insert this step before `resolved`:

```json
{"id":"confirmation","type":"signal","signal":"confirmed","key":"case","onSignal":"resolved"}
```

Start a new high-priority run. After approval, `task.state` becomes `sleeping`. Choose **Send signal** on the task, review the name, key and JSON value, then re-enter the server login code. If the result is uncertain, **Retry same signal** reuses the exact command ID and body. Closing the dialog discards that retry. To send a JSON object of at most 64 KiB from the CLI:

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

In **Workflows → New run → Deliver a signed event**, enter the source ID, select the event JSON file and enter the source’s hex key. The browser signs the exact file bytes locally. It sends the event, timestamp and signature to TukTuk, not the key. Use only trusted files: a real workflow may run.

Alternatively, use `deliver` to sign a local test file. Run both commands before approving the case:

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

The run waits for an operator. Check the destination, billing mode, identity, model and prompt in the console or CLI. The preview shows the original prompt before any policy redaction. For the CLI, take `id`, `task.id` and `task.model.seq` from the run and `binding` from the matching ready account in `tuktuk models`. Then confirm the preview:

```sh
./tuktuk model <run-id> <task-id> <seq> <binding>
```

The model receives the static prompt, not workflow input, signal values, files or tool access. Output is text, never authorization. A parallel child can run a model step under the same rules. Check the task before retrying a lost reply. If dispatch was uncertain, **another attempt may incur another charge**. TukTuk never retries inference automatically or falls back to another provider.

### Add a custom account

With the server running, open **Models → Add API provider**. Choose OpenAI Chat Completions, OpenAI Responses or Anthropic Messages. Enter a unique account name, the base URL, exact model IDs separated by commas or new lines, the API key and the TukTuk login code. Check the destination, then choose **Save and refresh**. The refresh can contact other configured providers. If you want both a ChatGPT plan and a custom account on a fresh home, connect ChatGPT first. Once `models.json` exists, ChatGPT sign-in requires an existing grant.

For CLI setup instead, stop the server and close the console that owns it. For OpenAI-compatible Chat Completions:

```sh
tuktuk models add gateway https://provider.example/v1 org/model-name
```

For [Anthropic Messages](https://platform.claude.com/docs/en/api/messages/create) or a compatible gateway:

```sh
tuktuk models add --anthropic claude https://api.anthropic.com claude-sonnet-4-6
```

`--anthropic` sets `mode: "anthropic"`. TukTuk sends `x-api-key` and `anthropic-version: 2023-06-01` to `/v1/messages`. A base ending in `/v1` also works. For a gateway, keep its path prefix, for example `https://provider.example/anthropic`.

At the CLI, enter the API key at the hidden prompt, or pipe it on stdin from a secret manager. All three setup methods save the key in plaintext in private `models.json` (mode `0600`) and create a `connected` profile on first use. None overwrites an account or switches an existing local profile to connected. For an existing local profile, review all accounts before changing `profile` to `connected`. Restricted and air-gapped deployments disable custom accounts.

Start `tuktuk`, open `/model` and select the model. In the browser, refresh the model catalog. For workflows, use `gateway` as the account and `org/model-name` as the model. Listing uses the configured IDs without calling `/models`; the first authorized request tests the key and model.

For OpenAI-compatible endpoints, TukTuk appends `/chat/completions` by default (`mode: "custom"`). For a Responses provider, put `--responses` after `add` (`mode: "custom-responses"`). Both send the key as a Bearer token. Include any version prefix in the base URL, but not the final request path.

Use HTTPS except for literal loopback addresses such as `http://127.0.0.1:8080/v1`. To rotate a key or change the model list, edit the account’s `key` or `models` in `models.json`, then refresh the picker.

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

TukTuk pins the workflow agent prompt format when a run starts. Runs created before version pinning keep the original format, including when resumed after an upgrade. New non-chat runs use version 2, which distinguishes a returned answer from a callable tool. Current permissions still apply. [Native chat tools](#use-tools-in-chat) use structured provider calls instead; they do not reinterpret the workflow agent's JSON protocol. Older readers may reject new plans or journal records. Keep the matching old executable and stopped-home backup; never edit journal records to downgrade.

## Return an agent draft for revision

Add `"reviewFinal":true` to the `solve` step above to review each answer before the workflow advances. Omit the field for automatic completion. In the `answer` phase, the draft appears in `task.model.agent.draft`. Use the browser or choose one command with the current `task.model.seq`:

```sh
./tuktuk agent-review <run-id> <task-id> <seq> accept
./tuktuk agent-review <run-id> <task-id> <seq> reject
./tuktuk agent-review <run-id> <task-id> <seq> revise feedback.txt
```

Accepting publishes the reviewed draft as task output and continues the workflow. Rejecting ends the task. You can also use `revise` on a pending [workspace proposal](#review-a-coding-agent), even without `reviewFinal`. TukTuk discards the proposed action without running it. Earlier approved actions stay in effect.

**Revision pauses for fresh consent.** Supply a nonblank UTF-8 text file of at most 2,048 bytes, without NUL. The journal stores your exact feedback and the returned draft or tool request in plaintext. Check the new prompt before authorizing it with `tuktuk model` or in the browser. The same provider receives this history on subsequent turns, subject to account inspection. Revision cannot switch accounts, change the workspace or add turns. If the next prompt exceeds 16 KiB, the original review stays open. On the last turn you can only accept or reject the answer.

For API clients, send `{"taskId":"c-solve","seq":5,"commandId":"return-1","decision":"revise","feedback":"Show the calculation."}` to `POST /api/runs/{id}/agent-review`. Substitute the actual task ID and review sequence. Omit `feedback` for `accept` or `reject`. After a lost response, retry only the identical command with the same ID. A stale sequence, changed retry or revision outside the remaining budget returns 409.

## Review a coding agent

Stage a copy of the files you want a **local model** to work on. TukTuk does not scan your checkout. This example creates a new workspace with one synthetic Go file:

```sh
home=${TUKTUK_HOME:-"$HOME/.tuktuk"}
umask 077
mkdir -p "$home/workspaces"
mkdir "$home/workspaces/sample" &&
  printf 'package sample\nfunc Add(a, b int) int { return a - b }\n' > "$home/workspaces/sample/add.go"
```

Add `workspaces` to the `lab` account in `models.json`. The key `demo` must match a granted model, not a display name. This is the complete account entry:

```json
{
  "mode":"local","url":"http://127.0.0.1:8080/v1","models":["demo"],
  "workspaces":{
    "demo":{"id":"sample","files":["add.go"],"tools":["ls","find","read","grep","go_diagnostics","edit"]}
  }
}
```

Save `workflows/fix.json`:

```json
{"version":1,"id":"fix","start":"repair","steps":[
  {"id":"repair","type":"agent","account":"lab","model":"demo",
   "prompt":"Read add.go. Fix Add with edit, check Go syntax and report what changed.",
   "tools":["read","edit","go_diagnostics"],"maxTurns":5,"next":"done"},
  {"id":"done","type":"end"}
]}
```

Start `./tuktuk run fix input.json` with `{}`. Review the account, allowed files, requested tools and budget as for a [bounded agent](#run-a-bounded-agent). The model sees the goal, not a directory listing. Name relevant paths in the goal, or include `find` (paths) or `search` (contents) in both lists. A grant may list up to 32 exact relative paths. Only tools listed in both the plan and the grant can access them.

| Tool | Input and result |
| --- | --- |
| `find` | Relative glob (for example `**/*.go`). Finds paths among granted staged files only. A bare basename pattern matches at any depth; a trailing `/` matches ancestor directories of granted files. No host scan or extra access. |
| `ls` | Staged directory or `.` for the root. Lists immediate granted entries, with `/` after directories. |
| `read`, `read_file` | Relative path. Returns bounded file text. Each name needs its own grant. |
| `grep` | Go regular expression. Searches lines of granted files. |
| `search` | Literal text. Returns matching lines with file names and line numbers. |
| `go_diagnostics` | Relative path. Reports Go syntax errors without building, loading dependencies or running the program. |
| `edit` | A JSON string such as `{"path":"add.go","edits":[{"oldText":"a - b","newText":"a + b"}]}`. Each match must be unique in the original file. Replacements cannot overlap. Review the combined span, including text between matches. |
| `write` | A JSON string such as `{"path":"notes.txt","content":"Ready\n"}`. Replaces the entire staged file. Empty content clears it. To write a new document, stage an empty file first and grant its path. |
| `edit_file` | A JSON string such as `{"path":"add.go","old":"a - b","new":"a + b"}` in the `input` field. The old text must match exactly once. An empty replacement deletes that match. |
| `run_check` | Relative path. Sends the entire file to the approved checker on stdin. Returns pass or fail, never process output. |

Add `write` to both tool lists only for a workflow that needs whole-file replacement. The 512-byte tool input limit includes the inner JSON. Each side of the review must fit 4,096 UTF-8 bytes. For `write` this includes the entire original file. Chat never receives edit, write or process permissions.

Each edit, write or check pauses the agent. Inspect the **file SHA-256** and exact replacement or command. [Return the proposal for revision](#return-an-agent-draft-for-revision), or approve or reject it in the browser or CLI using the current `task.model.seq`:

```sh
./tuktuk workspace <run-id> <task-id> <seq> approve
./tuktuk workspace <run-id> <task-id> <seq> reject
```

Choose one. Approval requires typing `approve`. It authorizes this action once and resumes the remaining model budget. Rejection stops this agent. A changed digest or revoked grant prevents application. A restart preserves pending proposals. If the journal records approval without an outcome, inspect the file or checker before starting another run. TukTuk will not repeat the action. Review and copy approved changes back to your checkout yourself.

API clients must send `workspace` (the reviewed workspace ID) alongside `maxTurns` on the model command. To decide, send a body such as `{"taskId":"c-repair","seq":7,"commandId":"review-1","decision":"approve"}` to `POST /api/runs/{id}/workspace`. Substitute the task ID and proposal sequence. Use `"decision":"reject"` to decline. Choose a fresh command ID for each decision. After a lost response, read the run first. Repeat only the identical command with the same ID.

### Workspace limits and trust

Linux must expose `/proc/self/fd` and `/proc/self/fdinfo` so TukTuk can open the checked file descriptor and reject mount crossings. `read` and `read_file` mark a shortened result with `[truncated]`.

Use a dedicated private directory tree owned by the service account (`0700` directories, `0600` files or `0400` for read-only files). Stage regular UTF-8 text up to 64 KiB per file. Use ASCII letters, digits, `_` and `-` in names, with dots permitted after the first character of each path component. Links, mount crossings and unlisted paths are not allowed. Results are bounded to 4,096 bytes. File contents and proposals may remain in plaintext in the journal even when inspection blocks inference. Use separate stages for different trust boundaries. Do not run another writer against a live stage.

`run_check` requires an explicit `TUKTUK_PROFILE=connected`, a local account and the tool in both lists. Add a `check` object to that model’s workspace grant with `path` (absolute path to a trusted, installed ELF executable), `args` (fixed string array) and `sha256` (lowercase executable digest). The command runs from `/` with an empty environment and a two-second timeout. The model cannot supply arguments. Arguments are visible in reviews and journals. Never include secrets or grant a shell, interpreter or checker that executes its input.

**A digest is not a sandbox.** The checker runs with the server account’s OS authority. Protect the executable and its dependencies from modification and restrict filesystem and network access at deployment. Leave this tool disabled if the checker cannot be trusted. See the [Milestone 11 plan](roadmap/plns/MILESTONE-11.md).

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

## Use built-in plugins

Open **Workspace → Plugins** in the browser and enter the server login code, or type `/tools` in the terminal. Select a plugin, review its permission and enable it. Open it from the list. In the terminal, use the arrows and Enter to choose actions, PgUp/PgDn to scroll, `r` to reload the plugin’s home screen, `d` to disable it and Esc to go back. Type the requested word to confirm a change. Pasting cannot confirm.

The six original plugins come installed. The other modules ship in the executable and need a local install before you enable them. All start disabled. Permissions apply to the whole TukTuk home and survive restart. Disabling a plugin blocks new requests, but cannot recall work already sent. Browser **Lock** clears the code without disabling plugins. Restricted and air-gapped deployments block all plugins. Imported `.tuk` cards cannot use built-in permissions.

Keep the configuration files below in `$TUKTUK_HOME` (default `~/.tuktuk`) with mode `0600`, owned by the server user. The examples use fictional prices and local services.

| Plugin | What to configure and expect |
| --- | --- |
| Usage monitor | Collect provider-reported tokens, cache reads and writes, and costs from the time you enable it. Missing figures stay unknown. Disabling or restarting clears the counters. |
| Git | Put `{"project":"/home/you/src/project"}` in `git-repos.json`. Only grant trusted checkout roots, including their Git metadata and configuration. Requires `/usr/bin/git` 2.45+ and a real `.git` directory. Browse branches, changed files and staged or unstaged diffs. Diffs omit untracked files and submodule changes. |
| File Explorer | Use a local model’s existing `workspaces` grant in `models.json`, for example `"workspaces":{"demo":{"id":"sample","files":["src/main.go"],"tools":["read_file"]}}`. Stage the file at `workspaces/sample/src/main.go`. Only approved readable files appear. Previews show up to 4 KiB. |
| Agent Monitor | Start a [workflow with an agent step](#run-a-bounded-agent). Inspect progress, review status and up to 8 KiB of an answer. Recent results cover up to 24 agent steps. |
| Memory | Put `{"personal":"write","reference":"read"}` in `memory-scopes.json`. Write includes read access. Removing a scope hides its plaintext notes without deleting them. Select **Prepare note for draft**, then **Add to draft** (`c` in the terminal). Review the draft before sending it to a model. |
| MCP | Put `{"servers":{"local":{"url":"http://127.0.0.1:8123/mcp","tools":["echo"]}}}` in `mcp.json`. Use a trusted Streamable HTTP service with HTTPS or a loopback IP. Set `token` inside the server entry if it needs bearer authentication. Browse an allowed tool, inspect its schema, enter a JSON object and review the destination and arguments before confirming. A call can change external state. Check the service before repeating an uncertain call. |

The Usage and Agent monitor home screens refresh every five seconds while open. For estimated costs, put rates in USD per million tokens in `usage-pricing.json`, then re-enable Usage monitor:

```json
{"usd_per_million":{"demo":{"input":2,"output":8,"cache_read":0.5,"cache_write":2.5}}}
```

Only specify separate cache rates for categories the provider reports. If an estimate needs a missing token count, the monitor reports the cost as unknown. Set `"chat_completions_include_usage":false` at the top level of that file if your Chat Completions server rejects `stream_options.include_usage`.

### Install oh-my-tuktuk modules

With the server running, choose individual modules or a bundle in **Plugins**. From a second terminal, for example:

```sh
./tuktuk plugin install oh-my-tuktuk/minimal
./tuktuk plugin install omt-marketplace
./tuktuk plugin list
```

Open `/tools` or **Workspace → Plugins**, review each permission and enable the modules you want. Open **Marketplace** to search the local catalog or check a bundle’s contents. Use `/omt` for the workspace. A module may require separate operator configuration, an approved service or a local executable. Read its setup instructions before sending data or starting work.

| Bundle | Selection |
| --- | --- |
| `minimal` | Workspace, sessions, context, models and usage |
| `developer` | Workspace, planner, files, Git, terminal, language server, debugger, evaluation and forge |
| `agents` | Workspace, agent monitor, planner, advisor, vibe, models, memory, skills, rules and MCP |
| `research` | Workspace, research, browser, search, evaluation, context and media |
| `full` | All modules, including collaboration and marketplace. Equivalent to `tuktuk plugin install oh-my-tuktuk`. |

`plugin update oh-my-tuktuk` selects the modules in the running build. It does not download code. Upgrade the executable to get new implementations. Installation and updates preserve matching permissions but never grant new ones. Use `plugin disable omt-marketplace` to revoke access or `plugin remove omt-marketplace` to uninstall it locally. Removal does not delete configuration, notes or journal history. **Removing a bundle removes its shared members too**, even if you installed them separately.

#### Configure optional capabilities

Keep these files private in `$TUKTUK_HOME`. Open the corresponding module for its configuration format. The **Usage monitor** asks for permission again after upgrading. Its live counters still reset; `usage-budgets.json` adds advisory thresholds and an opt-in option to save history manually.

| Module | Setup and boundaries |
| --- | --- |
| Sessions and context | Allow exact account/model pairs in `omt-sessions.json`. Review the destination before resuming, branching or preparing a shorter draft. |
| Models | Define roles and presets in `omt-models.json`. Reasoning levels are stored preferences, not provider overrides. |
| Planner and Advisor | Create plans locally. Choose the reviewer in `omt-advisor.json` and authorize each model call separately in Workflows. |
| Skills and rules | Review private catalogs in `omt-skills-catalog.json` and `omt-rules-catalog.json`. Prepare text for the draft explicitly. |
| Files and Git | Search and edit within staged grants. A staged edit does not update the original checkout. Git writes require `git-writes.json` in addition to the repository grant. |
| Terminal and evaluation | Configure pinned local images in `omt-runtime.json`. Requires rootless Podman and delegated cgroup v2. Containers have no network or checkout mounts. |
| Research | Define fixtures and variants in `omt-research.json`. Run built-in text experiments or provide a pinned local benchmark image. |
| Browser and search | Configure a dedicated WebDriver service in `omt-browser.json` and SearXNG in `omt-search.json`. Enforce browser network limits and session expiry at the service. |
| Forge and media | Configure approved repositories in `omt-forge.json` and media providers in `omt-media.json`. Stage image and audio files in `omt-media-inputs/`. Voice uses recorded turns, not a live microphone. |
| Collaboration | Share selected messages on the local server. Give guests a room invitation, never your server login code. Controllers can post messages, not authorize tools. |

For imported cards named `omt-*`, use `tuktuk plugin enable card/<id>` to distinguish them from built-ins.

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

Edit `"$home/plugins/handbook/ui.json"` while a review is open. The server checks enabled files every second and refreshes the card without resetting the review. Titles and body text are plain text, never HTML. Each file is limited to 64 KiB. Invalid v1 text edits keep the last valid card in memory. Correct them before restarting. Version 1 accepts only the `ui:inspector` permission.

`plugins/enabled.json` records grants. Copying a directory into `plugins/` does not activate it. Removing its entry revokes the grant. `layouts/default.json` stores appearance preferences. On narrow screens the inspector starts collapsed. Before downgrading to a version that accepts only `theme` and `inspectorOpen`, back up the layout and remove `accent` and `density` from the working copy with the server stopped.

[Version 2 inspector packages](roadmap/plns/EXTENSION-ISOLATION.md) can transform their own text with bounded instructions. They need a separate offline grant pinned to the reviewed files. The v1 enable command cannot authorize a transform. Neither version can run native code.

## Move a card to another installation

The browser and terminal share the same packages, display permissions and live updates. Open **Workspace → Cards** from the browser’s activity button and enter the current server login code. Select **Lock**, switch tabs in Workspace or close Workspace to clear the code. In the terminal, enter `/plugins` to use your existing operator connection.

In the terminal, press `i` to preview a local `.tuk` file before import. Use the arrows and Enter to inspect a card’s ID, version, display text and requested permissions. Press `l` in the list for live cards, `r` to refresh the list or Esc to go back. Type confirmations yourself after reviewing the full text.

| Action | Terminal key | Result |
| --- | --- | --- |
| Import | `i` | Stage an archive without granting access. |
| Enable | `e` | Grant v1 display in both clients. |
| Export | `x` | Save the last validated enabled package to a new `.tuk` file. |
| Disable | `d` | Withdraw v1 display and retain the files. |
| Update | `u` | Replace an inactive or disabled package with the same ID and version. It stays inactive until approved. |
| Remove | `r` in preview | Delete an inactive or disabled package. |

Disable a card before replacing or removing it. If another operator changes the package during review, refresh and inspect it again. For v2, [grant and revoke transforms offline](roadmap/plns/EXTENSION-ISOLATION.md). Restricted and air-gapped deployments block plugins in both clients.

Or use the CLI:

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

Stop the server before using `tuktuk storage`. [Storage maintenance](roadmap/plns/STORAGE-LIFECYCLE.md) covers offline verification, retention by age, lossless compaction and restoring an exported terminal run with a trusted digest. Compaction keeps every event, including sensitive data. It does not remove history or replace backups.

The server reads older journals without rewriting their history. New task checkpoints use `task.transition` records. Back up the home before upgrading: older binaries cannot read those records. If a write fails, stop and restart the server to recover the affected run before retrying.

Four shared execution slots bound active workflow work across runs. Human waits do not occupy a slot. Closing a tab does not cancel a run. On shutdown the server stops accepting work and interrupts active requests before releasing the home lock. If an external write might have reached its receiver, check its outcome before resolving it.

To set service admission limits, create a private `limits.json` (mode `0600`) in the home and restart. Omit the file to keep the default behavior. Both limits are required when the file exists:

```json
{"version":1,"maxMemoryBytes":469762048,"maxJournalBytes":1073741824}
```

`maxMemoryBytes` checks Go-managed memory plus the known input or history size before admitting new runs, replay records and history reads. It is a pressure threshold, not a hard process limit. `maxJournalBytes` caps the combined file lengths of live and compressed run journals. It excludes audit logs, temporary files, exports and other home data. Use a cgroup and filesystem quota for hard host limits.

Leave room for outstanding results and reconciliation. A refused append stops that run. If you receive HTTP `507`, check whether the command committed before retrying. For disk exhaustion, stop the server, compact eligible runs or increase the limit, then restart. An over-budget home cannot resume work.

The browser pages through the journal. API clients can request `GET /api/runs/{id}?after=0&limit=64` (limit 1–128). `lastSeq` is the committed end, not necessarily the last event in the page. Pass the last **received** sequence as `after` to read the next page. Add `?summary=1` to run commands to omit historical events from replies. Unpaged snapshots remain available. Keep the journal readable while the service runs, including after completion.

The browser and CLI share one local operator identity. `tuktuk run` prints its command ID to stderr before submission. If the reply is lost, check run history or retry `POST /api/runs` with the same `planId`, `input` and `commandId` to recover the original run. Changed content under that command ID conflicts. **Running the CLI command again creates a new run and can repeat external writes.**

## Restricted deployment

Set `TUKTUK_PROFILE` on **the server**, not the client. Restart to change it. The trusted administrator must protect the launch configuration. Unset or empty preserves earlier behavior; an unknown value stops startup.

Removing a connector grant blocks new deliveries. It does not cancel a run that already accepted a delivery. Use the run's stop command for that. Model discovery may query the currently granted catalog to verify the binding. If the binding changed, the old authorization cannot be used for inference or workspace access.

| Profile | Maximum service access | Extensions and signed hooks |
|---|---|---|
| `connected` | Existing grants, including cloud only if enabled separately in `models.json` | Available |
| `restricted` | Approved loopback tools and local model accounts with inspection rules | Disabled, including reload and export |
| `air-gapped` | No tool or model service requests, including loopback | Disabled |

For example, add `"pii_patterns":["[[:digit:]]{3}-[[:digit:]]{2}-[[:digit:]]{4}"]` to a model account to block prompts containing that format. Use Go regular expressions. Rules match text, not meaning: they can miss reformatted data. They do not scrub storage, model responses or tool requests. Workspace tools require explicit grants for a local model. Copying text into a plan loses its provenance.

Use [data governance](roadmap/plns/DATA-GOVERNANCE.md) for named classes and destination-specific decisions. Redaction applies only to outgoing model data. Local journals retain originals. Effects can be denied but never silently rewritten after approval.

Use the [Linux service](deploy/linux/README.md) for OS controls and the [offline release procedure](release/README.md) for approved builds. A shell variable alone cannot constrain another process. Isolate receivers independently.

### Audit and disposal

After stopping the server, run `tuktuk audit checkpoint` and keep the JSON in independently protected storage. Later run `tuktuk audit verify < trusted-checkpoint.json` with the server stopped. A local head detects a missing tail, but an administrator who can replace both local files can rewrite history up to the next independent check.

The audit records action names, profile, policy version and HTTP outcomes, not bodies or credentials. A zero status precedes an action. If the result is missing, inspect the run before retrying. A successful HTTP response can represent a paused workflow. Use the run journal for individual transitions. Requests rejected before authentication and background timers are not an operator action log.

Use a separate encrypted volume and private home per retention period. Stop intake, drain or reconcile pending work, revoke credentials and stop the service before retiring a home. Preserve required checkpoints separately. Retire the whole volume and any backups under site policy; deleting individual journals also discards replay and deduplication evidence. There is no automatic expiry or secure erase.

See the [architecture](roadmap/architecture.md) and [feature matrix](roadmap/feature-matrix.md).
