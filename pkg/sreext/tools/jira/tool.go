package jira

import (
	"context"
	"encoding/json"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/VersusControl/versus-incident/pkg/core"
)

// Bounds keep a single tool result from flooding the model context. Comments
// and search hits are the two unbounded dimensions of a Jira response.
const (
	defaultMaxComments = 20
	defaultSearchLimit = 20
	maxSearchLimit     = 100
)

// issueKeyPattern matches a Jira issue key (project key, hyphen, number) or a
// numeric issue id. The key is placed in a URL path, so it is validated rather
// than relying on escaping alone.
var issueKeyPattern = regexp.MustCompile(`^(?:[A-Za-z][A-Za-z0-9_]*-[0-9]+|[0-9]+)$`)

// issueFields is the fixed set of fields fetched for one issue. The diagnostic
// value of an issue comes from a stable subset, so the set is a code constant
// rather than configuration.
const issueFields = "summary,description,status,created,updated,reporter,comment,attachment"

// searchFields keeps the search response lightweight: a hit is a pointer the
// model follows with jira_fetch_issue, not a full issue.
const searchFields = "summary,status,updated,reporter"

// scrubber narrows core.Scrubber to the single method the tools use, so a nil
// scrubber (unconfigured) degrades to a no-op.
type scrubber interface {
	Scrub(string) string
}

func scrub(s scrubber, v string) string {
	if s == nil {
		return v
	}
	return s.Scrub(v)
}

// --- jira_fetch_issue -------------------------------------------------------

// FetchIssue fetches one issue in full (text plus image attachment references)
// so the model can read a specific ticket referenced in an incident.
type FetchIssue struct {
	Client      *Client
	Scrubber    scrubber
	MaxComments int
}

func (FetchIssue) Name() string        { return fetchIssueName }
func (FetchIssue) DisplayName() string { return "Fetching Jira issue" }

// AvailabilityCapability reports the constructed Jira capability so the tool
// is shown as available only when Jira is actually configured.
func (FetchIssue) AvailabilityCapability() (string, string, int) { return capability, "", 1 }

func (FetchIssue) Description() string {
	return "Fetch one Jira issue by key, returning its summary, description, status, recent comments, and image attachment references. Read-only: it never modifies Jira."
}

func (FetchIssue) ArgsSchema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"key": map[string]any{
				"type":        "string",
				"description": "The Jira issue key, e.g. \"OPS-123\".",
			},
		},
		"required":             []string{"key"},
		"additionalProperties": false,
	}
}

type fetchArgs struct {
	Key string `json:"key"`
}

func (f FetchIssue) Invoke(ctx context.Context, raw json.RawMessage) (*core.ToolResult, error) {
	if f.Client == nil {
		return core.UnavailableToolResult(f.Name(), "jira is not configured"), nil
	}
	var args fetchArgs
	if len(raw) != 0 && string(raw) != "null" {
		if err := json.Unmarshal(raw, &args); err != nil {
			return nil, core.NewToolError(core.ToolErrorInvalidArguments, "arguments must be valid JSON", err)
		}
	}
	args.Key = strings.TrimSpace(args.Key)
	if args.Key == "" {
		return nil, core.NewToolError(core.ToolErrorInvalidArguments, "key is required", nil)
	}
	if !issueKeyPattern.MatchString(args.Key) {
		return nil, core.NewToolError(core.ToolErrorInvalidArguments, "key must be a Jira issue key such as OPS-123 or a numeric issue id", nil)
	}

	q := url.Values{}
	q.Set("fields", issueFields)
	var resp issueResponse
	found, err := f.Client.get(ctx, "/issue/"+url.PathEscape(args.Key), q, &resp)
	if err != nil {
		return nil, err
	}
	if !found {
		// A non-existent key is a clean miss, not a backend failure: return
		// found=false so the model does not retry a key that cannot resolve.
		return &core.ToolResult{Tool: f.Name(), Found: false, Data: map[string]any{"key": args.Key}}, nil
	}

	limit := f.MaxComments
	if limit <= 0 {
		limit = defaultMaxComments
	}
	issue := normalizeIssue(resp, args.Key, limit, f.Scrubber)
	return &core.ToolResult{Tool: f.Name(), Found: true, Data: issue}, nil
}

