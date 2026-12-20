# Milestone 14 — Replay compatibility and verification

1. Capture synthetic agent journals from revision `0f8d59a` before changing the protocol. Exercise restart at review, revision, inference and completion boundaries. Keep the original legacy workflow fixtures.
2. Pin the agent prompt protocol at run creation, independently of the version 1 plan and transition schemas. Treat an absent pin as version 1. Reject unknown versions before scheduling. Use the pinned formatter for validation, replay and continuation. Preserve exact prompt bytes and current authorization checks.
3. Provide one `make check` entry point for the browser compiler, embedded assets, Go tests, race checks, static binary and dependency inventory. Do not fetch dependencies or replace the operator’s executable.
4. Verify the gate on a clean source tree with the pinned compiler available. A change to the default prompt must not change an earlier run. Never regenerate historical fixtures to make a failing replay pass.
