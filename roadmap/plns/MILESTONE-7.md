# Milestone 7: authenticated event sources and callbacks

Route synthetic Salesforce cases, GitHub issues and other API events through the same durable engine. A trusted local bridge sends signed requests to the existing loopback server. This is a TukTuk protocol, not a public listener, vendor OAuth client or native vendor signature verifier. Keep the Go standard library, v1 workflows and the milestone 6 review gates. Do not send workflow input to a receiver implicitly.

## 1. Operator grants and events

Private, optional `connectors.json` in the TukTuk home maps source IDs to strict grants. Example:

```json
{"crm":{"secret":"<64 lowercase hex digits>","adapter":"salesforce","event":"case_updated","planId":"cases","callback":{"event":"case_ack","signal":"confirmed","key":"order"}}}
```

Each source has a unique 32-byte HMAC secret. Missing file grants nothing. Refuse unsafe files (same Linux no-follow, ownership, mode, hard-link and 64 KiB rules as effects.json). Reject unknown, duplicate or null fields, invalid IDs and ambiguous routes. All IDs follow plan.ValidID. One start event per source, optionally one distinct callback event restricted to a fixed root signal and key. Reload on every ingress, validate at startup. Never expose keys in metadata, responses, journals, diagnostics or exports.

`internal/connector` defines `type Registry map[string]Grant`, `Load(*os.Root) (Registry,error)`, `Grant` with exported `Route` (embedded) and private key, `Route{Source,Adapter,Event,PlanID string; Callback *Callback}` and `Callback{Event,Signal,Key string}`. JSON lower camel case, planId. `Route.Valid() bool` checks shape. `Event{Version int; Event,DeliveryID,ParentID string; Payload jsontext.Value}` JSON `version,event,deliveryId,parentId?,payload`. `Route.Validate(Event) error` checks schema and scope, returning `connector.ErrDenied` for unauthorized event types or routes, `connector.ErrInvalid` for malformed data. `Decode([]byte) (Event,error)` strictly decodes the envelope. Payload is a JSON object up to 64 KiB, retained as exact tokens. Never treat payload fields as routing instructions.

Start version 1: no parentId. `salesforce` requires nonempty string `caseId` and `priority`, `github` requires nonempty string `repository`, positive integer `issueNumber` and nonempty string `action`, `generic` accepts an object. Additional fields are data. Callback version 1: matching callback event, parentId is the original start delivery ID, payload an object. Never accept a run ID, step, actor, credential, plan or arbitrary wait key in the envelope.

## 2. Signed transport

`POST /hooks/{source}` only. Require canonical path, exact loopback Host, no query, cookies, browser Origin, Authorization or alternate content encoding. Use `application/json`. Reject duplicate auth headers. `X-TukTuk-Timestamp` is canonical Unix seconds, ±300 seconds inclusive. `X-TukTuk-Signature` is `sha256=` plus lowercase hex HMAC-SHA256 over `v1\n<source>\n<timestamp>\n` followed by the exact body, using decoded key bytes. Compare in constant time before decoding. Cap the envelope at 64 KiB + 2048 bytes. `Grant.Sign(timestamp string, body []byte) string`, `Grant.Verify(timestamp, signature string, body []byte, now time.Time) bool`. The route must never relax existing `/api` authentication. Unknown source or bad signature → 401, scope denied → 403, malformed → 400, oversized → 413, conflict → 409. No echoing payloads or receiver errors.

Operator CLI `tuktuk deliver <source> <event.json>` reads the private grant locally, signs the exact bounded file bytes, and POSTs to the server without operator credentials, redirects or proxies. Keep delivery IDs stable when retrying. No tool is required at runtime beyond TukTuk. External bridges only need their own source key.

## 3. Durable intake

`Engine.Deliver(route connector.Route, event connector.Event) (Delivery,error)` returns only `Delivery{RunID string, Result string}` JSON `runId,result`, result `started`, `delivered` or `duplicate` (HTTP 200). Validate route and event before mutation. An authenticated source has no generic operator permissions. Use actor `connector:<source>` and command ID equal to deliveryId. Store safe `connector` route metadata in run.created and public summary; preserve old journals. Pin source, adapter, event, plan and optional callback before scheduling. Only route matching current grant may deliver a callback to its own original run. Check that the configured callback targets a declared root signal before starting. Allow early callbacks during review, duplicate receipt after completion and replay with redacted value. A callback cannot authorize review.

Use durable start identity (source, deliveryId); callback identity (source, parentId, deliveryId), independent from operator commands. Same content under a retry returns duplicate even after restart, with no extra start or delivery. Changed payload/route conflicts; ignore whitespace and object order without rounding numbers. Rebuild from journals. Serialize claims with existing locks; no registry lock across drain or network. Reject forged connector metadata and receipt actor/target mismatch on replay. Keep workflow-visible start input equal to payload. CLI and webhook acknowledgements must not leak private run state.

## 4. Operator proof

Show source, adapter, event and delivery ID on the operator console and distinguish authenticated callbacks from operator signals. Never display raw callback bodies. Test strict config, freshness, signature tampering, source isolation, secret rotation/revocation, wrong grant, unauthorized operator access, exact payload limits, concurrent duplicates, restart, policy review and callbacks before sleep. Exercise CLI and desktop/mobile browser, Go suite and race checks, TypeScript and single binary build and module inventory. Use only synthetic data. No exposure outside loopback or classified deployment authorization.
