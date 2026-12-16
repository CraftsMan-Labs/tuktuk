# Milestone 9 — Restricted deployment

Treat the host administrator, approved build inputs and the private server account as trusted. Plans, model text, connector inputs and extensions cannot grant authority. Linux enforces the outer boundary. A profile alone is not a sandbox.

## Execution order

1. Policy: read `TUKTUK_PROFILE` at the process boundary. Empty preserves existing installations; explicit `connected`, `restricted` and `air-gapped` are ceilings over existing grants. Unknown values fail closed. Restricted allows approved loopback services only. Air-gapped forbids outbound service calls. Both disable extensions and connector ingress.
2. Isolation: ship a hardened Linux service for the actual server. No arbitrary worker execution exists: current tools are external HTTP receivers. Constrain the service and descendants; require independent isolation for any allowed receiver. Test limits on Linux, including negative probes.
3. Data: inspect final model input before dispatch. Never forward workflow history, files, summaries or tool output automatically. Test synthetic sensitive inputs with a counting receiver. Keep attachment and workspace access closed until a separate capability can enforce provenance.
4. Governance: record authenticated changes and denials without content. Check a durable audit chain against an independent checkpoint. Define private data lifetime and a safe offline disposal procedure. Test truncation, mutation and missing records.
5. Release: build from approved offline inputs twice, compare digests and authenticate bundles with a separately trusted signing key. Reject altered, unsigned and unapproved artifacts before installation.

## Acceptance

Review each slice against the [required capabilities](../feature-matrix.md#capabilities). Exercise profile changes on restart, malformed configuration, forbidden discovery, denied dispatch, extension revocation and offline operation. Run focused race tests, build the embedded UI and inventory Go modules. Record any unverified host controls separately. Do not authorize classified use without target-site evidence.
