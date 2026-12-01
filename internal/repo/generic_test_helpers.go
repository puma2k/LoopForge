package repo

import "agentflow/internal/domain"

// SeedTestGenericTemplates inserts compact generic_templates rows so tests can
// exercise listing, clone, and catalog lookups without shipping playbook text
// in the production binary.
func SeedTestGenericTemplates(s *Store) error {
	if s == nil {
		return nil
	}
	for _, template := range []GenericTemplate{testBackendGenericTemplate(), testNamedGenericTemplate(GenericProductDeliveryWorkflowID, "Generic product delivery LOOP", GenericAgentProductPRD), testNamedGenericTemplate(GenericFrontendDeliveryWorkflowID, "Generic frontend delivery LOOP", GenericAgentFrontendShape)} {
		if err := s.PutGenericTemplate(template); err != nil {
			return err
		}
	}
	return nil
}

func testNamedGenericTemplate(id, name, agentID string) GenericTemplate {
	return GenericTemplate{
		Workflow: domain.WorkflowDefinition{
			ID: id, Name: name, Version: 1, Revision: 1, Status: "published",
			Owner: "Platform", Description: name, SandboxProfileID: GenericDockerSandboxID,
			Generic: true,
			Nodes: []domain.WorkflowNode{
				{ID: "work", Name: "Execute", Type: "agent", AgentID: agentID, MaxAttempts: 1, ArtifactOutputs: []domain.ArtifactContract{{Name: "report", Path: "report.md", Required: true}}},
			},
		},
		Agents: []domain.AgentDefinition{{
			ID: agentID, Name: name + " role", Version: 1, ExecutorID: "codebuddy",
			Prompt: "Complete the task\n\nTask input: {{input}}",
		}},
	}
}

func testBackendGenericTemplate() GenericTemplate {
	agents := []struct {
		id, name string
		mcp      []string
		skills   []string
	}{
		{GenericAgentRequirement, "Requirement shaping", nil, []string{GenericSkillClarifyRequirements}},
		{GenericAgentDesign, "Solution design", nil, []string{GenericSkillTechDesign, GenericSkillWritingPlans}},
		{GenericAgentImplement, "Implement", nil, []string{GenericSkillBrainstorming}},
		{GenericAgentReview, "Independent review", nil, []string{GenericSkillKnowledgeDistill}},
		{GenericAgentTest, "Test verification", nil, nil},
		{GenericAgentMR, "Open MR", []string{"gongfeng"}, nil},
		{GenericAgentSummary, "Delivery summary", nil, nil},
	}
	outAgents := make([]domain.AgentDefinition, 0, len(agents))
	nodes := make([]domain.WorkflowNode, 0, len(agents))
	for i, spec := range agents {
		outAgents = append(outAgents, domain.AgentDefinition{
			ID: spec.id, Name: spec.name, Version: 1, ExecutorID: "codebuddy",
			Rules:      []string{GenericRuleCore, GenericRuleBackendProfile},
			Skills:     spec.skills,
			MCPServers: spec.mcp,
			Prompt:     spec.name + "\n\nTask input: {{input}}",
		})
		nodeID := spec.id
		switch spec.id {
		case GenericAgentRequirement:
			nodeID = "requirement"
		case GenericAgentDesign:
			nodeID = "design"
		case GenericAgentImplement:
			nodeID = "implement"
		case GenericAgentReview:
			nodeID = "review"
		case GenericAgentTest:
			nodeID = "test"
		case GenericAgentMR:
			nodeID = "mr"
		case GenericAgentSummary:
			nodeID = "summary"
		}
		nodes = append(nodes, domain.WorkflowNode{
			ID: nodeID, Name: spec.name, Type: "agent", AgentID: spec.id, MaxAttempts: 1,
			ArtifactOutputs: []domain.ArtifactContract{{Name: nodeID + "-report", Path: nodeID + "-report.md", Required: true}},
			Position:        domain.Position{X: float64(80 + i*80), Y: 200},
		})
	}
	return GenericTemplate{
		Workflow: domain.WorkflowDefinition{
			ID: GenericBackendDeliveryWorkflowID, Name: "Generic backend delivery LOOP (LoopForge)",
			Version: 1, Revision: 1, Status: "published", Owner: "Platform",
			Description:      "Test generic backend LOOP",
			SandboxProfileID: GenericDockerSandboxID, Generic: true,
			Requirements: []domain.WorkflowRequirement{
				{Key: RequirementGongfengGitToken, NodeID: "mr", Label: "Gongfeng Git Token", Hint: "push requires a Git token", Setup: "settings"},
				{Key: RequirementGongfengMCP, NodeID: "mr", Label: "Gongfeng MCP", Hint: "Creating an MR requires Gongfeng MCP", Setup: "mcp"},
			},
			Nodes: nodes,
			Edges: []domain.WorkflowEdge{
				{ID: "e1", Source: "requirement", Target: "design", When: "success"},
				{ID: "e2", Source: "design", Target: "implement", When: "success"},
				{ID: "e3", Source: "implement", Target: "review", When: "success"},
				{ID: "e4", Source: "review", Target: "test", When: "success"},
				{ID: "e5", Source: "test", Target: "mr", When: "success"},
				{ID: "e6", Source: "mr", Target: "summary", When: "success"},
			},
		},
		Agents: outAgents,
		Rules: []domain.RuleDefinition{
			{ID: GenericRuleCore, Name: "LoopForge core", Content: "follow the stored template"},
			{ID: GenericRuleBackendProfile, Name: "Backend profile", Content: "backend delivery"},
		},
		Skills: []domain.SkillDefinition{
			{ID: GenericSkillClarifyRequirements, Name: "Clarify requirements", Content: "clarify"},
			{ID: GenericSkillBrainstorming, Name: "Solution brainstorming", Content: "brainstorm"},
			{ID: GenericSkillTechDesign, Name: "Technical design", Content: "design"},
			{ID: GenericSkillWritingPlans, Name: "Execution plan", Content: "plan"},
			{ID: GenericSkillKnowledgeDistill, Name: "Knowledge distillation", Content: "distill"},
		},
	}
}
