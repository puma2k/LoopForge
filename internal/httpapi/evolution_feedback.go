package httpapi

import (
	"strconv"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/evolution"
)

// Feedback remains a reader action. It may materialize its own problem, but
// never generates a proposal, archives other assets, changes policy or runs a model.
type evoFeedbackResponse struct {
	domain.EvoSignal
	FindingID string `json:"findingId,omitempty"`
	ClusterID string `json:"clusterId,omitempty"`
	Message   string `json:"message"`
}

func (h *evolutionHandlers) feedbackFinding(run domain.Run, sig domain.EvoSignal) evoFeedbackResponse {
	out := evoFeedbackResponse{EvoSignal: sig}
	if run.IsWorkspace() {
		out.Message = "Feedback saved. The workspace dialogue does not currently support asset evolution, please verify during the SOP run of bound saved characters."
		return out
	}
	if !domain.TerminalRunStatus(run.Status) {
		out.Message = "Feedback saved. After the run is completed, you can check the latest run on the RSI workbench."
		return out
	}
	node, ok := evolution.FeedbackNode(run, sig.NodeID)
	if !ok {
		out.Message = "Feedback saved. This run has no executed character nodes and cannot generate character improvement issues at this time."
		return out
	}
	agent, ok := h.evolvableAgent(run.WorkflowSnapshot, node.AgentID)
	if !ok {
		out.Message = "Feedback saved. This node is not bound to an evolveable saved character. Please bind the project character in SOP and then create a new one and run it."
		return out
	}
	if h.repo.EvoLevel(domain.EvoAssetAgent, agent.ID) == domain.EvoLevelOff {
		out.Message = "Feedback saved. This character has evolution turned off, check recent runs after turning it on in evolution settings."
		return out
	}
	for _, pin := range h.repo.RunAssetPins(run.ID) {
		if pin.AssetKind == domain.EvoAssetAgent && pin.AssetID == agent.ID && pin.Hash != domain.ContentHash(domain.EvoAgentContent(agent)) {
			out.Message = "Feedback saved. This run uses the old version of the role body, please use the current version to create a new run and verify it."
			return out
		}
	}
	at := run.CreatedAt
	if at.IsZero() {
		at = run.UpdatedAt
	}
	if at.Before(time.Now().UTC().AddDate(0, 0, -evoDefaultWindowDays)) {
		out.Message = "Feedback saved. The run exceeds the nearly " + strconv.Itoa(evoDefaultWindowDays) + "-day check range, please use the current role to create a new run and verify it."
		return out
	}
	h.findingsM.Lock()
	defer h.findingsM.Unlock()
	runs := h.loadWindowRuns(sig.ProjectID, evoDefaultWindowDays, evoMaxDiagnoseRuns)
	containsRun := false
	for _, item := range runs {
		containsRun = containsRun || item.ID == run.ID
	}
	if !containsRun {
		// Explicit feedback still gets examined when its recent run fell past
		// the bounded automatic scan; the rest of the window remains bounded.
		if len(runs) == evoMaxDiagnoseRuns {
			runs = runs[:len(runs)-1]
		}
		runs = append(runs, run)
	}
	in := h.diagnoseInput(sig.ProjectID, evoDefaultWindowDays, runs, h.repo.EvoLevel)
	for _, f := range evolution.Diagnose(in) {
		if f.AssetKind != domain.EvoAssetAgent || f.AssetID != agent.ID {
			continue
		}
		saved, err := h.saveDiagnosedFinding(f, h.repo.EvoFindings(sig.ProjectID, domain.EvoFindingOpen, domain.EvoFindingProposed), h.repo.EvoQueue(sig.ProjectID))
		if err != nil {
			out.Message = "The feedback has been saved, and the sorting out of the issues has not yet been completed. Please check recent runs in the RSI workbench later."
			return out
		}
		out.FindingID = saved.ID
		out.Message = "Feedback has been added to the RSI workbench."
		for _, cluster := range saved.Clusters {
			if cluster.Kind != evolution.SignalUserFeedback || cluster.NodeID != node.ID {
				continue
			}
			for _, occurrence := range cluster.Occurrences {
				if occurrence.RunID == run.ID && occurrence.Detail == domain.TrimEvoText(sig.Detail, 400) {
					out.ClusterID = cluster.ID
				}
			}
		}
		return out
	}
	out.Message = "The feedback has been saved and cannot be associated with the current character issue. Please check recent runs in the RSI workbench."
	return out
}

func (h *evolutionHandlers) saveDiagnosedFinding(f domain.EvoFinding, active []domain.EvoFinding, queued []domain.EvoQueueItem) (domain.EvoFinding, error) {
	matched := false
	for _, existing := range active {
		if existing.AssetKind != f.AssetKind || existing.AssetID != f.AssetID {
			continue
		}
		if existing.Status == domain.EvoFindingProposed || existing.ProposalID != "" || evoFindingQueued(queued, existing.ID) {
			if !sameEvoFindingIntent(f, existing) {
				continue
			}
			f = existing
		} else {
			f = mergeEvoFinding(f, existing)
		}
		matched = true
		break
	}
	if !matched {
		f.ID = "evf-" + randomID()
	}
	if p, open := h.repo.OpenEvoProposalForAsset(f.AssetKind, f.AssetID); open && p.ProjectID == f.ProjectID && p.FindingID == f.ID {
		f.ProposalID = p.ID
	}
	return f, h.repo.PutEvoFinding(f)
}
