package platform

import (
	"github.com/VersusControl/versus-incident/pkg/agent"
	"github.com/VersusControl/versus-incident/pkg/config"
	"github.com/VersusControl/versus-incident/pkg/core"
	sreextconfig "github.com/VersusControl/versus-incident/pkg/sreext/config"
	"github.com/VersusControl/versus-incident/pkg/tenancy"
)

// init wires the platform tools into the agent's runtime tool set. Each tool is
// gated by its own configuration block, so the set grows by enabling a block
// rather than by editing this registration.
func init() {
	agent.RegisterToolContributor("platform", contribute)
}

// loadConfig is the settings source; tests replace it.
var loadConfig = sreextconfig.Load

// contribute builds whichever platform tools are enabled. An absent or disabled
// block contributes nothing, so a deployment that configures none runs exactly
// as before. A configuration error is surfaced once rather than per tool.
func contribute(_ tenancy.OrgScope, _ []config.AgentSourceConfig, _ core.Scrubber) ([]core.Tool, []error) {
	root, err := loadConfig()
	if err != nil {
		return nil, []error{err}
	}
	return Tools(root), nil
}

// Tools builds the platform tools for the enabled blocks of a configuration.
func Tools(root sreextconfig.Root) []core.Tool {
	var tools []core.Tool
	if argo := root.Argo; argo.Enable {
		// The Argo Workflows server is reached in-cluster, so private-address
		// access is always permitted for it; it is not an operator variation.
		client := newArgoClient(argo.Endpoint, true, argo.InsecureSkipVerify)
		tools = append(tools, ArgoWorkflowAnalyze{Client: client})
	}
	return tools
}
