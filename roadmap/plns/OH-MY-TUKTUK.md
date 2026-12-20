# oh-my-tuktuk: OMP features in the terminal and browser

**Proposal only.** Build `oh-my-tuktuk` as a seventh, opt-in [built-in plugin](../../README.md#use-built-in-plugins). A user should be able to plan a change in one client, delegate it, inspect the work in the other client, request revisions, and approve only the changes they reviewed. Both clients must also support the entire journey independently.

## What counts as parity

Target the user-facing features of Oh My Pi (OMP), including optional modes and tools. Match the outcome, permission checks, recovery behavior and controls. The web client needs a visible alternative to every shortcut. The terminal needs a keyboard path to every browser action. A link to a terminal session, a read-only view of an interactive tool, or a command that only works in one client does not count.

The inventory below groups features for planning. It is not yet an exhaustive comparison to a pinned OMP release. Before coding, record the exact OMP build, platform, bundled extensions, optional dependencies and the TukTuk comparison revision. Use a clean profile and synthetic repositories. Repeat with optional features enabled. Do not import a personal OMP home or its credentials.

1. Enumerate launch options, subcommands, slash commands and aliases, settings, keybindings, tool schemas, agent types, providers, integrations and extension contributions. Compare runtime discovery against the CLI reference, interactive help, RPC command list and bundled documentation. Include TUI-only modes such as `/vibe`. Record anything that only appears during a run, on a particular platform or with an account connected.
2. Give each behavior a stable ID, source/version, prerequisites, sample input and observable outcome. Record its TukTuk equivalent or gap, required grants, milestone, owner, terminal steps, browser steps, negative case and evidence for each client. Split compound actions: reading a diff, staging a hunk and committing are separate rows.
3. Track each row as **missing**, **partial**, **blocked** with a reason, or **verified in both**. Record policy differences explicitly. A blocked feature is an open gap, not a pass. Keep CLI, SDK, RPC and service-only entry points in a companion checklist and map the operations they expose to both UIs. Distinguish user-installed third-party plugins from the ability to install and run them.
4. Freeze that baseline for a release. Diff subsequent OMP releases separately. Do not claim full parity while rows are missing, partial, blocked or unclassified.

Reference starting points: OMP’s `cli-reference.md`, `keybindings.md`, `slash-command-internals.md`, `rpc.md`, `settings.md`, `agent-hub.md`, `tools/`, `session-operations-export-share-fork-resume.md`, `approval-mode.md`, `vibe-mode.md`, `autoresearch.md`, `collab.md` and `user-facing-packages.md`. For TukTuk, compare the [client contract](UX-01-09.md), [API](API-V1.md), [feature matrix](../feature-matrix.md) and current executable. The matrix describes the foundation and may lag individual plugins.

## Packaging and ownership

Ship the entry point in the TukTuk executable. Enabling it grants access to the workspace interface only. Do not enable the other six plugins, widen a model grant, start a process, contact a provider or scan the checkout. Show a locked feature’s reason and take the operator to the existing review screen. Keep the six plugins independently usable. Disabling the workspace must not change their permissions.

A downloadable `.tuk` cannot implement this today. [Inspector packages](EXTENSION-ISOLATION.md) can display text or transform their own text; they cannot launch agents or execute arbitrary code. Preserve that boundary. If separate installation becomes a requirement, review a versioned package format for declarative contributions and separately installed helpers. Never turn a card import into an executable install.

Use TukTuk sessions, workflows, tool grants and reviews as the source of truth. Do not require OMP to be installed. An OMP process behind `omp --mode rpc` would be useful for comparing behavior, but it has its own settings, history and tool authority. RPC also changes some defaults and does not expose every interactive mode. Do not route an unsupported action to OMP as a fallback.

| Existing component | Reuse | Gap to close |
| --- | --- | --- |
| Usage monitor | Current-window tokens, cache and cost | Opt-in historical rollups by run, agent, model, tool and project. Show missing data separately from zero and estimates. |
| Git | Approved repositories, status, branches and diffs | Reviewable hunk staging, commit, worktree isolation, conflict handling and remote operations with separate write and network permissions. |
| File Explorer | Explicitly staged, readable files | Search, references, richer previews, edit proposals and a separately authorized path between a checkout and its stage. A Git grant is not a file grant. |
| Agent Monitor | Active agent progress and recent result previews | Parent/child tree, transcripts, budgets, steering, pause, cancellation, parked workers, revival and patch collection. |
| Memory | Scoped notes and manual insertion into a draft | Search, pinned context, lessons, summarization, recall, retention and optional backends. Automatic use needs distinct consent. |
| MCP | Approved Streamable HTTP tools, schemas and manual confirmation | Server lifecycle, transports, authentication, resources, prompts and model-requested calls through the same review policy. |

## One workspace, two clients

Proposed entry points: `/tools` → **oh-my-tuktuk** and **Workspace → Plugins → oh-my-tuktuk**. Once enabled, add `/omt` in both composers and a persistent **Agent workspace** button in the browser. Keep ordinary chat tool-free by default. The [native chat tool toggle](../../README.md#use-tools-in-chat) is separate and must not acquire agent workspace permissions. Make the current mode, workspace, account/model, allowed tools, remaining budget and pending decisions visible before sending.

| Task | Terminal | Browser |
| --- | --- | --- |
| Find an action | `/omt` opens a searchable command list. Reserve existing TukTuk commands and offer remappable OMP-style bindings. | Search the same command list from a button or keyboard. Show disabled reasons and current bindings. |
| Plan and run | `/omt plan`, edit steps, review the run, then start explicitly. | Plan tab with editable steps, model and budget review, then **Start**. |
| Direct workers | `/omt agents`, tree/list toggle, inspect one worker, then steer or stop it. | Agent tree with a selected worker’s timeline, usage and controls. On mobile, drill into one worker at a time. |
| Review a change | `/omt changes`, select file and hunk, inspect evidence, request revision or confirm. | Changes tab with inline or split diff, checks and the same decisions. Show the exact destination and revision. |
| Continue work | `/omt sessions`, filter a branch tree, resume, fork or prepare a handoff. | Session history with branch selection and a preview of what the next request will include. |
| Manage access | `/omt permissions`, inspect effective grants and revoke. | Permissions page with source, scope, expiry, dependent features and revocation. Lock clears client credentials. |

Keep the transcript and unsent draft when opening a panel. Restore focus and selection on return. Store drafts locally to the current client unless sharing is explicitly requested. Treat paste as input, never as approval. Preserve the existing 48×10 terminal minimum, plain text mode, browser keyboard navigation, screen reader labels and touch controls. Use a single-pane layout on narrow screens. Do not take over browser shortcuts or existing TukTuk keys silently.

## Shared implementation contract

- **Catalog and actions.** Start in [`internal/builtin`](../../internal/builtin/types.go) and the [built-in routes](../../internal/server/builtins.go). Use the existing permission and `/run` endpoints for short pages. The current `Page` carries text, actions and optional context. It cannot describe an editable tree, structured diff or live job. Introduce typed views only when the first interaction needs them. Use stable action IDs and validated arguments, never executable UI payloads or arbitrary URLs. Unknown actions fail closed.
- **Long-running work.** The current built-in handler times out after 30 seconds. Start or attach to a durable run and return its ID. Use existing run views, reviews and event cursors. On reconnect, fetch a snapshot and continue from its cursor. Deduplicate updates and recover gaps. Opening a view must never dispatch a request. Keep plugin routes separate from `/api/v1`.
- **Authority.** Check deployment profile, operator authentication, plugin state, workspace and model grants, tool scope and action-specific approval on the server. Recheck before dispatch. A child can only narrow the parent’s authority. Distinguish read, write, execution, network, secret use, delegation and sharing. Expose once-only and revocable scoped grants where policy permits. No preset, project file, hook or model may override a denial. Restricted and air-gapped profiles continue to block built-ins.
- **Concurrent clients.** Bind a decision to the run/task, expected sequence, destination, input or patch revision, current policy and command ID. A duplicate submission retrieves the recorded outcome. Reject a different decision against a stale revision and show the current state. After a disconnect, distinguish pending, completed and uncertain effects. Never automatically repeat an uncertain operation.
- **State.** Keep execution facts in the journal. Store only private, versioned preferences and indexes outside it. Rebuild indexes from authorized records where possible. Track source permissions through summaries, handoffs, artifacts and exports. Recheck them before sending data elsewhere. Do not log tokens, prompts, tool arguments or file bodies in audit metadata. Show users what the execution journal retains in plaintext.
- **Runtime changes.** Follow the [foundation freeze](../decision.md#foundation-freeze-after-milestone-28). For each missing primitive, first try a workflow or isolated integration. If that fails, document at least two consumers, the smallest contract change, old-reader behavior, replay, migration, rollback and resource cost. Examples: durable child controls for delegation and research; bounded artifacts for large diffs and attachments. Review [new dependencies](../feature-matrix.md#dependency-approval) separately.

## Delivery order and exit checks

Each milestone includes server behavior, both clients, help, permission-denied states and recovery tests. A milestone can ship independently under its own feature controls. It does not establish full parity.

### 0. Reference inventory and test cases

Produce the versioned comparison above. Capture representative OMP journeys for a read-only question, an edit and check, parallel workers, an interrupted run, an extension and a shared session. Record differences between interactive, RPC and headless behavior. Measure TukTuk startup, typing, rendered frames and memory with the plugin absent.

**Exit:** every discovered action has a row and a proposed test. Identify which rows need a design decision before implementation. No runtime change in this milestone.

### 1. Workspace and command discovery

Register the plugin, implement enable/disable, capability discovery, command search, contextual help, shortcuts, themes, layout preferences and navigation into the six existing plugins. Start with a read-only run overview. Add a shared action fixture for terminal and browser renderers. Do not add menu entries for unimplemented actions.

**Exit:** enable on a fresh home, open an existing run from each client, navigate to an independently enabled plugin and return without losing the draft. Revoke access in one client and reject the next request from the other. With the workspace off, no extra polling, model requests or helper processes remain.

### 2. First complete coding journey

Support **Ask**, **Plan** and **Code** as explicit modes. Ask preserves chat semantics. Plan produces editable steps and todos without file writes, execution or worker dispatch. Code pins a bounded agent workflow after review. Start with [local staged files](../../README.md#review-a-coding-agent), search, reads, Go diagnostics, proposed edits, approved checks and feedback. Display tool inputs, results, truncation and errors. Respect the current 2–8 turn budget and 16 KiB prompt limit. Stop for review rather than silently chaining runs.

**Exit:** use a staged Go function that subtracts instead of adding. Plan in the browser, start in the terminal, reject the first proposal in the browser, revise in the terminal and approve the corrected staged edit. Verify the checkout did not change. Repeat with client roles reversed, then complete the entire flow in each client alone. Reject a stale diff and an unlisted file.

### 3. Composer, conversations and context

Add multiline history, undo/redo, optional Vim bindings, external editing where authorized, completion, transcript search, tool-detail levels, queued follow-ups, steering, side questions, retry and stop. Add structured questions with notes and explicit answers. Support named, pinned and ephemeral sessions, trees, fork, rewind, checkpoints, crash restore, handoff, imports, redacted export, retention and deletion. Separate context compaction from journal disposal. Preview instructions, file references, attachments, token use and omitted content. Preserve sources for summaries and sticky rules.

**Exit:** interrupt a stream with a queued follow-up. Resume in the other client without duplicating a send or accepting partial output as final. Fork an earlier turn without changing the original. Block an oversized prompt and a handoff to an unauthorized destination. A rewind cannot undo an external write.

### 4. Models, profiles and usage

Extend existing Chat Completions, Responses, Anthropic Messages and plan-account flows. Inventory remaining provider protocols and login methods separately. Add profile isolation, model roles, presets, temporary selection, supported thinking and speed controls, per-agent overrides, account pools, quota/reset displays, prompt caching, local models, benchmarks and optional historical statistics. Resolve roles to approved exact IDs before review. Treat judge, advisor, title, prediction, summary and fallback calls as independently budgeted destinations.

**Exit:** switch roles without sending prior history to another account. Reject unavailable model IDs before dispatch. Simulate exhausted quota, missing pricing and revoked credentials. Never cross from a plan to paid API use without consent. Confirm disabling historical collection stops new writes.

### 5. Agent Hub and autonomous modes

Build a shared parent/child roster with activity, messages, usage, transcript access, results and artifacts. Add named agents, parallel batches, dependency ordering, structured results, concurrency limits, wait, steering, cancellation, parking and revival. Isolate writers and review patch conflicts. Support goal and loop modes, planning-to-implementation handoff (prewalk), advisor/watchdog review, director/worker mode (`/vibe`) and benchmark-driven research (`/autoresearch`). Define incompatible modes and stop conditions before enabling each one.

**Exit:** run two independent workers and a reviewer that waits for both. Stop one worker, reconnect, inspect both results and resume only the intended work. Prevent overlapping edits from silently winning. Enforce one parent budget across retries, children and helper calls. Research stops at its limit and preserves the measured result.

### 6. Developer tools and isolated execution

Expand file operations, glob, text and semantic search, structured document readers, syntax-tree search and edits, language servers, debugging and diagnostics. Extend Git with selective staging, commit composition, branches, worktrees and remote review. Add separately authorized shell and PTY jobs, service logs, cancellation, notebooks, persistent Python/JavaScript evaluation and remote workspaces. Use isolated helpers with explicit filesystem, environment, network, time and output limits. Never repurpose the current fixed `run_check` permission as a shell grant.

**Exit:** inspect a symbol, propose a rename, run an approved test and commit only the reviewed hunks while preserving unrelated staged and unstaged edits. Deny an out-of-scope path and network destination. Stop a job and verify its children exit. Without the helper, basic chat and staged editing still work.

### 7. Skills, memory, rules and extensions

Support project instructions, prompt templates, custom commands, skills, rule matching, stream-time rules, hooks, agent definitions and system-prompt customization. Show origin, precedence and conflicts. Add scoped memory retrieval, lessons, consolidation, edit/delete and optional local or remote stores. Extend MCP lifecycle, transports and review. Add package discovery, inspection, install, update, pin, disable, reload, rollback and removal. Separate declarative contributions from executable extensions. Require review for changed code or increased permissions.

**Exit:** import a package without executing it, inspect conflicting commands, enable an approved contribution and roll back an update. Revoke a source and prevent derived context from reaching a model. Confirm an MCP call exactly once across two open clients. A project hook cannot grant itself authority.

### 8. Connected tools and rich media

Cover web search and retrieval, GitHub/GitLab, issue and pull-request workflows, authorized browser and desktop interaction, visual evidence, rich file and image input, image generation, speech input/output and live voice. Inventory specialist tools, including binary inspection and defensive scanning, as separate capability rows. Add bounded artifact previews suitable for text terminals and browsers. Identify the selected account, tab, device or destination before a consequential action. Require explicit capture and publication consent.

**Exit:** drive a disposable browser against a local fixture, inspect the result in both clients and revoke the session. Verify no other tab or device is accessible. Test unsupported media, unavailable helpers, cancellation and forbidden uploads. Account-specific rows require evidence for that adapter, not just a generic HTTP fixture.

### 9. Sharing, automation and remaining parity gaps

Separate local two-client use from multi-user collaboration. Add view-only and control invitations, revocation, redacted session sharing, recording, playback and explicit publishing. Review transport and identity before enabling remote access. Guests never receive the operator bearer. Map headless runs, SDK, RPC, Agent Client Protocol, provider gateways, automation services, setup, updates, diagnostics, storage cleanup and reporting to supported operator actions. Review every unclassified or blocked row from milestone 0.

**Exit:** a viewer cannot send, steer or approve. A revoked controller loses access on reconnect. Replay never executes a recorded action. Test supported automation clients against the same authorization rules. Publish the exact verified baseline and unresolved differences rather than a percentage based on milestone count.

## Execution and release gates

Start with milestones 0–2 in order. After the action and run contracts settle, split session work and model work between independent owners. Agent orchestration depends on both. Isolation work can proceed alongside it, but worker writes, research and executable extensions depend on proved isolation. Name one integration owner for shared routes, persistence, command IDs and cross-client fixtures. Assign each feature owner both client paths. Review permissions and recovery independently before merge.

For each slice, run the affected Go packages with `-race`, the TypeScript check and embedded web build when applicable. Exercise the actual executable in a PTY and Chromium using a disposable home, local provider and MCP fixtures. Cover 48×10 and wide terminals, resize, `NO_COLOR`, phone and desktop widths, keyboard-only use, focus, cancellation, lock, restart, duplicate commands and stale reviews. Capture visual evidence and assert the underlying file, run or dispatch count. Use the [workspace performance targets](UX-01-09.md#qualification-and-rollback) for local interaction. Compare idle and active costs against the baseline.

Release disabled by default. On disable, reject new plugin actions, withdraw pending plugin approvals, stop plugin-owned subscriptions and helpers, and surface accepted runs for inspection or cancellation through core controls. Never report an external effect as undone. Keep older clients working with the six existing plugins. Before any storage migration, preserve the matching executable, stopped home and audit checkpoint. Follow the [rollback procedure](API-V1.md#verify-an-upgrade-and-retain-a-rollback-pair) and reconcile external effects before resuming intake.
