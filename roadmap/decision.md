# Why I chose this stack for TukTuk

I want to run a workflow without installing a coding agent, opening a browser or calling a language model. I also want to open that same workflow in a browser, inspect a decision and change how the workspace looks without rebuilding the server. Those two requirements shaped my choice of stack.

**I chose Go for the server, workflow engine and CLI.** The [first working version](../README.md) replaces the TypeScript/Pi prototype. It runs model-free workflows and serves the browser UI. The adapter, agent and isolation decisions below describe what I want to build next.

## Why Go

I wanted to see how much of the first working system I could build with one toolchain. Go gives me an HTTP server and client through `net/http`, JSON support through `encoding/json`, cancellation through `context`, and tests through `testing`. I can use `go:embed` to ship the browser assets with the server and CLI in one executable per target platform.

I’ll keep scheduling, policy, storage and integrations in separate Go packages. I can change how a Salesforce connector works without changing how the scheduler resumes a run. I don’t need to deploy a separate service for each module.

I considered two alternatives:

- **TypeScript on Node.js** gave me a quick way to explore Pi. I could remove Pi and keep Node, but most of the prototype’s behavior belongs to Pi. There’s little first-party runtime code to preserve, and I’d rather avoid requiring a separate Node installation on production machines.
- **Rust** offers fine control over memory and resource usage. For the first release, I’m more concerned with getting permissions, cancellation and recovery right than with low-level resource tuning. Go covers the HTTP and serialization work I need without adding crates or maintaining a second backend toolchain.

The tradeoff is that I have to replace behavior the prototype got from Pi. I started with a model-free workflow that can pause for approval and recover after a restart. That gives me a way to test the engine independently of any provider.

## Why the workflow comes first

A Salesforce case might need a routing rule, a decision model that returns a score, or a person’s judgment. I don’t want to turn every one of those operations into a chat prompt. I’ll describe workflows as versioned JSON plans with typed inputs, named steps, transitions and limits. An optional TypeScript authoring tool can produce the same JSON without making the server execute user code.

I’ll use an append-only local event log and checkpoints to start. The engine can reconstruct a decision from recorded inputs without calling the model again. If a crash leaves the outcome of a Salesforce update unknown, I want the engine to reconcile it with Salesforce before trying again. That matters more to me than introducing a database service or message broker on day one.

## Why a browser UI

What I liked about DSH was being able to operate the harness from the browser. I want to start a task in the terminal, close it, then review the result in the web UI. The server owns the run. Both clients use authenticated HTTP with JSON commands and server-sent events for live updates.

I’ll write the frontend in **TypeScript, HTML and CSS**. TypeScript helps me catch mismatches between server events and UI state during development. I’ll compile it to browser-native JavaScript modules at build time and embed the output with `go:embed`. Users won’t need Node.js, a development server or a connection to a CDN.

I’ll start with native Web Components for reusable panels. If keeping the session view, workflow editor and inspector in sync requires building my own reactive framework, I’ll evaluate Preact instead.

## How I want the interface to feel

I want the current task to be the first thing I see. On a wide screen, I’ll put workspace navigation on the left, the conversation or workflow in the center and a collapsible inspector on the right. On a narrow screen, the inspector opens on demand. An approval belongs next to the proposed change, with the destination and the exact action visible before I confirm.

I’ll use CSS custom properties for type, spacing, color and focus styles so built-in panels and custom widgets can share a theme. I’ll use a readable system font for prose, monospace for code and aligned numbers for usage. I’ll reserve strong color for decisions and status, always paired with a label. Before adding more panels, I’ll check the workspace with a long transcript, a pending approval and a failed run in both light and dark themes, using the keyboard as well as the mouse.

## Why extensions live outside the executable

I want the base application to work offline and a saved widget to update while a session is running. I’ll embed the default UI and keep user-defined plugins, layouts and workflows under `~/.tuktuk/`. The UI and a text editor should modify the same files.

I’ll use declarative panels for common widgets, sandboxed browser frames for custom interfaces and restricted subprocesses speaking JSON-RPC for executable backend extensions. I chose subprocesses over Go’s native plugin mechanism so the server can stop and replace an extension without restarting itself. A separate process still needs OS-enforced limits.

For sharing, I chose a `.tuk` package: a ZIP archive with a versioned manifest and file digests. I can move a workspace to another machine without copying credentials or access grants. The destination verifies the package and decides what to authorize.

## Foundation freeze after milestone 28

I’m freezing the scope of the foundation at [milestone 28](plns/FOUNDATION-26-28.md). I’ll build new capabilities as workflows, inspector packages or external integrations first. A vendor’s API, a team’s review process or a personal UI preference does not belong in the kernel.

