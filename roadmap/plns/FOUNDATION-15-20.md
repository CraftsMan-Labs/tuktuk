# Foundation plan: milestones 15–20

Finish the Linux, single-operator foundation before adding integrations. Keep one Go executable, the embedded TypeScript client and the existing JSONL journals. Follow the [architecture](../architecture.md), [recovery rules](../durable-execution.md) and [dependency policy](../feature-matrix.md#dependency-approval). Do not add a plugin runtime, vendor connectors, a new identity service or third-party packages.

## Execution order

First define who can act (15) and how much work the server can admit (16). Separate durable scheduling from domain decisions (17) and put existing adapters behind explicit contracts (18). The journal reader and client can change independently (19), provided that validation still precedes dispatch. Integrate the engine changes under one owner. Qualify the combined build (20), not six separate branches.

### 15. Authorization and capabilities — high

- Use a typed request and decision for the actor, operation and resource. Distinguish an authenticated operator, a source with a specific route and a task acting under an existing grant. No request, child or registration can widen authority.
- Keep deployment ceilings and exact destination, tool and file grants. Represent approval and inspection as requirements, not alternatives to authorization. Check current rights at dispatch, including continuations and recovery. A revoked grant or missing required control must prevent I/O.
- Validate historical decisions against the recorded protocol, never today's mutable permissions. Prove denial for unknown requests, scope escalation and revoked access after consent. Preserve command idempotency and exclude sensitive inputs from errors.

### 16. Lifecycle and budgets — high

- Give the service ownership of active work. Bound concurrent execution across runs and aggregate paid attempts within a run. Count durable intents across retries, children and restart. A wait for human input must not occupy a worker. Preserve access to stop and reconciliation under load.
- Stop admitting work on shutdown. Interrupt cancellable I/O, preserve uncertainty after dispatch and drain workers before releasing the home lock. A browser disconnect is not a stop command.
- Exercise saturation, release of capacity, exhaustion across replay, shutdown during I/O and cancellation during a join. Keep deployment timeouts consistent with shutdown behavior.

### 17. Kernel separation — high

- Move deterministic task ownership, join and cleanup decisions out of adapter code. Keep the kernel independent of the filesystem, clock, HTTP, credentials, tools and providers. Feed it committed facts; the engine alone appends and publishes transitions.
- Separate routing of live work from validation of recorded transitions. Preserve the transition wire format, winner order, fail-fast barrier and child-first cancellation. Run the legacy and protocol-pinned replay corpus unchanged.

### 18. Model, tool and extension contracts — high

- Describe built-ins with explicit versioned inputs, outputs and execution requirements. Keep Responses formatting at the adapter boundary. Allow a non-chat contract without changing the scheduler. Resolve tools and inspector contributions through their declared contracts.
- Reject unsupported kinds, versions, mismatched data and unregistered names before execution. Registration grants no authority. Exercise the current adapters and a non-chat contract with synthetic data; do not install another provider or permit executable plugins.

### 19. Storage, memory and client efficiency — medium

- Validate journals incrementally across runs and avoid retaining all historical payloads. Preserve sequence, hash-chain validation, command deduplication, private files and recovery of torn tails. Never repair corrupt complete records or dispatch before every journal passes.
- Bound event catch-up and browser timeline work. Use cursors for updates rather than repeatedly transferring complete histories. Keep existing callers compatible, preserve drafts and avoid gaps or duplicates on reconnect.
- Check large histories, concurrent snapshots, invalid cursors, terminal runs and slow readers. Measure a small representative case and exercise the real embedded browser.

### 20. Qualification and hardening — high

- Make the local release gate reject unapproved build inputs and unintended dependencies. Align the documented target, offline builder and service limits. Check release tampering, restricted profiles and recovery failures with synthetic inputs.
- Review each change against the earlier milestones. Run `make check` on the integrated tree: fresh browser assets, Go and race tests, module inventory and static linking. Record what local checks establish separately from what a deployment site must prove.

## Release boundary

Do not rewrite historical fixtures to accommodate new behavior. A failed validation, ambiguous write or missing mandatory control blocks further unsafe work. Keep the old binary and an independently verified backup of its data together; do not assume an older binary can read new records. Site approval still requires trusted inputs, offline rebuilds, service and network isolation tests, retention controls and review by the responsible security authority. Local tests do not authorize classified use.
