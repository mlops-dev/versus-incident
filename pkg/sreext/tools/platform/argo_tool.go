package platform

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strings"

	"github.com/VersusControl/versus-incident/pkg/core"
)

// ArgoWorkflowAnalyze reports why an Argo Workflow failed by returning its
// phase and the failed steps within it. It fills the gap that the core agent
// understands Argo Rollouts but not Workflows.
type ArgoWorkflowAnalyze struct {
	Client *argoClient
}

func (ArgoWorkflowAnalyze) Name() string        { return argoWorkflowAnalyzeName }
func (ArgoWorkflowAnalyze) DisplayName() string { return "Analyzing Argo Workflow" }

// AvailabilityCapability reports the constructed Argo capability so the tool is
// shown as available only when an Argo server is configured.
func (ArgoWorkflowAnalyze) AvailabilityCapability() (string, string, int) {
	return argoCapability, "", 1
}

func (ArgoWorkflowAnalyze) Description() string {
	return "Inspect an Argo Workflow by namespace and name to find its phase and which steps failed and why. Looks up the live workflow, falling back to the archive if it has already been deleted. Read-only."
}

func (ArgoWorkflowAnalyze) ArgsSchema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"namespace": map[string]any{
				"type":        "string",
				"description": "The Kubernetes namespace the workflow runs in, e.g. \"argo\".",
			},
			"name": map[string]any{
				"type":        "string",
				"description": "The workflow name. Required to identify a specific workflow.",
			},
		},
		"required":             []string{"namespace", "name"},
		"additionalProperties": false,
	}
}

// Both values come from the model and are placed in a URL path, so they are
// held to the shapes Kubernetes itself enforces (DNS-1123 label for a namespace,
// DNS-1123 subdomain for a resource name) instead of relying on escaping alone.
var (
	namespacePattern    = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)
	resourceNamePattern = regexp.MustCompile(`^[a-z0-9]([-a-z0-9.]*[a-z0-9])?$`)
)

func validNamespace(s string) bool    { return len(s) <= 63 && namespacePattern.MatchString(s) }
func validResourceName(s string) bool { return len(s) <= 253 && resourceNamePattern.MatchString(s) }

type argoArgs struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
}

// Invoke looks up the workflow live first; when it has already been deleted the
// archive is consulted by name and the most recent failed match is detailed by
// uid. The common case (a just-finished workflow still within the pod-GC
// window) is one call; only a deleted workflow costs the extra archive lookup.
func (t ArgoWorkflowAnalyze) Invoke(ctx context.Context, raw json.RawMessage) (*core.ToolResult, error) {
	if t.Client == nil {
		return core.UnavailableToolResult(t.Name(), "argo workflows is not configured"), nil
	}
	var args argoArgs
	if len(raw) != 0 && string(raw) != "null" {
		if err := json.Unmarshal(raw, &args); err != nil {
			return nil, core.NewToolError(core.ToolErrorInvalidArguments, "arguments must be valid JSON", err)
		}
	}
	args.Namespace = strings.TrimSpace(args.Namespace)
	args.Name = strings.TrimSpace(args.Name)
	if args.Namespace == "" || args.Name == "" {
		return nil, core.NewToolError(core.ToolErrorInvalidArguments, "namespace and name are required", nil)
	}
	if !validNamespace(args.Namespace) {
		return nil, core.NewToolError(core.ToolErrorInvalidArguments, "namespace must be a valid Kubernetes namespace name", nil)
	}
	if !validResourceName(args.Name) {
		return nil, core.NewToolError(core.ToolErrorInvalidArguments, "name must be a valid Kubernetes resource name", nil)
	}

	wf, source, err := t.resolve(ctx, args.Namespace, args.Name)
	if err != nil {
		return nil, err
	}
	if wf == nil {
		return &core.ToolResult{Tool: t.Name(), Found: false, Data: map[string]any{
			"namespace": args.Namespace, "name": args.Name,
		}}, nil
	}

	return &core.ToolResult{Tool: t.Name(), Found: true, Data: map[string]any{
		"namespace":    wf.Metadata.Namespace,
		"name":         wf.Metadata.Name,
		"phase":        wf.Status.Phase,
		"message":      wf.Status.Message,
		"source":       source, // "live" or "archive"
		"failed_steps": failedSteps(wf.Status.Nodes, argoFailedLimit),
	}}, nil
}

// resolve returns the workflow and where it was found. A live miss falls back
// to the archive, where the most recent run with exactly this name is detailed
// by uid. Only a not-found live result falls back: any other live failure is
// returned, so a server error is never reported as "no such workflow".
func (t ArgoWorkflowAnalyze) resolve(ctx context.Context, namespace, name string) (*workflow, string, error) {
	wf, err := t.Client.getLive(ctx, namespace, name)
	if err == nil {
		return wf, "live", nil
	}
	if !errors.Is(err, errNotFound) {
		return nil, "", err
	}

	// The live workflow is gone; its final state survives in the archive.
	refs, err := t.Client.findArchived(ctx, namespace, name)
	if err != nil {
		if errors.Is(err, errNotFound) {
			return nil, "", nil
		}
		return nil, "", err
	}
	if len(refs) == 0 {
		return nil, "", nil
	}
	archived, err := t.Client.getArchived(ctx, refs[0].Metadata.UID)
	if err != nil {
		if errors.Is(err, errNotFound) {
			return nil, "", nil
		}
		return nil, "", err
	}
	return archived, "archive", nil
}