I’ll still fix security, correctness, compatibility and measured performance regressions. Before adding a new core capability, I’ll document which existing contract falls short, why the gap affects more than one use case, and the smallest change that closes it. The change must preserve existing grants, replay and client compatibility or include an explicit migration and rollback plan. I’ll require regression tests and compare resource use against the [benchmark](../release/bench/README.md).

### Conversational text

The static text step can’t represent a previous assistant reply without mixing it into the user’s instructions. That affects both interactive chat and workflows that review a conversation. I’ll allow `chat: true` on a model step to interpret its pinned prompt as alternating user and assistant strings, ending with a user. No system roles, new tools or implicit workspace access. Each message passes the same inspection and redaction as a single prompt. The server can pin a two-step chat workflow without writing a prompt into the workflow library. Dispatch still requires the separate, bound model command.

Existing plans and journals retain their meaning. Before rolling back to an older binary, stop the server and preserve the home. Use a verified pre-chat backup in a separate home: older readers reject the new step member. Don’t strip it from a journal or replay the request as plain text.

### Native tools in chat

The text-only chat contract cannot return a result to the model as a tool message. That affects both read-only questions about a staged workspace and private name lookups that need a decision in either client. A workflow that asks the provider to print JSON can run tools for its own task, but it loses the provider's call identity and structured multi-message exchange. An inspector card can display a result; it cannot authorize the next turn or preserve a shared, resumable review. Inferring authority from a sentence or an assistant's `/find` text would cross that boundary.

Reuse the bounded [agent step](plns/MILESTONE-10.md), [workspace grants](plns/MILESTONE-11.md) and model authorization. Pin tools and the budget in the chat preview and map permitted schemas and correlated observations onto each adapter's native messages. Allow one call per attempt and reserve the last for text. The engine owns budgets, grants and replay; neither client nor provider can widen them.

A fixed lookup status is enough to tell an operator where a file is, but it gives the model no evidence for a follow-up question about what the file does. The same gap affects code and configuration reviews in both clients. A staged read still belongs to an exact local workspace grant. For an unstaged file, keep scope approval separate from disclosure. Extend the same pending `find_path` review to let the operator pick one exact file and explicitly share bounded text with the approved destination. Default to an exact preview; allow the account to require private lookup or let selection itself be the share decision. Commit only the approved observation, never a match list or unapproved preview. Recheck deployment, binding and inspection policy before egress. A workflow or inspector alone cannot enforce those checks or guarantee replay of the approved text rather than a new read. Keep explicit `/find` local and model-free. No plugin, shell, new runtime or third-party code is required.

Bundled clients list tools by default on fresh model selection; authorizing model requests and deciding local access remain separate. Existing text chat API requests, private lookup decisions and non-chat plans and journals keep their meaning. Old clients can finish a lookup privately; new clients use the [review contract](plns/API-V1.md#review-and-share-one-file) only when discovery advertises it. For a behavioral rollback, set sharing to `private` or turn tools off, and cancel any pending run you do not intend to finish. For a binary rollback, stop intake and follow the [matched executable, configuration and stopped-home restore procedure](plns/API-V1.md#verify-an-upgrade-and-retain-a-rollback-pair). Preserve the upgraded home separately; do not strip journal fields or replay newer runs as text. An old backup cannot restore newer receipts or transient search results, or recall a shared excerpt from its provider.

### Reviewed changes to staged files

`edit_file` handles one unique match. It cannot fill an empty staged file or change two dependent references together without leaving a partial result between approvals. Both code repairs and configuration updates need those operations. Use the existing workflow proposal for `edit` (one exact span covering all replacements) and `write` (the entire staged file, marked `wholeFile`). Reject oversized evidence rather than shortening the review. Neither tool grants checkout access, creates paths, runs commands or belongs in chat.

Each name requires a new grant and an explicit plan entry. Old proposals and grants keep their meaning. For rollback, disable new plans and restore the [matching pre-upgrade home and executable](plns/API-V1.md#verify-an-upgrade-and-retain-a-rollback-pair). Do not replay new proposals as `edit_file`.

## Where I draw the security boundary

I want as few external dependencies as practical, but I won’t write my own cryptography to reach zero. I’ll use the standard library first and apply the same [dependency review](feature-matrix.md#dependency-approval) to build tools, transitive packages and code copied into the repository.

I’ll enforce permissions in the engine and at the OS boundary. A model barred from `payroll/` must also be barred from summaries derived from it. For selected providers, I’ll require a local check for personally identifiable information (PII) after hooks have finished editing the request and before any data leaves. If a required check cannot run, the request stays local. A clean scan cannot override a folder restriction.

I’ll use the [architecture and build order](architecture.md#build-order) to verify these choices. A small executable makes distribution easier. It does not establish that a deployment is safe for classified data.
