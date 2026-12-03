package httpapi

import (
	"bytes"
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"agentflow/internal/domain"
	"agentflow/internal/engine"
)

// (a)(e) Shared online runner with claude-code local login opens both
// /api/executor-models and /api/assistant/models without a default runner.
func TestExecutorAndAssistantModelsAgreeOnSharedRunnerCLI(t *testing.T) {
	assistant, _ := workbenchFixture(t)
	stubCLIModelDiscovery(t)
	st := assistant.repo
	if err := st.PutUser(domain.User{LoginName: "cli-agree"}); err != nil {
		t.Fatal(err)
	}
	user, _ := st.UserByLoginName("cli-agree")
	if err := st.PutProject(domain.Project{ID: "agree-p", Name: "Agree", OwnerID: user.ID}); err != nil {
		t.Fatal(err)
	}
	machine := domain.Runner{
		ID: "agree-claude", Name: "Agree Claude", OwnerUserID: user.ID,
		Status: domain.RunnerStatusOnline, RunnerVersion: domain.RunnerVersionCLISettings,
		Runtimes: []domain.RunnerRuntime{
			{Provider: assistantEngineClaude, Status: domain.RuntimeStatusOnline, AuthMode: domain.RuntimeAuthLocal},
		},
	}
	if err := st.PutRunner(machine); err != nil {
		t.Fatal(err)
	}
	if err := st.SetRunnerSharedProjects(machine.ID, user.ID, []string{"agree-p"}); err != nil {
		t.Fatal(err)
	}

	handler := &catalogHandlers{deps: assistant.deps}
	c, rec := workbenchContext(user, http.MethodGet, "/api/executor-models?projectId=agree-p", &bytes.Buffer{})
	handler.executorModels(c)
	var catalogs map[string]executorModelCatalog
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &catalogs) != nil {
		t.Fatalf("executor models: %d %s", rec.Code, rec.Body)
	}
	claude := catalogs["claude"]
	if !claude.Configured || claude.Source != engine.CLISourceRunner || claude.Runners != 1 {
		t.Fatalf("executor claude = %+v", claude)
	}

	for _, query := range []string{"?projectId=agree-p", "?schedule=1&projectId=agree-p"} {
		c, rec = workbenchContext(user, http.MethodGet, "/api/assistant/models"+query, &bytes.Buffer{})
		assistant.models(c)
		var catalog assistantModelCatalog
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &catalog) != nil {
			t.Fatalf("assistant models %s: %d %s", query, rec.Code, rec.Body)
		}
		var option assistantEngineOption
		for _, eng := range catalog.Engines {
			if eng.ID == assistantEngineClaude {
				option = eng
				break
			}
		}
		if !option.Configured || option.Source != engine.CLISourceRunner {
			t.Fatalf("assistant models %s claude = %+v", query, option)
		}
	}
}

// An owned online runner-login CLI stays configured on /api/assistant/models
// with the bot/chat projectId even when the machine is not shared for SOPs
// (executor-models still requires CanUseRunner sharing).
func TestAssistantModelsCountsOwnedConversationRunner(t *testing.T) {
	assistant, _ := workbenchFixture(t)
	stubCLIModelDiscovery(t)
	st := assistant.repo
	if err := st.PutUser(domain.User{LoginName: "cli-owned"}); err != nil {
		t.Fatal(err)
	}
	user, _ := st.UserByLoginName("cli-owned")
	for _, id := range []string{"owned-p", "other-p"} {
		if err := st.PutProject(domain.Project{ID: id, Name: id, OwnerID: user.ID}); err != nil {
			t.Fatal(err)
		}
	}
	machine := domain.Runner{
		ID: "owned-codex", Name: "Owned Codex", OwnerUserID: user.ID,
		Status: domain.RunnerStatusOnline, RunnerVersion: domain.RunnerVersionCLISettings,
		Runtimes: []domain.RunnerRuntime{
			{Provider: assistantEngineCodex, Status: domain.RuntimeStatusOnline, AuthMode: domain.RuntimeAuthLocal},
		},
	}
	if err := st.PutRunner(machine); err != nil {
		t.Fatal(err)
	}
	// Shared only with other-p: SOP pickers for owned-p stay closed.
	if err := st.SetRunnerSharedProjects(machine.ID, user.ID, []string{"other-p"}); err != nil {
		t.Fatal(err)
	}

	handler := &catalogHandlers{deps: assistant.deps}
	c, rec := workbenchContext(user, http.MethodGet, "/api/executor-models?projectId=owned-p", &bytes.Buffer{})
	handler.executorModels(c)
	var catalogs map[string]executorModelCatalog
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &catalogs) != nil {
		t.Fatalf("executor models: %d %s", rec.Code, rec.Body)
	}
	if catalogs["codex"].Configured {
		t.Fatalf("unshared owned runner must stay closed for SOP executor-models: %+v", catalogs["codex"])
	}

	for _, query := range []string{"", "?projectId=owned-p"} {
		c, rec = workbenchContext(user, http.MethodGet, "/api/assistant/models"+query, &bytes.Buffer{})
		assistant.models(c)
		var catalog assistantModelCatalog
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &catalog) != nil {
			t.Fatalf("assistant models %s: %d %s", query, rec.Code, rec.Body)
		}
		var option assistantEngineOption
		for _, eng := range catalog.Engines {
			if eng.ID == assistantEngineCodex {
				option = eng
				break
			}
		}
		if !option.Configured || option.Personal || option.Source != engine.CLISourceRunner {
			t.Fatalf("assistant models %s codex = %+v, want configured runner-login", query, option)
		}
		if !slices.Contains(option.RunnerNames, "Owned Codex") {
			t.Fatalf("assistant models %s missing runner name: %+v", query, option)
		}
	}
}

