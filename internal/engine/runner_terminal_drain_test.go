package engine

import (
	"testing"

	"agentflow/internal/domain"
)

// These tests lock the engine side of the runner terminal-result drain: when
// the runner stops a CLI that a background dev server kept alive, it reports
// the task as Success with exit code 0 and the gate file in its outputs. The
// engine must decide the node from that gate alone, exactly as if the CLI had
// exited on its own.

const drainedGatePath = ".agentflow/gate-results/review/attempt-1.json"

func drainedRunnerOutputs(gate string) nodeOutputs {
	outputs := newReportedOutputs(nil)
	files := map[string]string{}
	if gate != "" {
		files[drainedGatePath] = gate
	}
	outputs.absorb(&domain.RunnerTaskOutputs{Files: files})
	return outputs
}

func TestRunnerDrainedTaskAppliesReportedGateDecision(t *testing.T) {
	t.Parallel()
	cases := []struct {
		gate       string
		wantErr    bool
		wantAction string
	}{
		{gate: `{"decision":"pass","reason":"page renders"}`},
		{gate: `{"decision":"fail","reason":"build is broken"}`, wantErr: true, wantAction: "fail"},
		{gate: `{"decision":"human","reason":"layout differs","actionRequired":"confirm the new layout"}`, wantErr: true, wantAction: "human"},
	}
	for _, tc := range cases {
		submitted, err := readGateResultFrom(drainedRunnerOutputs(tc.gate), drainedGatePath)
		if err != nil || submitted == nil {
			t.Fatalf("gate %s not read from runner outputs: %v", tc.gate, err)
		}
		gateErr, action, rejected := applyGateResult(submitted, "")
		if (gateErr != nil) != tc.wantErr || action != tc.wantAction || rejected {
			t.Fatalf("gate %s: err=%v action=%q rejected=%v", tc.gate, gateErr, action, rejected)
		}
	}
}

// A drained task whose agent never submitted a gate reports no gate file. The
// engine sees "no gate" (not an error) and takes the existing missing-result
// path, which resumes the CLI session to ask for the submission (covered end
// to end by TestSubmitGateResumesSessionWhenResultIsMissing).
func TestRunnerDrainWithoutGateResumesSession(t *testing.T) {
	t.Parallel()
	submitted, err := readGateResultFrom(drainedRunnerOutputs(""), drainedGatePath)
	if err != nil || submitted != nil {
		t.Fatalf("missing gate must read as absent so the engine resumes the session: gate=%+v err=%v", submitted, err)
	}
}
