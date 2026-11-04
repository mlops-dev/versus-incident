package jira

import (
	"github.com/VersusControl/versus-incident/pkg/agent"
	"github.com/VersusControl/versus-incident/pkg/config"
	"github.com/VersusControl/versus-incident/pkg/core"
	sreextconfig "github.com/VersusControl/versus-incident/pkg/sreext/config"
	"github.com/VersusControl/versus-incident/pkg/sreext/secret"
	"github.com/VersusControl/versus-incident/pkg/tenancy"
)

// init wires the Jira tools into the agent's runtime tool set. A blank import
// of this package in the binary is all that activates them; whether they
// actually appear depends on configuration.
func init() {
	agent.RegisterToolContributor("jira", contribute)
}

// loadConfig is the settings source; tests replace it.
var loadConfig = sreextconfig.Load

// contribute builds the read-only Jira tools from configuration. It yields no
// tools when Jira is not enabled, so an unconfigured deployment runs exactly as
// before. A configuration error is surfaced so a misconfiguration is visible in
// the logs rather than silently dropping the tools.
func contribute(_ tenancy.OrgScope, _ []config.AgentSourceConfig, scrubber core.Scrubber) ([]core.Tool, []error) {
	root, err := loadConfig()
	if err != nil {
		return nil, []error{err}
	}
	return Tools(root.Jira, scrubber), nil
}

// Tools builds the Jira tools for one configuration block, or none when the
// block is disabled.
func Tools(cfg sreextconfig.JiraConfig, scrubber core.Scrubber) []core.Tool {
	if !cfg.Enable {
		return nil
	}
	resolver := secretBridge{r: secret.NewFileResolver(cfg.SecretDir)}
	client := NewClient(resolver, cfg.CloudID, cfg.AllowPrivate, cfg.InsecureSkipVerify)
	return []core.Tool{
		FetchIssue{Client: client, Scrubber: scrubber, MaxComments: cfg.MaxComments},
		Search{Client: client, Scrubber: scrubber, ProjectScope: cfg.ProjectScope},
	}
}

// secretBridge adapts the generic file-mount resolver to the credential names
// Jira uses, reading the rotating token on every call and caching the
// immutable cloud id.
type secretBridge struct {
	r *secret.FileResolver
}

func (b secretBridge) Token() (string, error)   { return b.r.Read("access-token") }
func (b secretBridge) CloudID() (string, error) { return b.r.ReadOnce("cloud-id") }
