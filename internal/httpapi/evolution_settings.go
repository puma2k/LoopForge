package httpapi

import (
	"agentflow/internal/domain"
	"os"
	"strconv"
)

func evolutionAutoEnabled() bool {
	enabled, _ := strconv.ParseBool(os.Getenv("AGENTFLOW_EVOLUTION_AUTO_ENABLED"))
	return enabled
}

func privateEvolutionAsset(asset evoAsset, projectID string) error {
	if asset.Global || asset.ProjectID == "" || asset.ProjectID != projectID {
		return evoConflict("Currently only the private roles and rules of the current project are supported; shared or platform assets are for diagnosis only, please copy them as project private assets first")
	}
	return nil
}

func (h *evolutionHandlers) autoEvolution(asset evoAsset) bool {
	return evolutionAutoEnabled() && privateEvolutionAsset(asset, asset.ProjectID) == nil && h.repo.EvoLevel(asset.Kind, asset.ID) >= domain.EvoLevelAuto
}
