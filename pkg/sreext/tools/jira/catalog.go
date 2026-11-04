package jira

import (
	"fmt"

	aitools "github.com/VersusControl/versus-incident/pkg/agent/ai/tools"
)

// Tool names are defined once so the tools and their catalog records cannot
// drift apart.
const (
	fetchIssueName = "jira_fetch_issue"
	searchName     = "jira_search"

	// capability is the availability fact the tools report once constructed.
	capability = "jira"
)

// The agent refuses to build its chat and analyze agents when a runtime tool
// has no catalog record, so the records are registered at package
// initialization, before any agent exists. A failure here is a programming
// error (a name clash or an invalid record) and stops the process at startup
// rather than disabling the agents later.
func init() {
	if err := aitools.RegisterExtension(catalogMetadata(), catalogCards()); err != nil {
		panic(fmt.Sprintf("jira: register tool catalog: %v", err))
	}
}

func requirement() aitools.Requirement {
	return aitools.Requirement{Kind: aitools.RequirementCapability, Capabilities: []string{capability}}
}

func catalogMetadata() []aitools.Metadata {
	return []aitools.Metadata{
		{Group: aitools.GroupCommon, Name: fetchIssueName, DisplayName: "Jira issue", Description: "Fetch one Jira issue with its description, recent comments and image attachment references.", Requirement: requirement()},
		{Group: aitools.GroupCommon, Name: searchName, DisplayName: "Search Jira", Description: "Search Jira issues with JQL and return lightweight hits to follow up on.", Requirement: requirement()},
	}
}

func catalogCards() []aitools.ToolsetMetadata {
	return []aitools.ToolsetMetadata{{
		ID:          "jira",
		Section:     aitools.SectionConnector,
		DisplayName: "Jira",
		Description: "Look up Jira issues related to an incident. Read-only: it never changes Jira.",
		IconKey:     "jira",
		ToolNames:   []string{fetchIssueName, searchName},
		Requirement: requirement(),
		Visibility:  aitools.VisibilityAlways,
	}}
}