// --- jira_search ------------------------------------------------------------

// Search runs a JQL query and returns lightweight hits. It delegates time,
// status, and field filtering to Jira through JQL so the tool does not
// reimplement search over a mirrored copy of the data.
type Search struct {
	Client       *Client
	Scrubber     scrubber
	ProjectScope string
}

func (Search) Name() string        { return searchName }
func (Search) DisplayName() string { return "Searching Jira" }

// AvailabilityCapability reports the constructed Jira capability; see FetchIssue.
func (Search) AvailabilityCapability() (string, string, int) { return capability, "", 1 }

func (Search) Description() string {
	return "Search Jira issues with a JQL query (e.g. \"status = Open AND updated >= -24h\"), returning lightweight hits (key, summary, status). Follow a hit with jira_fetch_issue for detail. Read-only."
}

func (Search) ArgsSchema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"jql": map[string]any{
				"type":        "string",
				"description": "A JQL query. Time and status filters belong here, e.g. \"updated >= -24h AND status = Open\".",
			},
			"max_results": map[string]any{
				"type":        "integer",
				"description": "Cap the number of hits. Default 20, max 100.",
				"minimum":     1,
				"maximum":     maxSearchLimit,
			},
		},
		"required":             []string{"jql"},
		"additionalProperties": false,
	}
}

type searchArgs struct {
	JQL        string `json:"jql"`
	MaxResults int    `json:"max_results"`
}

func (s Search) Invoke(ctx context.Context, raw json.RawMessage) (*core.ToolResult, error) {
	if s.Client == nil {
		return core.UnavailableToolResult(s.Name(), "jira is not configured"), nil
	}
	var args searchArgs
	if len(raw) != 0 && string(raw) != "null" {
		if err := json.Unmarshal(raw, &args); err != nil {
			return nil, core.NewToolError(core.ToolErrorInvalidArguments, "arguments must be valid JSON", err)
		}
	}
	args.JQL = strings.TrimSpace(args.JQL)
	if args.JQL == "" {
		return nil, core.NewToolError(core.ToolErrorInvalidArguments, "jql is required", nil)
	}
	limit := args.MaxResults
	if limit <= 0 {
		limit = defaultSearchLimit
	}
	if limit > maxSearchLimit {
		limit = maxSearchLimit
	}

	q := url.Values{}
	q.Set("jql", s.scopedJQL(args.JQL))
	q.Set("maxResults", strconv.Itoa(limit))
	q.Set("fields", searchFields)

	var resp searchResponse
	found, err := s.Client.get(ctx, "/search", q, &resp)
	if err != nil {
		return nil, err
	}
	if !found {
		return &core.ToolResult{Tool: s.Name(), Found: false}, nil
	}

	hits := make([]map[string]any, 0, len(resp.Issues))
	for _, issue := range resp.Issues {
		hits = append(hits, map[string]any{
			"key":     issue.Key,
			"summary": scrub(s.Scrubber, issue.Fields.Summary),
			"status":  issue.Fields.Status.Name,
			"updated": issue.Fields.Updated,
		})
	}
	return &core.ToolResult{
		Tool:  s.Name(),
		Found: len(hits) > 0,
		Data:  map[string]any{"total": resp.Total, "issues": hits},
	}, nil
}

// scopedJQL wraps the model-supplied query in the operator-approved project
// scope so a search cannot read issues outside that project. The model's query
// is parenthesized so its own boolean structure cannot break out of the
// conjunction (an unbalanced parenthesis is a Jira parse error, not a silent
// widening). A blank scope leaves the query unchanged.
//
// The guarantee is bounded to the project: the project conjunction always
// holds, but ordering and other trailing clauses the model supplies are left
// to the model, since they do not widen which project is read.
func (s Search) scopedJQL(jql string) string {
	scope := strings.TrimSpace(s.ProjectScope)
	if scope == "" {
		return jql
	}
	return "project = " + scope + " AND (" + jql + ")"
}
