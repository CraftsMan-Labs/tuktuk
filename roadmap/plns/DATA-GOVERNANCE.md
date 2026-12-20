# Data governance

Enable `governance` in the private `models.json` at the root of the TukTuk home to classify model requests and approved HTTP effect bodies before sending them. Without this section, existing accounts and effects keep their current behavior, including any required `pii_patterns` checks.

## Configure rules and destinations

This example redacts a synthetic case identifier from model input, denies text containing the synthetic hold flag, and allows case identifiers only for one effect route:

```json
{
  "accounts": {
    "lab": {
      "mode": "local",
      "url": "http://127.0.0.1:8123/v1",
      "models": ["demo"]
    }
  },
  "governance": {
    "rules": {
      "case-id": "\\bCASE-[0-9]{4}\\b",
      "hold": "DO_NOT_SEND"
    },
    "models": {
      "lab": {
        "url": "http://127.0.0.1:8123/v1",
        "models": {
          "demo": {"case-id": "redact", "hold": "deny"}
        }
      }
    },
    "effects": {
      "record-case": {
        "http://127.0.0.1:8124/record": {"case-id": "allow", "hold": "deny"}
      }
    }
  }
}
```

- Store `models.json` as an owner-only regular file (`0600` or `0400`). Define 1–32 rules. Names use up to 64 ASCII letters, digits, underscores or hyphens. Patterns use Go regular-expression syntax, are limited to 512 bytes and 512 compiled instructions, and must consume at least one character. Counted repetitions are also bounded before expansion.
- For model requests, specify `allow`, `deny`, or `redact` for every rule at the exact granted account, canonical base URL and model. Omit the trailing slash in the policy base URL; use `https://api.openai.com/v1` for the built-in cloud accounts. An incomplete policy or a changed endpoint blocks the request even if the prompt matches no rules. Refresh the account preview and authorize again after changing its policy.
- Effect policies supplement the existing grant in `effects.json`. Use the exact action and receiver URL from that grant. A matching class must be explicitly `allow`ed for that destination; absent actions default to deny. Unclassified valid JSON still follows the existing effect grant and review rules. `redact` is not valid for effects. A permitted effect keeps the exact approved bytes; changing a body requires a new approval.

## Verify before sending real data

Test with synthetic text and inspect the receiving system. A model prompt containing `CASE-0123` arrives with `[REDACTED]` instead. Add `DO_NOT_SEND` and check that no prompt arrives, even if it overlaps a redaction. Agent turns also inspect decoded goals, tool inputs and results, prior drafts, review feedback, and edit fields. Redacting an agent field replaces the entire field. A rule that would redact instructions, tool names, or protocol markup blocks the turn instead.

For [explicit file sharing](API-V1.md#review-and-share-one-file), check the raw approved excerpt, retained tool history and assembled provider request. Block dispatch if policy would require rewriting the approved snapshot rather than sending the reviewed bytes. Inspection protects egress; it does not scrub approved text already committed to the plaintext journal.

Check that `record-case` can receive a body containing `CASE-0123` unchanged. The same body sent under another action or to another URL is blocked. Test escaped JSON keys and values as well as ordinary text. Existing `pii_patterns` always deny a match in the original input, regardless of the named policy. The final model prompt is checked again after redaction; a new disallowed match blocks it. Changing a policy or grant while a model account is being resolved prevents dispatch under the old approval. Effect dispatch and recovery use the current policy.

Policy errors do not contain matched input or pattern text. Keep access controls and approval requirements in place; pattern rules do not prove that unclassified text is safe or cover arbitrary encodings of a value.

For [run token limits](RUN-LIMITS.md), the Responses adapter requests the configured per-turn ceiling (1–4096). ChatGPT sign-in does not support this field and is rejected before contacting the provider for a capped turn. If a provider reports more output tokens than requested, TukTuk rejects the response as unconfirmed; it does not require optional usage metadata. The request limit is not proof of provider billing.
