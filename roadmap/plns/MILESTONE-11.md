# Milestone 11 — Coding harness

Let a local agent find a bug in a staged workspace, propose one precise change, check it and report the result. The operator decides which files the model can see and approves each write or process separately. Keep existing plans and journals readable.

## Execution order

1. **Workspace.** Under `TUKTUK_HOME/workspaces/<id>`, open only listed regular text files. Reject aliases, links, special files and unsafe paths. Bound reads, literal search, Go syntax diagnostics and output. Prepare an exact, unique replacement against a file digest. On approval, recheck the digest and atomically replace the file. Serialize competing edits. Never edit the operator’s checkout by default.
2. **Permissions and protocol.** Add explicit workspace tools to the agent protocol. Bind each grant to one local account and model, its workspace, paths, tools and optional check. Intersect the grant with the plan and deployment profile. Recheck it before access and before sending retained observations. Inspect original text as well as the assembled request. Reject unknown tools and malformed inputs.
3. **Execution.** In the connected profile only, allow an administrator-pinned, trusted executable with fixed arguments to check a reviewed file on stdin. Verify the executable digest. No model-supplied command, shell expansion, inherited environment, workspace working directory or captured process output. Bound runtime and terminate the process group. A trusted checker still needs host isolation. Never run repository code automatically.
4. **Durability.** Journal observations as bounded snapshots. Replay must not consult a changing filesystem. Pause on an edit or check proposal. Bind each decision to its task, sequence and command ID. Persist approval before dispatch and the outcome before another model turn. Stop on denial, stale content or lost authority. Treat a crash after approval as uncertain and never repeat the operation automatically.
5. **Operator.** Show the exact grant and budget in both clients. Review the proposed replacement or check, file digest and destination separately. Make rejection explicit. Render untrusted text literally. Keep code and tool data out of routine audit logs.
6. **Join.** Review each worker’s implementation and return defects for correction. Exercise a synthetic local provider through CLI and browser, including rejection, approval, restart, stale decisions and blocked disclosure. Run focused race tests, frontend checks and a static build. Check the module inventory. No paid inference or new third-party dependencies.

## Acceptance boundary

Use private staged files and synthetic inputs. The workspace is single-writer, not a sandbox for hostile local users or a live checkout. No unrestricted shell, language server, cloud workspace access or automatic publication. Site approval and isolation of the provider and any optional checker remain separate deployment requirements.

## Read-only chat follow-on

`find` matches a relative glob against explicitly granted staged paths rather than walking a checkout. `search` still matches literal contents. Workflow agents may list the staged `find` tool; chat can offer it and other staged reads only for the exact local account/model grant shown in the preview. An ancestor directory match grants no additional paths. These observations are replayed from bounded recorded results and may go back to the bound model, subject to inspection.

Chat must not expose `edit_file` or `run_check`. Its separate `find_path` tool pauses for an operator-approved name lookup. Sharing one matching file requires its own explicit decision and does not widen staged access or let the model choose a host path. See the [API decision contract](API-V1.md#decide-a-chat-lookup).
