package platform

import (
	"fmt"

	aitools "github.com/VersusControl/versus-incident/pkg/agent/ai/tools"
)

// Tool names and capabilities are defined once so the tools and their catalog
// records cannot drift apart.
const (
	argoWorkflowAnalyzeName = "argo_workflow_analyze"

	// argoCapability is the availability fact the Argo tool reports once
	// constructed.
	argoCapability = "argo_workflows"
)

// The agent refuses to build its chat and analyze agents when a runtime tool
// has no catalog record, so the records are registered at package
// initialization, before any agent exists. A failure here is a programming
// error (a name clash or an invalid record) and stops the process at startup
// rather than disabling the agents later.
func init() {
	if err := aitools.RegisterExtension(catalogMetadata(), catalogCards()); err != nil {
		panic(fmt.Sprintf("platform: register tool catalog: %v", err))
	}
}

func argoRequirement() aitools.Requirement {
	return aitools.Requirement{Kind: aitools.RequirementCapability, Capabilities: []string{argoCapability}}
}

func catalogMetadata() []aitools.Metadata {
	return []aitools.Metadata{
		{Group: aitools.GroupCommon, Name: argoWorkflowAnalyzeName, DisplayName: "Argo Workflow analysis", Description: "Find why an Argo Workflow failed, including workflows already deleted from the cluster.", Requirement: argoRequirement()},
	}
}

func catalogCards() []aitools.ToolsetMetadata {
	return []aitools.ToolsetMetadata{{
		ID:          "argo-workflows",
		Section:     aitools.SectionConnector,
		DisplayName: "Argo Workflows",
		Description: "Inspect the phase and failed steps of Argo Workflows, including archived runs. Read-only.",
		IconKey:     "argo",
		ToolNames:   []string{argoWorkflowAnalyzeName},
		Requirement: argoRequirement(),
		Visibility:  aitools.VisibilityAlways,
	}}
}
