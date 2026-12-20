# Foundation 26–28: measure, operate and qualify

## 26. Measure the running system

Use a [disposable loopback workload](../../release/bench/README.md) to measure a specific executable, not a mock engine. Record its size, time to authenticated readiness, resident memory, request latency, concurrent throughput and restart with populated journals. Check the recovered data. Include the terminal's first usable screen and idle footprint in local qualification. Keep results tied to the hardware and sample size; local timings are not production guarantees.

## 27. Terminal operator console

OMP's `packages/tui/src/surface.ts` separates the document, pinned controls and temporary layers. Its `term/backend.ts` keeps a viewport over a transcript. Keep those interaction patterns: keyboard focus, a visible command dock, search, review sheets and changed-row output. Do not bring over JSX, the Tern protocol, native add-ons, markup rendering or a second extension host. Use an alternate screen rather than intentionally copying run data into scrollback.

The [console](../../README.md#terminal-console) uses the same v1 API and authority as other local clients. Verify real terminal input, resize, control-character isolation, review and cancellation, concurrent changes, paged history, and terminal restoration. Server work must survive closing the console.

## 28. Deployment evidence

Bind the [local evidence](../../release/evidence/README.md) to a specific artifact and deployment units. Exercise negative cases. Keep the target-host probe, approved release signature, operational procedures and the responsible authority's decision separate. A developer build, benchmark, hash or passing test cannot authorize classified processing.
