# TukTuk architecture

TukTuk is a server-first workflow engine. The [Linux foundation](../README.md) runs versioned JSON workflows with scalar branches, human approvals, single-use signals, absolute deadlines, parallel tasks, joins and cancellation. One Go executable serves both the CLI and an embedded TypeScript browser UI. It does not launch Pi.

**Delivered:** a single local operator, a versioned loopback API, signed bridge events and callbacks, a synced event log, restart recovery, action-bound reviews, [bounded agent loops](../README.md#run-a-bounded-agent), a run timeline, saved layout and portable inspector cards. [Deployment controls](../README.md#restricted-deployment) include profile ceilings, destination-specific data policies and an audit chain. The Linux service templates constrain the server, not external receivers. Extensions can run separately granted text transforms, not native code. Vendor event connections and model-directed external effects remain planned.

## Future example: route a Salesforce case

An authenticated connector receives a case update. A rule checks the account and routes routine cases to the right queue without calling a model. For ambiguous cases, a local decision model scores urgency. The workflow can ask a language model to draft a reply from permitted fields. A reviewer can edit or reject the draft before a separate, authorized action writes it back to Salesforce.

If the selected provider cannot receive the case data, the workflow routes the case to a human without sending the request. The same engine can run a GitHub review workflow by changing the trigger, steps and permissions.

## What belongs in the server

Borrow DSH’s separation of the harness from its interfaces, Pi’s small agent loop and OMP’s precise coding tools. Start with one server per OS user and restricted workers. Keep scheduling independent of HTTP and the UI so an approved host can embed the same engine with the same policy checks.

| Component | Responsibility | Boundary |
| --- | --- | --- |
| Client API and connectors | Authenticate callers, validate incoming events and stream authorized updates | A source can trigger only workflows explicitly assigned to it. |
| Workflow engine | Schedule steps, enforce limits, pause for decisions and resume runs | Only the engine advances run state. Individual steps cannot grant permissions. |
| Run and session store | Record ordered events, checkpoints and pending decisions | A run tracks one workflow execution. A session holds a conversation across turns. |
| Agent loop | Call a model and dispatch tools within a bounded step | Serialize turns in one session. Independent agents can run concurrently. |
| Context and memory plugins | Retrieve permitted data and assemble inputs in a stable order | Every contribution has a source, scope and access policy. |
| Model adapters | Invoke an approved model using its declared input and output types | No requirement for chat messages, tokens or streaming. No silent provider fallback. |
| Capability registry | Select tools, connectors and models for a run | A registration makes a capability available, not authorized. |
| Policy and execution | Check each action, obtain any required approval and dispatch it to a restricted worker | The model cannot grant permissions. The OS enforces worker limits. |

## Workflow execution

Define a workflow as versioned data: input types, named steps, permitted actions, transitions and limits. Start with declarative JSON. An optional TypeScript builder can emit the same plan at authoring time. The server validates the plan without running authoring code or requiring a JavaScript engine just to load a workflow.

Version 1 accepts up to 64 reachable steps in an acyclic graph. Each run pins its validated plan and input. The server appends and syncs each event before advancing or notifying readers. Restart reconstructs the next step from committed transitions, truncates only an unfinished final record and refuses a corrupt complete record. The SHA-256 chain detects accidental corruption. It cannot authenticate history or detect a writer who replaces the chain or removes its tail.

The server validates every journal before resuming work. It retains live state, command receipts and a per-record index, then reads historical payloads from disk on demand. [Archiving](plns/STORAGE-LIFECYCLE.md) compresses older terminal journals but retains replay evidence. Indexes, plans, inputs and published outputs still consume memory. [Admission limits](../README.md#recovery-and-limits) do not evict data.

- **Triggers:** A local operator or a [signed bridge](../README.md#receive-signed-events) can start a run. TukTuk validates the source’s event type and payload, then pins the route without its key. A callback can supply only the declared root signal on the original source’s run. Operator privileges never come from a payload. Schedules, polling and native vendor subscriptions remain planned.
- **Control flow:** Support conditional branches, parallel steps with explicit joins, bounded loops and nested workflows. Pin the plan version per run. Record external inputs, model outputs, human decisions and any ordering that affects a branch. Given the same plan and recorded inputs, the scheduler must choose the same transitions. A fresh model call need not return the same answer.
- **Recovery:** Validate every journal before dispatch. Checkpoint completed steps. The [loopback effect adapter](../README.md#send-a-local-effect) records intent before sending. For unfinished requests, retry only within the receiver’s deduplication window or after authoritative confirmation of absence. Otherwise stop for reconciliation. A recorded uncertain result requires an operator, not another restart.

## Events, hooks and human decisions

Publish typed events for run, step, model, tool and approval outcomes. Allow authorized users to register custom events and actions. An observer sees only permitted fields. A separately authorized subscription can start another workflow. Track the originating event and bound trigger depth to prevent feedback loops.

Today a private effect grant can [require review before sending](../README.md#require-review-before-sending). Its ordered hooks set a field, deny a matching body or request review. The engine reruns the hooks on edits and binds the decision to the specific proposal. Future plugin hooks must respect the same constraints. Hooks cannot rewrite committed events, remove data restrictions or disable mandatory checks.

Policy determines which actions run automatically, which require a named reviewer role and which are forbidden. Persist a pending review across disconnects and restarts. An authorized reviewer may approve, reject or return an edited proposal. Revalidate edits as new proposals. Bind approval to one run, step, action, destination and exact input. Reject expired or reused approvals and recheck current policy before dispatch. **Approval cannot override a denial.**

## One session across clients

`tuktuk serve` starts the server. `tuktuk web` prints its address and current login code. The browser, `tuktuk run` and `tuktuk decide` use the same API and local operator identity. A terminal UI, session attachment and SDK are future clients.

Start with authenticated HTTP on loopback. Use JSON requests for commands and server-sent events for updates. Serve the web UI from the same origin with local HTML, CSS and JavaScript. Validate the host and browser origin, protect state-changing requests against forgery and never put credentials in URLs. Remote access is off by default.

Scope command IDs to the authenticated caller and delivery IDs to the source and trigger. Record acceptance before acknowledging it. An identical retry returns the existing run ID. Reject reuse of an ID with different input.

Each durable event has a run ID and increasing sequence number. The browser reads bounded pages and subscribes for changes from the last applied position. A notification tells it to read again, not to skip ahead. Clients that need each event can reconnect to the event stream with a sequence cursor. Closing a client leaves work running. An explicit stop command cancels work.

## Models, agents and memory

A workflow `agent` step can call pure functions or, for a local model, [explicitly granted workspace tools](../README.md#review-a-coding-agent). It keeps its pinned JSON prompt protocol and task-local observation history. The engine pins the account, model grants and workspace policy and records an intent for each attempt. The operator approves the turn budget, then decides each proposed file edit or checker invocation separately. Replay validates saved workspace observations without reading live files. A `model` step still requires one approval per request and has no tools.

With `reviewFinal: true`, a draft waits for the operator before it becomes task output. The operator can [return a draft or workspace proposal](../README.md#return-an-agent-draft-for-revision) without executing the proposal. The engine records feedback against that task and review sequence, then waits for fresh model consent. The original binding and remaining budget survive restart. No other task receives the feedback.

The built-in text contract sends validated requests through a Responses adapter. A test-only contract accepts a record and returns a score through the same dispatcher. Production plans still expose only text inference. A future model family needs its own input and output validation before plans can use it. Model output is data, not authorization to act.

### Native tools in chat

[Chat tools](plns/API-V1.md#pin-and-authorize-a-chat-run) reuse the agent loop but keep the original encoded messages as the goal and prompt. Adapters use provider-native schemas and correlate each accepted call with its recorded result. Each attempt accepts either text or one call; the final attempt has no tools. Only committed results can feed another request. Account, workspace and inspection checks still apply. The clients keep tool rows separate from messages and cannot replay them as instructions in a new run.

The three reference systems inform different parts of the design:

| Reference | Behavior | TukTuk boundary |
| --- | --- | --- |
| [Pi agent loop](https://github.com/earendil-works/pi/tree/main/packages/agent) | Returns tool results to the model under the original call IDs. It can process batches, in parallel by default or sequentially. The coding agent's optional `find` matches paths by glob. | Reuse the call/result shape, but accept only one call per inference attempt. `find` matches a fixed staged grant, not the process's working tree. |
| [Oh My Pi](https://github.com/can1357/oh-my-pi) (OMP) | Uses in-process glob and content tools, displays calls as distinct rows or cards, and dispatches under configurable read/write/execution approval tiers. | Keep tool output visible but literal; chat gets narrowly selected reads, never a general shell or OMP's approval modes. |
| [DeepSeek Harness](https://github.com/deepseek-ai/deepseek-harness) (DSH) | Uses a typed tool registry, execution guards and a separate, one-shot approval service that fails closed without an answerer. Different clients can present the decision. | Keep review and dispatch in the shared engine, not the UI. Bind a Find decision to an exact task, sequence and command ID. Do not import DSH's plugin runtime or execution hosts. |

An authorized staged `find` result can be journaled and returned to that local model like a `read_file` result. A `find_path` call instead waits for the operator to decline or choose an explicit server search scope. The private outcome is a fixed status; actual matches live only in the response to the operator. The optional [file-sharing review](plns/API-V1.md#review-and-share-one-file) binds consent to one eligible file result for the original model. The server keeps review tokens and unapproved previews in memory; the engine journals the approved text before any continuation. Replay uses the recorded result and never rescans or rereads the file. Inspection covers the raw excerpt, tool history and assembled provider request. An explicit operator `/find` has no run or provider exchange. Natural-language prompts use normal chat and never start searches by text matching.

Shared memory, isolated agent workspaces and agent messaging remain design goals.

An agent combines a model, instructions, permitted tools, context sources and a budget. Run agents in isolated workspaces. Allow direct messages and explicit artifact transfers through the server, subject to sender and recipient permissions. A child cannot inherit more authority than its parent can delegate.

SimpleCode remains independent. A proposed CLI adapter lets it start a TukTuk session, resume by ID and send review feedback. TukTuk also runs workflows without SimpleCode. An external agent runtime is eligible only if the deployment can enforce the same data and execution restrictions.

Agents request context explicitly. Optional plugins provide session, agent, workspace or organization memory with separate read and write permissions. Record source versions, ordering and size for each contribution. Attribute token usage and cache changes where supported, distinguishing estimates from provider counts. Keep required access checks in the engine even when a memory plugin is replaced.

## Milestone 8: model access

Offer three explicit choices in the CLI and browser: **Sign in with ChatGPT** for eligible plan usage, **OpenAI API key** for separately billed API calls, and **Local inference** for approved local endpoints. Show the selected account, model and billing mode before execution. If access expires, a model disappears or a limit is reached, pause for operator action. Never switch accounts, billing modes or providers automatically.

For eligible open-source, locally hosted installations, follow OpenAI’s [Sign in with ChatGPT registration flow](https://developers.openai.com/siwc/token-sharing-open-source). Persist an opaque host ID before first sign-in. Register TukTuk’s own OAuth client for the selected user and workspace, validate the ID token and check consent for plan usage. Do not reuse another application’s client ID or credentials. No Codex CLI is required.

The Go server manages [credential storage and refresh](https://developers.openai.com/siwc/token-sharing-open-source/profiles-and-sessions). Keep tokens and API keys out of browser state, journals, diagnostics and exports. Store only credential references in workflows. Recheck authorization on resume and discard cached model choices when accounts change.

For ChatGPT plan usage, fetch the signed-in account’s catalog from `GET /v1/models` and show only listed models. Use the same account’s access token for `POST /v1/responses` at `https://api.openai.com` with `store: false` and `stream: true`, following [OpenAI’s inference requirements](https://developers.openai.com/siwc/token-sharing-open-source/models-and-inference). These streaming requirements apply only to this adapter. Air-gapped profiles must block cloud sign-in, token refresh, catalog discovery and inference.

## Data access and provider policy

Use deployment profiles to set the maximum permissions. A connected profile can allow selected external APIs and models. A restricted profile can limit them to internal endpoints. An air-gapped profile uses local resources only. Workflows and users may narrow these permissions, never expand them. Restrict network access at the OS boundary as well as in the server.

Evaluate the caller, workflow, agent, model, destination, operation and data source together. Deny by default. Apply two separate checks:

1. **Before access:** Resolve the actual resource and enforce folder rules in the worker’s filesystem view. For example, deny a hosted model access to `payroll/` and `legal/` even when a local model may read them. Cover aliases, shell commands, search indexes and child processes. Carry source restrictions into summaries, tool results, memory, caches and agent messages. Recheck on model changes; exclude restricted history or block the request if its origin is unknown.
2. **Before transmission:** After all hooks and formatting, check the complete outbound payload against the exact model and endpoint. For selected destinations, run an approved local classifier for personally identifiable information (PII) before sending any bytes. Policy can block a match, require review or allow redaction followed by a fresh check. Block delivery if a required scanner fails or cannot inspect part of the payload. Send only the checked payload to the checked destination. Repeat checks on retries or destination changes.

A classifier can miss sensitive data. A clean scan cannot lift a folder restriction. Route outbound traffic through the controlled sender so tools, plugins and external runtimes cannot bypass these rules. Keep a tamper-evident audit record of actions, policy versions, decisions and approvals without copying sensitive payloads into diagnostics.

## Keep the runtime small

Use Go for the server, CLI and workflow engine. Keep scheduling, policy, storage and adapters in separate packages. Use the standard library first: `net/http` for the API, `encoding/json` for plans and `go:embed` for local web assets. Ship the base application as one executable. Neither Node.js nor a plugin host is required to run a model-free workflow.

The kernel decides ownership, joins and cleanup from committed task facts. The engine owns admission, budgets, journal writes and live dispatch. Policy distinguishes operator, source and task authority. Approval and inspection can be required together, but neither creates a grant. Recovery checks current authority before making a new external request, including a resend after the receiver reports that a write is absent.

The Go application replaces the TypeScript/Pi prototype. TypeScript is now a build tool for the browser only. Verify cancellation, worker isolation and packaging separately on each future target OS. Apply the [dependency policy](feature-matrix.md#dependency-approval) to the toolchain, runtime, model artifacts and external executables too.

Register built-in capabilities explicitly at startup. Load external extensions only from approved locations. Never execute a plugin just because it appears in a workspace.

Keep language servers, shell access and other high-privilege integrations optional. A read-only session should work without installing or starting any of them. Build a library in-house when the team can review and maintain it. Use approved security primitives rather than writing custom cryptography.

## Live extensions and portable workspaces

The only extension slot today is `app.inspector`. Version 1 displays plain text and retains the last valid UI during a bad edit while its grant and manifest remain valid. Version 2 adds [bounded text transforms](plns/EXTENSION-ISOLATION.md). Changing either file invalidates the byte-pinned grant for that version. A `.tuk` archive carries the card files and checksums, not authorization. The destination imports it inactive. Checksums do not prove who published it.

The additional slots, executable plugins and workspace features below are design options, not current permissions or commitments.

Keep customizations outside the Go executable. Store versioned, human-readable definitions under `~/.tuktuk/` in `plugins/`, `agents/`, `workflows/`, `hooks/`, `themes/`, `layouts/` and `profiles/`. Each plugin has its own directory with a `manifest.json` declaring its identity, version, compatible host API, required capabilities, requested permissions and contributions. Save edits from the UI to the same files users can edit and version independently.

### Terminal and web workspaces

Both clients display `app.inspector` cards from the same authorized server snapshot. The terminal escapes control characters and displays cards in the run inspector and `/plugins`. The browser displays them in the inspector sidebar. Neither client interprets package text as executable code. Both use the same operator-only package management API; previewing an archive grants no permissions.

Make the browser a full client for sessions, workflows, run history, agents, integrations, approvals, model settings and policy inspection. Let users arrange panels and save layouts per profile. Expose named slots such as `app.sidebar`, `workspace.main`, `app.inspector`, `session.toolbar`, `session.composer` and `app.statusbar`.

Prefer declarative widgets, forms and actions. For example, a token monitor can subscribe to authorized usage events in `app.inspector`. Displaying costs does not grant permission to pause an agent. Each control calls the server under the current user's and plugin's permissions.

Render custom HTML, CSS and JavaScript in a sandboxed frame with a separate origin, no ambient credentials and network access denied by default. Expose only a narrow, validated message interface. Do not inject plugin code or styles into the host page. Preview generated extensions with synthetic inputs before installation. Run executable backend plugins as restricted subprocesses over JSON-RPC, not native Go plugins.

### Reload without losing work

1. In development, watch approved directories for saved changes. Validate the complete candidate, dependencies, integrity and permissions before activation. New permissions require fresh authorization.
2. Stage the candidate in isolation. If validation or startup fails, show diagnostics and keep the last authorized version. A revoked permission takes effect immediately, even on an older version.
3. Switch registrations together and notify connected clients to refresh only affected panels. Preserve the active session, drafts and layout. New runs use the new version. Existing runs keep pinned versions under current policy; pause if a required version is no longer authorized.
4. When no run needs the retired version, release its subscriptions, timers and workers. Disable dependents when a required capability disappears.

Enterprise deployments can restrict reload to approved releases. Classified profiles disable live editing and reload by default. Site policy governs imports, exports and executable code in every profile.

### Export and reuse

Use a `.tuk` ZIP archive with a versioned manifest, file digests and signatures where required. Export an individual definition or a profile with selected dependencies. Include only approved portable files. Exclude credentials, permission grants, session history, private memory, audit records and machine-specific paths. Resolve secret references and local resources on the destination.

Before extraction, reject unsafe paths, links and oversized archives. Verify integrity, publisher trust, compatibility and dependencies. Show a preview and requested permissions. Import into an inactive state; activation requires local authorization. A valid checksum alone does not establish trust.


## Build order

The [durable execution roadmap](durable-execution.md) covers recovery guarantees. The [foundation plan](plns/FOUNDATION-15-20.md) links authorization, lifecycle, kernel and adapter boundaries, history and release qualification.
The [next five boundaries](plns/FOUNDATION-21-25.md) cover outbound policy, resource limits, offline storage maintenance, isolated transforms and client compatibility.
The [terminal console and qualification work](plns/FOUNDATION-26-28.md) closes the planned foundation. The [foundation freeze](decision.md#foundation-freeze-after-milestone-28) governs new work. Use workflows for business rules, inspector packages for display, and signed bridges or approved receivers for vendor integrations. Never give a package the operator credential to bypass a missing capability.

| Stage | Deliverable | Proof before moving on |
| --- | --- | --- |
| 1. Model-free engine | Run a versioned plan with rules, a human gate, policy checks and a local event log. | Process a synthetic case without Pi, a model or a repository. Resume after a restart without repeating a completed action. |
| 2. Server and clients | Expose the engine through the authenticated API, terminal and web UI. Add a connector and permissioned event hooks. | Submit a case twice, review it in another client and produce one authorized update. Reject an unauthorized trigger. |
| 3. Models and data policy | Add a decision adapter, a language adapter, scoped context and a controlled sender. | Route a case by score. Demonstrate that forbidden folder data and flagged PII never reach the selected provider. |
| 4. Agents | Add the bounded agent loop, isolated tools, cache reporting and session resume. | Resume an agent with review feedback and reject an unauthorized cross-agent transfer. |
| 5. Restricted release | Package approved inputs and local UI assets for offline installation. Verify the build, execution limits and data handling against site policy. | Rebuild offline, reject altered artifacts and demonstrate operation with public network access blocked. |

## Classified deployment boundary

Treat session history, tool output, caches, temporary files and crash reports as sensitive. Keep reconstructable content in protected session storage under site retention rules. Keep raw prompts, file contents and secrets out of routine diagnostics. Enforce network restrictions outside the application as well as in provider configuration.

Use synthetic data until the responsible security authority approves the specific build, model, configuration and environment. Local execution and a small dependency tree alone do not authorize classified use.