// (b) Offline / disabled / not shared -> executor-models reports false.
func TestExecutorModelsSharedRunnerNegativeCases(t *testing.T) {
	assistant, _ := workbenchFixture(t)
	stubCLIModelDiscovery(t)
	st := assistant.repo
	if err := st.PutUser(domain.User{LoginName: "cli-neg"}); err != nil {
		t.Fatal(err)
	}
	user, _ := st.UserByLoginName("cli-neg")
	for _, id := range []string{"neg-p", "neg-other"} {
		if err := st.PutProject(domain.Project{ID: id, Name: id, OwnerID: user.ID}); err != nil {
			t.Fatal(err)
		}
	}
	handler := &catalogHandlers{deps: assistant.deps}
	put := func(machine domain.Runner, share []string) {
		t.Helper()
		machine.OwnerUserID = user.ID
		machine.RunnerVersion = domain.RunnerVersionCLISettings
		if err := st.PutRunner(machine); err != nil {
			t.Fatal(err)
		}
		if len(share) > 0 {
			if err := st.SetRunnerSharedProjects(machine.ID, user.ID, share); err != nil {
				t.Fatal(err)
			}
		}
	}
	put(domain.Runner{ID: "neg-off", Status: domain.RunnerStatusOffline, Runtimes: []domain.RunnerRuntime{
		{Provider: assistantEngineClaude, Status: domain.RuntimeStatusOnline, AuthMode: domain.RuntimeAuthLocal},
	}}, []string{"neg-p"})
	put(domain.Runner{ID: "neg-dis", Status: domain.RunnerStatusOnline, Runtimes: []domain.RunnerRuntime{
		{Provider: assistantEngineClaude, Status: domain.RuntimeStatusDisabled, AuthMode: domain.RuntimeAuthLocal},
	}}, []string{"neg-p"})
	put(domain.Runner{ID: "neg-uns", Status: domain.RunnerStatusOnline, Runtimes: []domain.RunnerRuntime{
		{Provider: assistantEngineClaude, Status: domain.RuntimeStatusOnline, AuthMode: domain.RuntimeAuthLocal},
	}}, []string{"neg-other"})
	c, rec := workbenchContext(user, http.MethodGet, "/api/executor-models?projectId=neg-p", &bytes.Buffer{})
	handler.executorModels(c)
	var catalogs map[string]executorModelCatalog
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &catalogs) != nil {
		t.Fatalf("executor models: %d %s", rec.Code, rec.Body)
	}
	if catalogs["claude"].Configured {
		t.Fatalf("negative runners counted: %+v", catalogs["claude"])
	}
	put(domain.Runner{ID: "neg-ok", Status: domain.RunnerStatusOnline, Runtimes: []domain.RunnerRuntime{
		{Provider: assistantEngineClaude, Status: domain.RuntimeStatusOnline, AuthMode: domain.RuntimeAuthLocal},
	}}, []string{"neg-p"})
	c, rec = workbenchContext(user, http.MethodGet, "/api/executor-models?projectId=neg-p", &bytes.Buffer{})
	handler.executorModels(c)
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &catalogs) != nil {
		t.Fatalf("executor models ok: %d %s", rec.Code, rec.Body)
	}
	if !catalogs["claude"].Configured || catalogs["claude"].Source != engine.CLISourceRunner {
		t.Fatalf("shared online runner: %+v", catalogs["claude"])
	}
}
