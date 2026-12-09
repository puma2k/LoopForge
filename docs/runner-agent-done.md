# Runner: finishing a step when the CLI stays alive after its result

An Agent CLI sometimes keeps running after its turn is over. The usual cause is
a background dev server (`pnpm dev`, `next dev`, …) that the agent started and
did not stop. The shell that started it calls `setsid`, so it leaves the CLI's
process group. Before this change, `cursor-agent -p` stayed alive for as long
as that server ran, and a runner with `-concurrency 1` kept its only slot for hours.

## What the runner does

1. **Stops the CLI shortly after its terminal result.** Once the protocol
   stream emits its terminal `result` event, the runner waits
   `ConversationTerminalResultDrain` (2.5s) for trailing output. If the CLI is
   still running after that, the runner stops it (`SOPDrainDeadline`, upstream
   behaviour since v0.4.5). This applies to every Agent CLI on the host, bwrap,
   docker and local sandbox paths.
2. **Reports the protocol result, not the signal.** A CLI stopped this way is
   reported as `success` with exit code `0`, unless the protocol result itself
   was an error. The engine then reads the node decision from the gate file
   (`.agentflow/gate-results/<node>/attempt-<n>.json`), so `pass`, `fail`,
   `human` and `rework` apply exactly as if the CLI had exited on its own.
3. **Reaps the whole process tree.** On every runner-initiated stop (terminal-result
   drain, Pause/Cancel, stall timeout), the runner first SIGKILLs every
   descendant it has tracked. That includes setsid'd dev servers, which a
   process-group signal cannot reach. Then it sends SIGTERM to the CLI's process
   group, escalating to SIGKILL after 10s. The wait for the process to exit is
   bounded (`cancelGrace + 5s`), so a stuck process cannot hold the slot.
   - **Host:** descendants are tracked through `/proc` while the CLI is alive
     (`internal/proctree`).
   - **Local sandbox driver:** the same tracker runs. Cancel reaps the tree.
     Commands that own their process group also reap it when they exit.
   - **bwrap:** stopping bwrap tears down its PID namespace, including any
     background processes.
   - **docker:** see "Remaining risks".
4. **Frees the slot.** The task completes, `running` drops, and the next queued
   task is claimed.

If the agent emitted its result but never called `submit_gate_result`, the
task still completes after the drain. The engine finds no gate and takes the
existing path: it resumes the same CLI session and asks the agent to submit one.

## What the operator sees

- Run logs show `executor exited …` / `process.finished`. The node then
  continues from the gate.
- A step that is still working (no terminal result yet) is never stopped by
  this mechanism. Only Pause, Cancel or the stall timeout stop it.

## Intervening

**Pause** on LoopForge is still the only intervention you need. Pause always
wins, including when it arrives in the 2.5s window between the result and the
drain. The task is reported `canceled`, the run pauses as before, and the
runner reaps the CLI's background processes. You do not need to SSH in and
kill processes by hand.

## Agent instructions

The node-result prompt asks the agent to stop every dev server and background
process it started before calling `submit_gate_result`. This only reduces how
often the runner has to clean up; nothing depends on the agent following it.

## Configuration

There is nothing to tune. The `-agent-done-grace` flag and the
`AGENTFLOW_RUNNER_AGENT_DONE_GRACE` variable from an earlier design are still
accepted so existing launch scripts keep working. They are ignored, and the
runner logs a deprecation warning when either is set.

## Remaining risks

- **A preview that a later step needs is stopped.** A dev server started in one
  step does not survive into the next. The long-term fix is runner-managed
  previews (`docs/proposals/frontend-preview-delivery-lifecycle.md`).
- **docker exec is not verified.** For ordinary Agent commands the docker driver
  only kills the `docker exec` client on cancel, and Docker does not forward
  that to the process in the container. A background process inside the task
  container can therefore outlive the step until the container is removed. The
  slot is still released, because the runner does not wait for that process.
  This needs its own follow-up issue.
