# Execution summary contract

`POST {AGENTFLOW_URL}/api/insights/v1/ingest` with Bearer Authorization from the data-source token in the environment. Send via the bundled script; do not expand the token by hand.

## File shape

Format example only—not real usage. Execution ID, timestamps, and meters must come from the host:

```json
{
  "id": "build-123:completed",
  "type": "workflow_execution",
  "externalExecutionId": "build-123",
  "workflow": {"id": "code-review", "name": "Code review"},
  "externalUserId": "zhangsan",
  "url": "https://ci.example.com/build/123",
  "startedAt": "2026-10-09T02:00:00Z",
  "finishedAt": "2026-10-09T02:03:00Z",
  "executionDurationMs": 150000,
  "status": "succeeded",
  "usage": [{
    "provider": "example-provider",
    "model": "example-model",
    "inputTokens": 12000,
    "outputTokens": 3000,
    "cacheReadTokens": 2000,
    "cacheWriteTokens": 0,
    "reasoningTokens": 1000,
    "costUsd": null,
    "costStatus": "unknown"
  }]
}
```

- `id/externalExecutionId/workflow.id/workflow.name`: required, each at most 256 UTF-8 bytes; a rerun uses a new execution ID, while report retries reuse the original ID.
- `type` is always `workflow_execution`. `status` only allows `succeeded/failed/cancelled`.
- Timestamps are timezone-aware RFC3339; start no earlier than year 2000; finish no earlier than start and no more than 5 minutes ahead of now. Stats use finish time; receive time is set by the server.
- `externalUserId` optional (max 128 bytes); must already map to a project member in the data source; omit when there is no owner.
- `url` optional (max 2048 bytes); HTTP(S) link to the original system execution without username/password.
- `executionDurationMs` optional non-negative integer, max 315360000000; sum of active node time—omit when unknown, do not substitute wall-clock duration.
- `usage` must have 1–64 entries, one per provider/model. Provider and real model name are required, each ≤ 128 bytes. Roll up repeated calls for the same model first; do not sum vendor cumulative snapshots.
- Input/output tokens must be real meters, non-negative integers ≤ 10^12 each. Input **includes** cache read/write; output **includes** reasoning; the server totals input+output. If a vendor's input excludes cache, add cache back first; if it already includes cache, do not add again. Cache read+write must not exceed input; reasoning must not exceed output.
- Cache/reasoning breakdowns may be omitted (meaning not provided) without affecting real input/output totals. Money is USD; `reported/estimated` need a real or traceable non-negative amount up to 10^9; `unknown` uses `costUsd: null`. Do not assume missing cost is zero.
- Do not send `projectId/sourceId/responsibleUserId/totalTokens`; ownership and totals are server-side. Do not send prompts, source code, or full logs.

File max 1 MiB. The server scopes record ID and execution ID per source; accepted records are immutable: 201 accepted and 200 duplicate both succeed; 409 means an existing fact conflict—fix needs human review; this version has no overwrite API. HTTP 4xx are not auto-retried (except 429).
