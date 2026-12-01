package domain

import (
	"fmt"
	"strings"
)

// StripPreviewBuild removes the synthetic preview node so the LOOP
// catalog never persists an engine-injected step.
func StripPreviewBuild(wf WorkflowDefinition) WorkflowDefinition {
	nodes := make([]WorkflowNode, 0, len(wf.Nodes))
	for _, node := range wf.Nodes {
		if IsPreviewBuildNode(node.ID) {
			continue
		}
		nodes = append(nodes, node)
	}
	edges := make([]WorkflowEdge, 0, len(wf.Edges))
	for _, edge := range wf.Edges {
		if IsPreviewBuildNode(edge.Source) || IsPreviewBuildNode(edge.Target) {
			continue
		}
		edges = append(edges, edge)
	}
	wf.Nodes = nodes
	wf.Edges = edges
	return wf
}

// AttachPreviewBuild guarantees the preview build node exists when the
// contract is enabled. A user-placed node keeps its own position and edges
// (the canvas allows inserting the build anywhere in the flow); only when the
// node is missing is it appended after every current success sink.
func AttachPreviewBuild(wf WorkflowDefinition) (WorkflowDefinition, error) {
	if wf.Preview != nil {
		preview := *wf.Preview
		wf.Preview = &preview
	}
	if err := wf.Preview.Validate(); err != nil {
		return wf, err
	}
	if !wf.Preview.Static() {
		return StripPreviewBuild(wf), nil
	}
	for i, node := range wf.Nodes {
		if IsPreviewBuildNode(node.ID) {
			// Older canvases persisted the original synthetic executor on
			// the node. The preview contract owns this choice.
			if node.ExecutorID != wf.Preview.SelectedExecutorID() {
				wf.Nodes = append([]WorkflowNode(nil), wf.Nodes...)
				wf.Nodes[i].ExecutorID = wf.Preview.SelectedExecutorID()
			}
			return wf, nil
		}
	}
	node := PreviewBuildNode(wf)
	sinks := previewSuccessSinks(wf)
	wf.Nodes = append(wf.Nodes, node)
	for i, source := range sinks {
		wf.Edges = append(wf.Edges, WorkflowEdge{
			ID:     fmt.Sprintf("%s-%d", PreviewBuildEdgeID, i+1),
			Source: source,
			Target: node.ID,
			When:   "success",
		})
	}
	return wf, nil
}

func PreviewBuildNode(wf WorkflowDefinition) WorkflowNode {
	contract := wf.Preview
	x, y := previewBuildPosition(wf.Nodes)
	return WorkflowNode{
		ID:              PreviewBuildNodeID,
		Name:            "Build Static Site",
		Type:            "agent",
		AgentID:         PreviewBuildAgentID,
		ExecutorID:      contract.SelectedExecutorID(),
		ExecutionScope:  ExecutionScopeRun,
		ArtifactOutputs: []ArtifactContract{PreviewBuildArtifact(contract)},
		OnFailure:       "fail",
		RetryStrategy:   "targeted_fix",
		CarryOver:       []string{"last_error"},
		MaxAttempts:     2,
		MaxReworks:      1,
		Position:        Position{X: x, Y: y},
	}
}

func PreviewBuildAgent(contract *PreviewContract) AgentDefinition {
	executorID := contract.SelectedExecutorID()
	model := ""
	if executorID != "" {
		model = contract.ModelOrDefault()
	}
	return AgentDefinition{
		ID:              PreviewBuildAgentID,
		Name:            "Build Static Site",
		Description:     "System step: build a hostable static site and archive it as a preview.",
		ExecutorID:      executorID,
		Model:           model,
		Prompt:          PreviewBuildPrompt(contract),
		ArtifactOutputs: []ArtifactContract{PreviewBuildArtifact(contract)},
		Loop: AgentLoopPolicy{
			Enabled:       true,
			MaxIterations: 2,
			ExitCondition: "all_gates_pass",
			OnExhausted:   "fail",
		},
	}
}

func PreviewBuildArtifact(contract *PreviewContract) ArtifactContract {
	return ArtifactContract{
		Name:     "frontend-preview",
		Path:     contract.EntryRel(),
		Required: true,
	}
}

func PreviewBuildPrompt(contract *PreviewContract) string {
	source := contract.SourceOrDist()
	index := contract.Index()
	entry := contract.EntryRel()
	return "Package the frontend app in the current workspace into a standalone static site so the user does not have to hand-write a build script.\n\n" +
		"This is the build step AgentFlow appends automatically when a LOOP enables Frontend Preview. The workspace may contain one or more repository subdirectories; upstream nodes already finished implementation and tests. After the build, the platform packs the static directory and deletes the workspace.\n\n" +
		"### Steps\n\n" +
		"1. Identify the frontend project (package.json, vite, webpack, rspack, next static export, etc.).\n" +
		"2. If the workspace has no frontend project (no Vite/webpack/Next config, no frontend package.json, no index.html), do not start a new project or hand-write a preview page, and do not create `" + source + "/" + index + "`—explain why and stop.\n" +
		"3. Install dependencies and run a production build; do not start a dev server.\n" +
		"4. Production builds must use a relative asset base: Vite `base: './'`, webpack/rspack `publicPath: 'auto'` or `'./'`; ban `base: '/'` or hard-coding assets at the site root.\n" +
		"5. Do not rely on a dev server; when preview opens, users can configure a backend URL and the gateway intercepts fetch/XHR to that address—do not invent a separate absolute API just for preview.\n" +
		"6. Place the final browsable static files under workspace root `" + source + "/`; the entry file must be `" + index + "`. If artifacts land inside a repo subdirectory, copy or sync them to workspace-root `" + source + "/`.\n" +
		"7. Do not change git remotes or commit unrelated files; on build failure, fix only what the logs show and retry.\n\n" +
		"### Done when\n\n" +
		"- Static site entry `" + entry + "` exists, can be opened directly, and the same directory contains the JS/CSS/assets the page references.\n" +
		"- Entry and chunk asset URLs must be relative (`./assets/...`), not site-root `/assets/`.\n" +
		"- Do not leave a dev server that only works with `npm run dev`.\n\n" +
		"### Forbidden\n\n" +
		"- Use only the existing repositories; do not start an unrelated project.\n" +
		"- Do not invent a static site in a non-frontend repo just to satisfy the artifact contract.\n" +
		"- Do not copy source, node_modules, or .git into " + source + ".\n"
}

func previewSuccessSinks(wf WorkflowDefinition) []string {
	outgoing := map[string]bool{}
	for _, edge := range wf.Edges {
		if strings.TrimSpace(edge.When) != "" && !strings.EqualFold(edge.When, "success") {
			continue
		}
		outgoing[edge.Source] = true
	}
	sinks := make([]string, 0, len(wf.Nodes))
	for _, node := range wf.Nodes {
		if outgoing[node.ID] {
			continue
		}
		sinks = append(sinks, node.ID)
	}
	return sinks
}

func previewBuildPosition(nodes []WorkflowNode) (float64, float64) {
	if len(nodes) == 0 {
		return 110, 120
	}
	maxX, maxY := nodes[0].Position.X, nodes[0].Position.Y
	for _, node := range nodes[1:] {
		if node.Position.X > maxX {
			maxX = node.Position.X
		}
		if node.Position.Y > maxY {
			maxY = node.Position.Y
		}
	}
	return maxX + 280, maxY
}
