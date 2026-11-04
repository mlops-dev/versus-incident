package platform

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"

	"github.com/VersusControl/versus-incident/pkg/core"
	"github.com/VersusControl/versus-incident/pkg/sreext/httpx"
	"github.com/VersusControl/versus-incident/pkg/sreext/textutil"
)

// Argo Workflows completes a workflow and may delete it shortly after, so a
// failure is looked up live first and then from the archive. The archive list
// carries only phase/message per entry; node detail lives on the per-uid
// archive record, so a missing live workflow costs one extra lookup.
const (
	argoMaxResponse  = 4 << 20
	argoFailedLimit  = 10  // cap failed steps so a large DAG cannot flood the model.
	argoMessageLimit = 200 // per-step message clamp.
)

// errNotFound distinguishes a clean "no such workflow" from a backend failure
// so the caller can fall back from live to archive.
var errNotFound = errors.New("workflow not found")

// argoClient reads the Argo Workflows server REST API. The server runs in
// server auth mode, carrying out requests under its own service account, so no
// client credential is attached. Only GET is issued.
type argoClient struct {
	http    *http.Client
	baseURL string
}

func newArgoClient(endpoint string, allowPrivate, insecure bool) *argoClient {
	return &argoClient{
		http:    httpx.NewClient(allowPrivate, insecure),
		baseURL: strings.TrimRight(strings.TrimSpace(endpoint), "/"),
	}
}

// workflow is the shallow projection of an Argo Workflow this tool needs. The
// full CRD is intentionally not imported: decoding only these fields keeps the
// dependency surface small and the tool read-only.
type workflow struct {
	Metadata struct {
		Name      string `json:"name"`
		Namespace string `json:"namespace"`
		UID       string `json:"uid"`
	} `json:"metadata"`
	Status struct {
		Phase   string          `json:"phase"`
		Message string          `json:"message"`
		Nodes   map[string]node `json:"nodes"`
	} `json:"status"`
}

type node struct {
	Type         string `json:"type"` // DAG | Steps | Pod | Retry | ...
	Phase        string `json:"phase"`
	Message      string `json:"message"`
	DisplayName  string `json:"displayName"`
	TemplateName string `json:"templateName"`
	FinishedAt   string `json:"finishedAt"`
}

// archivedRef is one hit from the archive list, which carries no node detail.
type archivedRef struct {
	Metadata struct {
		UID               string `json:"uid"`
		Name              string `json:"name"`
		Namespace         string `json:"namespace"`
		CreationTimestamp string `json:"creationTimestamp"`
	} `json:"metadata"`
	Status struct {
		FinishedAt string `json:"finishedAt"`
	} `json:"status"`
}

// recency orders archive hits: the finish time when the list carries it,
// otherwise the creation time. Both are RFC3339, so a lexical compare orders
// them correctly.
func (r archivedRef) recency() string {
	if r.Status.FinishedAt != "" {
		return r.Status.FinishedAt
	}
	return r.Metadata.CreationTimestamp
}

