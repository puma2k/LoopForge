# Integrate the skill into a workflow

## External agent workflows

Place the whole `report-workflow-usage` folder in the host's skill directory and mount it onto a finalizer agent with the host's existing mechanism. Provide these inputs in the workflow config for that step:

| Input | Source |
|---|---|
| `AGENTFLOW_URL` | Target platform URL |
| `AGENTFLOW_INSIGHT_TOKEN` | CI / executor secret config — not node prompts |
| `AGENTFLOW_USAGE_FILE` | Absolute path to this execution's terminal summary file |

Ready-to-use finalizer instruction:

> Use $report-workflow-usage to report the external execution summary in AGENTFLOW_USAGE_FILE to the configured data source. Validate first and use only real host usage; keep the original status and idempotency IDs. Return the accept receipt; on failure keep the file, mark it for backfill, and do not change the primary task result.

Schedule this after business execution has finished and final usage is on disk. Success, failure, and cancel should all enter the host's finalizer / finally / always-run step. A single "on success go next" edge cannot guarantee failed runs are reported; if the host is force-killed, only a later backfill can recover.

If the last agent's usage must be included in the total, have the host call the script directly after that agent exits. The same pattern works for agent-less CI workflows:

```sh
python3 "$USAGE_SKILL_ROOT/scripts/report_usage.py" --check
python3 "$USAGE_SKILL_ROOT/scripts/report_usage.py"
```

`USAGE_SKILL_ROOT` is the absolute path of the unpacked skill. The host generates JSON per `contract.md` and does not depend on preset CI-vendor variables. The working directory may differ from the skill directory.

Host integration sketch (pseudocode; adapt to your executor):

```text
Run the main workflow and keep its success/failure/cancel status
Wait for the executor to persist final usage
Save a stable full summary JSON (record ID, execution ID, and finish time fixed)
In the finalizer, call the skill or script
  accepted/duplicate -> record the receipt
  failure -> keep the file, schedule backfill; primary task result unchanged
```

Skill context does not automatically forward process env vars: confirm the script process that runs the skill receives the env vars above. Credentials must be injected by the host in a trusted execution environment—avoid printing them in logs.

## Mounting in AgentFlow

The platform inheritance chain is: **workflow node → role definition → Skills → skill files in the execution environment**.

1. In Skill management, create a skill; prefer ID `report-workflow-usage`.
2. After saving, upload the whole skill folder or ZIP; keep the relative layout of `SKILL.md`, `scripts/`, `references/`, and `agents/`.
3. On the finalizer node's role definition, enable the skill; bind that role to the workflow node.
4. Configure env vars on the executor/Runner that runs it, and hand the **external execution summary file** to the node. Selecting a skill does not create credentials or collect final tokens automatically.

No new workflow-level `skills` field or auto-install path was added; no workflow schema migration or startup seed is required.

Runs executed by AgentFlow itself are already counted in analytics. Use this skill only when a node collects and forwards execution facts from another external system—never re-report that platform run. Do not attach the skill to every business node and re-report the same totals.
