---
name: report-workflow-usage
description: Report real model usage from a finished external workflow execution into AgentFlow usage analytics. Use for post-workflow report nodes, backfills, or retries; supports multi-model rollups and project-scoped credentials. Do not use to re-report executions AgentFlow already counts natively.
---

# Report external workflow usage

Read the complete execution summary from the host, validate it, then call this skill's reporting script. By default only handle the one execution the current workflow explicitly named.

## Workflow inputs

- `AGENTFLOW_URL`: target AgentFlow base URL.
- `AGENTFLOW_INSIGHT_TOKEN`: data-source token the host injects via a secret env var; never put the token in prompts, command args, artifacts, or logs, and never print env vars.
- `AGENTFLOW_USAGE_FILE`: path to the host-generated terminal summary JSON; a file argument may also be passed explicitly.
- Python 3: the script uses only the standard library.

When mounting into a workflow, see [workflow integration](references/workflow-integration.md). When first generating or converting input, read the [reporting contract](references/contract.md).

## Execution

1. Confirm the summary belongs to the named external execution and its status is `succeeded`, `failed`, or `cancelled`. Do not invent a separate "business execution" for the finalizer node, and do not rewrite report success as business success.
2. Use real model usage returned by the executor/API. If the host already provides a contract-compliant file, use it as-is; if another format is given, convert only from known field meanings. Do not estimate tokens, read unrelated local sessions, or pad unknown usage with zeros. If real usage is missing, stop and explain what host data is required; unknown cost may use `null` / `unknown`.
3. Invoke the script from this skill's root. Script paths are relative to the skill root; input file paths are relative to the working directory, which may differ from the skill directory.

```sh
python3 /absolute/path/to/report-workflow-usage/scripts/report_usage.py --check
python3 /absolute/path/to/report-workflow-usage/scripts/report_usage.py
```

Replace the path with the currently loaded skill root. If `AGENTFLOW_USAGE_FILE` is unset, pass the host JSON path after the script. `--check` only validates the file—no network, no token required.

4. `accepted` or `duplicate` means the receipt was persisted. Return report status, record ID, and execution ID; do not claim the business execution succeeded because of it. On failure, keep the original file and note that a backfill is possible.

## Retries and boundaries

- Same source, same record ID, and same content can safely retry. Fix record ID and execution ID before the first report; retries must not refresh timestamps/IDs or switch to another data-source token.
- The script retries network errors, 429, and 5xx up to 5 times by default; after that, stop this attempt and leave retries to the host. Do not auto-retry 400, 401, 403, 409, or 413; for 409, reconcile the original facts—do not mint a new ID to force a duplicate.
- Do not create data sources, expand user mappings, or change the workflow's primary task result. When integrating, be explicit about which project's data source to use; if the user invokes this skill or the host configures the report step, run with the existing config without reconfirming every time.
- One execution is reported by one source only. Native AgentFlow runs are already counted; do not re-report the same run as an external execution.
- An agent's final tokens are often only complete after that agent exits. To include a finalizer agent's own usage, the host must call the script after the session ends—do not claim a full usage report while that agent is still running.