func (c *argoClient) get(ctx context.Context, path string, query url.Values, out any) error {
	endpoint := c.baseURL + path
	if len(query) > 0 {
		endpoint += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return core.NewToolError(core.ToolErrorInternal, "argo request could not be built", err)
	}
	req.Header.Set("Accept", "application/json")

	resp, err := c.http.Do(req)
	if err != nil {
		return classifyRequestError("argo read failed", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotFound {
		return errNotFound
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return core.NewToolError(core.ToolErrorBackend,
			fmt.Sprintf("argo read failed: status %d", resp.StatusCode), nil)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, argoMaxResponse+1))
	if err != nil {
		return core.NewToolError(core.ToolErrorBackend, "argo response could not be read", err)
	}
	if len(body) > argoMaxResponse {
		return core.NewToolError(core.ToolErrorBackend,
			"argo response exceeded its size bound; narrow the workflow selection", nil)
	}
	if err := json.Unmarshal(body, out); err != nil {
		return core.NewToolError(core.ToolErrorBackend, "argo response was not valid JSON", err)
	}
	return nil
}

// getLive fetches one running/recent workflow with its node tree.
func (c *argoClient) getLive(ctx context.Context, namespace, name string) (*workflow, error) {
	var wf workflow
	if err := c.get(ctx, "/api/v1/workflows/"+url.PathEscape(namespace)+"/"+url.PathEscape(name), nil, &wf); err != nil {
		return nil, err
	}
	return &wf, nil
}

// findArchived locates archived runs of the workflow with exactly this name,
// newest first. The server can only filter by name prefix, so "wf-1" also
// returns "wf-10"; the exact-name match is applied here so a similarly named
// workflow is never analyzed by mistake. The list carries no node detail; the
// caller fetches detail by uid.
func (c *argoClient) findArchived(ctx context.Context, namespace, name string) ([]archivedRef, error) {
	q := url.Values{}
	q.Set("namespace", namespace)
	q.Set("namePrefix", name)
	var page struct {
		Items []archivedRef `json:"items"`
	}
	if err := c.get(ctx, "/api/v1/archived-workflows", q, &page); err != nil {
		return nil, err
	}
	exact := make([]archivedRef, 0, len(page.Items))
	for _, item := range page.Items {
		if item.Metadata.Name == name && item.Metadata.Namespace == namespace && item.Metadata.UID != "" {
			exact = append(exact, item)
		}
	}
	sort.SliceStable(exact, func(i, j int) bool { return exact[i].recency() > exact[j].recency() })
	return exact, nil
}

// getArchived fetches one archived workflow by uid, which carries the node
// tree the list omits.
func (c *argoClient) getArchived(ctx context.Context, uid string) (*workflow, error) {
	var wf workflow
	if err := c.get(ctx, "/api/v1/archived-workflows/"+url.PathEscape(uid), nil, &wf); err != nil {
		return nil, err
	}
	return &wf, nil
}

// FailedStep is one failed leaf step of a workflow, extracted for the model.
type FailedStep struct {
	Step       string `json:"step"`
	Template   string `json:"template"`
	Phase      string `json:"phase"`
	Message    string `json:"message"`
	FinishedAt string `json:"finished_at"`
}

// failedSteps returns the failed leaf steps of a workflow, newest first,
// bounded. It filters to leaf (Pod) nodes: a parent DAG/Steps node reports
// Failed only because a child failed, so including it would double-count the
// same failure. The walk is a single pass over the node map because the failure
// set is identified by each node's own phase, not by its position in the tree.
func failedSteps(nodes map[string]node, limit int) []FailedStep {
	out := make([]FailedStep, 0)
	for _, n := range nodes {
		if n.Type != "Pod" {
			continue
		}
		if n.Phase != "Failed" && n.Phase != "Error" {
			continue
		}
		out = append(out, FailedStep{
			Step:       n.DisplayName,
			Template:   n.TemplateName,
			Phase:      n.Phase,
			Message:    textutil.TruncateUTF8(n.Message, argoMessageLimit),
			FinishedAt: n.FinishedAt,
		})
	}
	// Newest first so the most recent failure leads; FinishedAt is RFC3339, so
	// a lexical compare orders it correctly. Parallel steps often finish in the
	// same second and the node map iterates in random order, so ties break on
	// name: without it the list, and which steps survive the limit, would
	// differ between identical calls.
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.FinishedAt != b.FinishedAt {
			return a.FinishedAt > b.FinishedAt
		}
		if a.Step != b.Step {
			return a.Step < b.Step
		}
		if a.Template != b.Template {
			return a.Template < b.Template
		}
		if a.Phase != b.Phase {
			return a.Phase < b.Phase
		}
		return a.Message < b.Message
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out
}

// classifyRequestError maps a transport error to a model-safe classified error
// without echoing the destination URL.
func classifyRequestError(message string, cause error) error {
	switch {
	case errors.Is(cause, context.DeadlineExceeded):
		return core.NewToolError(core.ToolErrorTimeout, message+": timed out", cause)
	case errors.Is(cause, context.Canceled):
		return core.NewToolError(core.ToolErrorCancelled, message+": cancelled", cause)
	default:
		return core.NewToolError(core.ToolErrorBackend, message, cause)
	}
}
