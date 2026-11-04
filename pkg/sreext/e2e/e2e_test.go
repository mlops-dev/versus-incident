// Package e2e checks that the sreext tools work inside the real agent
// construction path, not only in isolation. Each tool package has its own unit
// tests; the failures that matter at deploy time sit between the packages and
// the core (a tool the catalog does not know, a schema the model adapter
// rejects) and only show up when the agents are actually built.
package e2e

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"github.com/VersusControl/versus-incident/pkg/agent"
	aitools "github.com/VersusControl/versus-incident/pkg/agent/ai/tools"
	"github.com/VersusControl/versus-incident/pkg/config"
	"github.com/VersusControl/versus-incident/pkg/core"
	sreextconfig "github.com/VersusControl/versus-incident/pkg/sreext/config"
	"github.com/VersusControl/versus-incident/pkg/sreext/tools/jira"
	"github.com/VersusControl/versus-incident/pkg/sreext/tools/platform"
	"github.com/VersusControl/versus-incident/pkg/storage"
	"github.com/VersusControl/versus-incident/pkg/tenancy"
)

var sreextToolNames = []string{"jira_fetch_issue", "jira_search", "argo_workflow_analyze"}

// enabledTools builds every sreext tool with all capabilities switched on.
func enabledTools(t *testing.T) []core.Tool {
	t.Helper()
	root := sreextconfig.Root{
		Jira: sreextconfig.JiraConfig{Enable: true, CloudID: "cid", SecretDir: t.TempDir(), ProjectScope: "OPS"},
		Argo: sreextconfig.ArgoConfig{Enable: true, Endpoint: "http://argo-workflows-server.argo:2746"},
	}
	if err := root.Validate(); err != nil {
		t.Fatal(err)
	}
	tools := jira.Tools(root.Jira, nil)
	tools = append(tools, platform.Tools(root)...)
	return tools
}

func names(tools []core.Tool) []string {
	out := make([]string, 0, len(tools))
	for _, tool := range tools {
		out = append(out, tool.Name())
	}
	slices.Sort(out)
	return out
}

func buildBundle(scope tenancy.OrgScope) agent.AIBundle {
	cfg := config.AgentConfig{AI: config.AgentAIConfig{Enable: true, Model: "gpt-4o-mini"}}
	return agent.BuildAIsForScope(cfg, nil, storage.NewMemory(), scope, nil)
}

func registerContributor(t *testing.T, name string, tools []core.Tool) {
	t.Helper()
	agent.RegisterToolContributor(name, func(tenancy.OrgScope, []config.AgentSourceConfig, core.Scrubber) ([]core.Tool, []error) {
		return tools, nil
	})
	t.Cleanup(func() { agent.RegisterToolContributor(name, nil) })
}

// The packages register their catalog records when imported.
func TestCatalogKnowsEverySreextTool(t *testing.T) {
	for _, name := range sreextToolNames {
		if _, ok := aitools.Lookup(name); !ok {
			t.Errorf("%s is missing from the tool catalog", name)
		}
	}
	for _, id := range []string{"jira", "argo-workflows"} {
		found := false
		for _, card := range aitools.Toolsets() {
			found = found || card.ID == id
		}
		if !found {
			t.Errorf("toolset card %q is missing", id)
		}
	}
}

// Every tool the packages can build must be a catalog tool, and the set built
// here must be exactly the set this test expects: a tool added to a package
// without a catalog record or without a test update fails here.
func TestEveryBuiltToolIsCatalogued(t *testing.T) {
	built := names(enabledTools(t))
	if !slices.Equal(built, []string{"argo_workflow_analyze", "jira_fetch_issue", "jira_search"}) {
		t.Fatalf("built tools = %v; update sreextToolNames and the catalog together", built)
	}
	for _, name := range built {
		if _, ok := aitools.Lookup(name); !ok {
			t.Errorf("%s was built but is not in the catalog; the agents would fail to construct", name)
		}
	}
}

