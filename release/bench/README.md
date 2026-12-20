# TukTuk benchmarks

## Rendering

From the TukTuk module root:

```sh
make perf                      # Both; same as ./release/bench/render.sh all
./release/bench/render.sh tui  # Terminal only
./release/bench/render.sh web  # Browser only
```

The terminal benchmark needs only Go 1.27. The browser benchmark first runs `make web` offline: it needs Linux x86-64, Make, Go 1.27, and the project's pinned TypeScript compiler already installed in `node_modules`. It also needs Node.js 22.19+ and a sandboxed, headless Chrome or Chromium. The default executable is `chromium` on `PATH`; set `CHROME_BIN=/path/to/chrome` to use another. Neither benchmark needs a running TukTuk server, model, or credentials.

- **Terminal:** 90-turn history; typing, scrolling, idle redraw, history reflow, and streamed Markdown. Go reports `ns/op`, `B/op`, and `allocs/op`. A streaming operation renders one entire synthetic response in chunks. Output goes to a discard writer; this does not measure terminal paint.
- **Browser:** p50 and p95 in `ms/response` for settled and streamed Markdown rendering, including forced layout. Streaming includes all chunk appends and final settlement. Workload size and final DOM element count provide context; the element count is not a heap measurement. Timings exclude browser startup, paint, and network latency.

Use the same machine and tool versions when comparing runs. These short synthetic measurements are for comparison, not timing gates.

## Benchmark a TukTuk executable

Run this command from the TukTuk module root on Linux x86-64 with Go 1.27 and `/proc` available. Supply an existing, trusted TukTuk executable that supports the v1 API. The command does not build it.

```sh
GOTOOLCHAIN=local GOPROXY=off GOWORK=off \
  go run ./release/bench /absolute/path/to/tuktuk > bench.json
```

The benchmark launches `tuktuk serve` twice in a new mode-`0700` directory under `/tmp`. Both `HOME` and `TUKTUK_HOME` point to that directory. The child does not inherit your environment; it uses the air-gapped deployment profile. The client connects only to a literal `127.0.0.1` address, without proxies or redirects. The workflow has no external effects. This is not a sandbox for an untrusted executable.

The command writes one JSON report on success. On failure it reports the error on stderr and exits nonzero. It stops each server and removes the temporary home, including on handled interrupts. The benchmark has a 30-second deadline, with limits of five seconds for readiness and two seconds for each HTTP request. Shutdown sends `SIGTERM`, allows two seconds for a graceful exit, then kills an unresponsive child and waits up to two seconds to reap it.

### What the report measures

| JSON field | Measurement |
| --- | --- |
| `executable_bytes` | File length of the supplied binary. |
| `cold_start_ms` | Time from launching a new process on an empty home to a successful authenticated `GET /api/v1/plans`. The client polls for discovery files every 2 ms. The benchmark does not flush OS caches. |
| `idle_rss_bytes` | Resident set size (`VmRSS` from `/proc/<pid>/status`) immediately after empty readiness, before loading the workload. |
| `serial` | Nearest-rank p50 and p95 for 24 sequential `POST /api/v1/runs` requests, from sending each start through decoding its complete reply. |
| `concurrent` | Runs per second and elapsed wall time for 64 starts on eight workers, after the serial phase. |
| `restart` | Time to authenticated readiness on the populated home, after graceful shutdown. Verification runs outside that timer: it compares every recovered state, event sequence and hash with the start replies and reports both sets of counts. |
| `data` | Total regular-file bytes in the stopped home after the second shutdown, with run journal and audit bytes broken out. This counts file lengths, not filesystem blocks. |

Every start uses the same branch-and-end workflow with alternating synthetic boolean inputs and a distinct command ID. The benchmark checks that each run reaches the expected end step. It does not run models, tools or connectors.

For comparisons, keep the report with the binary digest, host and filesystem details. Check whether `/tmp` is memory-backed before interpreting the storage-related timings. This workload measures local behavior, not production capacity or deployment approval.
