# Foundation plan: milestones 21–25

Extend the [existing foundation](FOUNDATION-15-20.md) without a new dependency, provider, identity service or vendor integration. Keep existing workflows, signed deliveries, inspector packages and journals readable. Use synthetic data for acceptance.

## 21. Data governance

Classify outbound text with bounded, named rules. Select policy by the actual granted destination. Apply denials to original content before redaction and check the final outbound representation. Keep policy failures private. Never turn an approved effect into a different write by silently changing its bytes. Verify provider requests, tool history, overlapping matches, malformed rules and changes after authorization.

## 22. Resource management

Enforce configured service memory and journal admission limits across concurrent runs. Give workflows explicit execution time and model token budgets. Bound output before dispatch and charge a committed attempt even if the answer is lost. Never mistake a provider token setting for a precise billing meter. Test exact limits, cancellation, pending external writes, recovery, duplicate commands and exhaustion under contention.

## 23. Storage lifecycle

Make maintenance an explicit, offline operator action under the home lock. Apply a retention threshold only to terminal work. Compact losslessly, keep the complete replay chain and command identity, and verify an archive against a separately held digest before restoring it. Never overwrite unrelated data. Test old journals, corruption, partial publication, restart and deduplication. Keep credentials out of run exports.

## 24. Extension isolation

Keep installed cards data-only. Establish a separately authorized, bounded execution boundary for future extensions. No arbitrary native code in the server, implicit access to run data, filesystem, network, environment or authority through imports. Unknown versions and capabilities fail closed. Test limits, revocation, incompatible packages and isolation using synthetic inputs.

## 25. Contract stability

Expose an explicit v1 HTTP contract alongside existing clients. Keep authorization, audit and origin checks identical. Reject unsupported versions before mutation. Specify additive changes, how an operator verifies existing data before upgrading, and how to roll back with matching backups. Exercise pinned historical data and package versions without rewriting fixtures.

## Integration gate

Review the implementation of each boundary, then run `make check` on the combined tree and exercise maintenance on a disposable installation. Local checks are not proof of host isolation, backup custody, model billing, regulatory retention or suitability for classified data.
