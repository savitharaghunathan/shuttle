# Bounded review and repair design

## Goal

Let an SDLC run use a structured review to request a small number of implementation repairs, while keeping test evidence tied to the exact candidate and preserving the existing human delivery gate.

## Configuration

`review_repair.enabled` opts into repair. `review_repair.max_repairs` is a per-run limit from zero through two; an enabled policy with no explicit limit defaults to two. This is separate from `budgets.max_repairs`, which counts child retry runs.

## Review input and result

The read-only review stage receives the task spec, implementation summary, test output, pinned base-to-candidate diff, persisted check results, candidate SHA, and earlier review cycles. Diff input is capped at 128 KiB and marked when truncated. Missing candidate or diff evidence prevents an automated pass.

Review output is versioned JSON with a strict verdict (`pass`, `request_changes`, or `needs_human`), summary, findings, evidence, and optional human request. Malformed or ambiguous output blocks at review for human approval. Readable Markdown is retained alongside the raw structured result.

## State transitions

With repair enabled, a failed test stage may proceed to review. A `request_changes` result archives the current implement, test, and review artifacts, invalidates checked and approved SHAs, and resets those stages for another normal implementation/test/review cycle. Identical findings or an exhausted repair limit block at review for human approval. A passing review is accepted only when the current candidate is independently verified and `CheckedSHA` matches `CandidateSHA`. The existing `approve_ship` gate remains independent.

Each review cycle is persisted with its base and candidate SHAs, raw and parsed result, finding fingerprint, and timestamp. Worker attempt logs and archived artifacts retain execution evidence.

## Failure handling

Invalid structured output, unavailable candidate evidence, repeated findings, or repair exhaustion cannot pass automatically. They leave an actionable review-stage explanation and require human approval. Changed candidates must pass tests again before a review pass can unblock delivery.