// This is the deployment-critical property: enabling the tools must not stop the
// chat and analyze agents from being constructed.
func TestAgentsStillConstructWithSreextToolsEnabled(t *testing.T) {
	scope := tenancy.NewOrgScope("acme")
	registerContributor(t, "sreext-e2e", enabledTools(t))

	bundle := buildBundle(scope)
	if bundle.Chat == nil || bundle.Analyze == nil || bundle.ToolSnapshot == nil {
		t.Fatalf("agents were not constructed with the sreext tools enabled: chat=%v analyze=%v snapshot=%v",
			bundle.Chat != nil, bundle.Analyze != nil, bundle.ToolSnapshot != nil)
	}
	snapshot := bundle.ToolSnapshot(scope)
	for _, capability := range []string{"jira", "argo_workflows"} {
		status := snapshot.Capabilities[capability]
		if !status.Configured || !status.Constructed || !status.Healthy {
			t.Errorf("capability %q = %+v; want configured, constructed and healthy", capability, status)
		}
	}
}

// Both agents must be offered the tools by the settings filter, with the real
// default settings.
func TestSettingsFilterOffersSreextToolsToChatAndAnalyze(t *testing.T) {
	scope := tenancy.NewOrgScope("acme")
	tools := enabledTools(t)
	registerContributor(t, "sreext-e2e", tools)

	bundle := buildBundle(scope)
	if bundle.ToolSettings == nil {
		t.Fatal("no tool settings manager")
	}
	snapshot := bundle.ToolSnapshot(scope)
	for _, kind := range []aitools.AgentKind{aitools.AgentChat, aitools.AgentAnalyze} {
		filtered, err := bundle.ToolSettings.Filter(scope, kind, tools, snapshot)
		if err != nil {
			t.Fatalf("%s: %v", kind, err)
		}
		if got := names(filtered); !slices.Equal(got, []string{"argo_workflow_analyze", "jira_fetch_issue", "jira_search"}) {
			t.Errorf("%s is offered %v", kind, got)
		}
	}
}

// A tool the operator has not configured must not look available.
func TestUnconfiguredSreextToolsAreNotAvailable(t *testing.T) {
	scope := tenancy.NewOrgScope("acme")
	bundle := buildBundle(scope)
	if bundle.Chat == nil || bundle.Analyze == nil {
		t.Fatal("agents must construct with no sreext tools configured")
	}
	snapshot := bundle.ToolSnapshot(scope)
	for _, name := range sreextToolNames {
		metadata, ok := aitools.Lookup(name)
		if !ok {
			t.Fatalf("%s not in catalog", name)
		}
		if got := aitools.Resolve(metadata.Requirement, snapshot, true).State; got == aitools.StateAvailable {
			t.Errorf("%s reports available although nothing is configured", name)
		}
	}
}

// Enabling only one capability must not make the other look available.
func TestCapabilitiesAreIndependent(t *testing.T) {
	scope := tenancy.NewOrgScope("acme")
	jiraOnly := jira.Tools(sreextconfig.JiraConfig{Enable: true, CloudID: "cid", SecretDir: t.TempDir()}, nil)
	registerContributor(t, "sreext-e2e", jiraOnly)

	snapshot := buildBundle(scope).ToolSnapshot(scope)
	argo, _ := aitools.Lookup("argo_workflow_analyze")
	if got := aitools.Resolve(argo.Requirement, snapshot, true).State; got == aitools.StateAvailable {
		t.Error("argo reports available although only jira is enabled")
	}
	fetch, _ := aitools.Lookup("jira_fetch_issue")
	if got := aitools.Resolve(fetch.Requirement, snapshot, true).State; got != aitools.StateAvailable {
		t.Errorf("jira reports %q although it is enabled", got)
	}
}

type unknownTool struct{}

func (unknownTool) Name() string               { return "sreext_unregistered_probe" }
func (unknownTool) Description() string        { return "a tool with no catalog record" }
func (unknownTool) ArgsSchema() map[string]any { return map[string]any{"type": "object"} }
func (unknownTool) Invoke(context.Context, json.RawMessage) (*core.ToolResult, error) {
	return &core.ToolResult{Tool: "sreext_unregistered_probe", Found: true}, nil
}

// Control for the tests above: a contributed tool with no catalog record does
// stop the agents from being constructed. This documents why every tool needs a
// catalog record and shows the checks above can fail.
func TestUncataloguedToolStopsAgentConstruction(t *testing.T) {
	scope := tenancy.NewOrgScope("acme")
	registerContributor(t, "sreext-e2e", []core.Tool{unknownTool{}})

	bundle := buildBundle(scope)
	if bundle.Chat != nil || bundle.Analyze != nil {
		t.Fatal("agents constructed although a runtime tool has no catalog record; the guard these tests rely on is gone")
	}
}
