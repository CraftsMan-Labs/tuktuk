# TukTuk feature matrix

**Default: add no third-party dependencies.** Pi, DeepSeek Harness (DSH), Oh My Pi (OMP) and SimpleCode are design references. Borrowing an idea does not approve its implementation or its dependency tree.

The [Linux foundation](../README.md) ships as one Go executable with no third-party Go modules. The [build manifest](../package.json) pins TypeScript 7.0.2 for the embedded browser UI. Review the full [lockfile](../package-lock.json), including platform-specific compiler binaries, before approving a restricted build. A version pin identifies a release; it does not establish trust.

## Capabilities

“Current” describes the foundation. “Partial” means only the named subset works. “Planned” describes the agreed direction for the [workflow engine](architecture.md#workflow-execution). “Proposed” describes a design to evaluate. “Required” blocks classified deployment until verified.

| Capability | Reference | Status | Acceptance criterion |
| --- | --- | --- | --- |
| Minimal agent loop | Pi | [Bounded tools](../README.md#run-a-bounded-agent) | Run a prompt, execute a tool and return its result without loading optional integrations. |
| Native chat tools | Pi, OMP, DSH | [Bounded chat tools](../README.md#use-tools-in-chat) | Confirm the client default, text-only API and opt-out, correlated tool results, one call per attempt, text-only last attempt and no dispatch from printed commands. |
| Private name lookup and selected file sharing | TukTuk | [Direct and model-proposed search](../README.md#find-a-file-or-folder) | Open the same pending review in either client. Require explicit scope and bearer authentication. No match list leaves the review. For eligible files, check mode-specific consent and replay only the recorded status or approved excerpt, never the live file. |
| Agent review and resume | TukTuk | [Task-local feedback](../README.md#return-an-agent-draft-for-revision) | Return a draft or workspace proposal, restart, then authorize the remaining turns without changing the model or repeating an action. |
| Cache reporting | TukTuk | Planned | Show reported cache reads in the terminal and emit per-message token counts without including prompt text. |
| Lean Go runtime | TukTuk | [Linux x86-64 build gate](../release/README.md) | Ship the base server, CLI and web assets in one executable. Run a model-free workflow without Node.js or external plugins. |
| Model-free workflows | SimpleCode | Partial: JSON branches, approvals, signals, deadlines and nested parallel joins | Run equivalent declarative and TypeScript-built plans with branching, parallel joins, bounded loops and nested steps without an LLM. |
| Run recovery | TukTuk | Current for local journals and [loopback effects](../README.md#send-a-local-effect) | Kill the worker after acceptance but before acknowledgement. Recover without duplicating the write. Preserve uncertain outcomes for operator review even during cancellation. |
| API and event triggers | TukTuk | Partial: [signed loopback events and callbacks](../README.md#receive-signed-events) | Route synthetic Salesforce and GitHub events through separate grants. Deduplicate retries and reject unauthorized triggers. Native vendor integrations remain planned. |
| Hooks and human review | TukTuk | Partial: [ordered effect gates, review and edits](../README.md#require-review-before-sending) | Recheck edits and reject stale approvals or attempts to override a denial. General plugin observation, action replacement and follow-on runs still need separate permissions. |
| Model contracts | TukTuk | Partial: typed text adapter and a test-only record-to-score adapter | Use a decision score and a language model in different steps. Register a non-chat adapter without changing the scheduler. |
| Agent coordination | SimpleCode | Planned | Run agents concurrently in isolated workspaces. Deliver permitted messages and block restricted artifact transfers. |
| Runtime interoperability | SimpleCode | Planned | Let SimpleCode start and resume a TukTuk session with feedback. Run TukTuk independently and reject external runtimes that cannot enforce policy. |
| Pluggable memory | TukTuk | Planned | Request context by session, agent, workspace or organization. Replace a memory provider without widening access. |
| Replaceable providers | DSH | [Chat Completions, Responses and Anthropic Messages](../README.md#add-a-custom-account) via browser or CLI | Switch between approved model providers without editing the loop. Reject unapproved endpoints rather than falling back to a public service. |
| [Model access modes](architecture.md#milestone-8-model-access) | TukTuk | [Bounded model steps](plns/MILESTONE-8.md) · live cloud acceptance separate | Exercise ChatGPT plan usage, API-key billing and local inference independently. Verify that exhausted plan usage never triggers a paid API call, switching accounts refreshes the catalog and local-only operation makes no cloud requests. |
| Live extension reload | DSH | [Inspector cards and pinned text transforms](plns/EXTENSION-ISOLATION.md) | Refresh a saved widget without losing a draft. Retain the last valid v1 text edit only under valid authority. Withdraw modified v2 transforms until reauthorized. |
| Custom web workspace | TukTuk | Partial: theme and inspector visibility | Save a sidebar widget and layout, restart and restore both. Deny an unauthorized action even when the widget displays its control. |
| Portable extensions | TukTuk | Partial: one card per archive | Export a profile and restore it on a clean installation without secrets or grants. Reject tampering and require local approval before activation. |
| Extension policy | TukTuk | Restricted profiles disable all cards | Block unapproved code, live reload and unauthorized exports in the classified profile. Apply permission revocation to pinned versions. |
| Context accounting | DSH | Planned | Explain which prompt section, tool schema or message changed the request prefix. Keep sensitive content out of diagnostic logs. |
| Coding tools | OMP, Pi | [Staged workspace](../README.md#review-a-coding-agent) | List granted paths, glob, search by literal or regex, read text and run Go syntax diagnostics. Only workflow agents can propose staged edits or checks. |
| Code intelligence | OMP | Proposed | Enable an approved local language server per workspace. Keep basic editing usable without it. |
| Deployment profiles | TukTuk | [Server ceilings](../README.md#restricted-deployment) | Allow a configured API in a connected profile, restrict traffic to internal endpoints in a restricted profile and reject all external connections when air-gapped. |
| Model-specific folder rules | TukTuk | Partial: local model grants for exact staged files | Permit one model to read a protected file. Deny a second model direct, aliased and indirect access, including through summaries and retained history. General provenance tracking remains required. |
| Pre-provider inspection | TukTuk | [Text classification, redaction and destination rules](plns/DATA-GOVERNANCE.md) | Deny classified data or redact matched text before inference. Verify an approved effect cannot be rewritten in transit. Attachments are not supported. |
| Audit integrity | TukTuk | [HTTP actions and external checkpoints](../README.md#audit-and-disposal) | Detect altered or missing action records. Trace a denial to its policy version without exposing the blocked content. |
| Offline operation | TukTuk | Target verification required | Install and run from approved local artifacts with public network access blocked. Disable automatic downloads, updates and external telemetry. |
| Tool and extension isolation | TukTuk | [Linux server units](../deploy/linux/README.md); receivers separate | Deny unapproved executable code, including workspace plugins. Enforce filesystem, process and network limits outside the model, including for child processes. |
| Sensitive data handling | TukTuk | Private storage and [offline archival](plns/STORAGE-LIFECYCLE.md) | Verify backups, preserve replay evidence during compaction and enforce site-specific disposal rules for all copies. |
| Release integrity | TukTuk | [Offline executable verification](../release/README.md) | Rebuild offline from approved inputs, compare artifact digests and reject unsigned, altered or unapproved release bundles. |

## Build or adopt

1. **Use the approved runtime and standard library first.** Remove the feature if its value does not justify the additional code or permissions.
2. **Build in-house when we can own the result.** Implement the smallest useful interface. Build a complete library if necessary and if a named maintainer can cover testing, independent review, fixes and long-term compatibility. Prefer approved, independently evaluated implementations for cryptography and other security-critical primitives. If none qualifies, block the feature.
3. **Treat external code as an exception.** Apply the same review to runtime and build dependencies, transitive packages, native binaries, plugins and vendored source. Copying code into the repository does not make it first-party.

## Dependency approval

Before adding or upgrading an external component, record the following with the change:

- **Need and ownership:** the capability, alternatives considered, reason for the exception, responsible maintainer and independent approver.
- **Trust evidence:** upstream source, publisher identity, exact version, artifact digest, verified provenance, maintenance history and known vulnerability review. Inspect the shipped code, install scripts, native payloads and changes to the dependency tree.
- **Exposure:** build-time and runtime permissions, data access, network requirements and how to disable or replace the component.
- **Release evidence:** include the component in the software bill of materials (SBOM). Store approved artifacts in a controlled repository. Reject unreviewed changes to the dependency graph and disable install scripts unless separately approved.

If evidence is missing, keep the component out of the restricted build. Reopen review when ownership, provenance or exposure changes, or when a vulnerability affects the approved version.

## Classified deployment

This roadmap does not authorize TukTuk to handle classified data. Use synthetic data until the responsible security authority approves the specific build, model, configuration and operating environment. Keep the verification results and dependency approvals with that release.
