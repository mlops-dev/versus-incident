package jira

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/VersusControl/versus-incident/pkg/core"
	"github.com/VersusControl/versus-incident/pkg/sreext/httpx"
)

// Jira Cloud serves every tenant under one gateway host, addressing a tenant by
// its cloud id in the path. The access token is a Bearer credential.
const (
	jiraGatewayOrigin = "https://api.atlassian.com"
	jiraAPIPath       = "/ex/jira/%s/rest/api/3"

	maxResponse = 4 << 20 // 4 MiB: a single issue with its comments stays well under this.
)

// SecretResolver supplies the Jira credential. The access token is read on
// every call so an upstream rotation is absorbed without a restart; the cloud
// id does not rotate and may be cached by the implementation.
type SecretResolver interface {
	Token() (string, error)
	CloudID() (string, error)
}

// Client is the read-only Jira Cloud REST client shared by both tools. It
// issues only GET requests; there is deliberately no method that writes to
// Jira.
type Client struct {
	http    *http.Client
	secrets SecretResolver
	// cloudID, when set at construction from static configuration, overrides
	// the resolver's cloud id. Blank falls back to the resolver.
	cloudID string
}

// NewClient builds a Jira client whose transport refuses redirects and
// validates every destination address, so a malicious or misconfigured
// endpoint cannot be used to reach an internal address. allowPrivate and
// insecure are opened only for an in-cluster proxy deployment.
func NewClient(secrets SecretResolver, cloudID string, allowPrivate, insecure bool) *Client {
	return &Client{
		http:    httpx.NewClient(allowPrivate, insecure),
		secrets: secrets,
		cloudID: strings.TrimSpace(cloudID),
	}
}

// base resolves the per-tenant API base URL, reading the cloud id from static
// config when present or from the secret mount otherwise.
func (c *Client) base() (string, error) {
	id := c.cloudID
	if id == "" {
		resolved, err := c.secrets.CloudID()
		if err != nil {
			return "", err
		}
		id = resolved
	}
	if id == "" {
		return "", fmt.Errorf("jira: cloud id is not configured")
	}
	return jiraGatewayOrigin + fmt.Sprintf(jiraAPIPath, id), nil
}

// get issues a read-only GET to a tenant API path and decodes a JSON body into
// out. A 404 is reported through found=false so a caller can distinguish a
// clean miss from a backend failure. The returned error is model-safe and
// never carries the token or full URL.
func (c *Client) get(ctx context.Context, path string, query url.Values, out any) (found bool, err error) {
	base, err := c.base()
	if err != nil {
		return false, core.NewToolError(core.ToolErrorBackend, "jira is not configured", err)
	}
	token, err := c.secrets.Token()
	if err != nil {
		return false, core.NewToolError(core.ToolErrorBackend, "jira credential is unavailable", err)
	}

	endpoint := base + path
	if len(query) > 0 {
		endpoint += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return false, core.NewToolError(core.ToolErrorInternal, "jira request could not be built", err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")

	resp, err := c.http.Do(req)
	if err != nil {
		return false, classifyRequestError("jira read failed", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotFound {
		return false, nil
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return false, core.NewToolError(core.ToolErrorBackend,
			fmt.Sprintf("jira read failed: status %d", resp.StatusCode), nil)
	}

	// Read one byte past the cap so an oversize body is detected as such
	// rather than silently truncated into invalid JSON: a truncated document
	// would fail to parse and surface as an opaque backend error, hiding the
	// real cause (the issue is too large) from the model.
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
	if err != nil {
		return false, core.NewToolError(core.ToolErrorBackend, "jira response could not be read", err)
	}
	if len(body) > maxResponse {
		return false, core.NewToolError(core.ToolErrorBackend,
			"jira response exceeded its size bound; narrow the request (fewer comments or a more specific query)", nil)
	}
	if err := json.Unmarshal(body, out); err != nil {
		return false, core.NewToolError(core.ToolErrorBackend, "jira response was not valid JSON", err)
	}
	return true, nil
}

// classifyRequestError maps a transport error to a model-safe classified error
// without echoing the destination URL or credential.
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
