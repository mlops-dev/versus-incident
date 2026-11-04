package jira

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/VersusControl/versus-incident/pkg/core"
	"github.com/VersusControl/versus-incident/pkg/sreext/secret"
)

// failingSecrets simulates an unreadable credential mount.
type failingSecrets struct{ tokenErr, cloudErr error }

func (f failingSecrets) Token() (string, error)   { return "", f.tokenErr }
func (f failingSecrets) CloudID() (string, error) { return "", f.cloudErr }

func newClientWith(t *testing.T, secrets SecretResolver, cloudID string, h http.Handler) (*Client, func()) {
	t.Helper()
	c, stop := newTestClient(t, h)
	c.secrets = secrets
	c.cloudID = cloudID
	return c, stop
}

// An upstream rotation rewrites the token file; the next request must carry the
// new value without a restart.
func TestClient_TokenIsReadOnEveryRequest(t *testing.T) {
	dir := t.TempDir()
	tokenFile := filepath.Join(dir, "access-token")
	if err := os.WriteFile(tokenFile, []byte("token-v1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var seen []string
	c, stop := newClientWith(t, secretBridge{r: secret.NewFileResolver(dir)}, "cid", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Header.Get("Authorization"))
		_ = json.NewEncoder(w).Encode(map[string]any{})
	}))
	defer stop()

	var out map[string]any
	if _, err := c.get(context.Background(), "/x", nil, &out); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tokenFile, []byte("token-v2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := c.get(context.Background(), "/x", nil, &out); err != nil {
		t.Fatal(err)
	}
	if len(seen) != 2 || seen[0] != "Bearer token-v1" || seen[1] != "Bearer token-v2" {
		t.Fatalf("Authorization headers = %q; want the rotated token on the second request", seen)
	}
}

func TestClient_CloudIDFromSecretMountWhenNotConfigured(t *testing.T) {
	dir := t.TempDir()
	for name, value := range map[string]string{"access-token": "tok", "cloud-id": "mounted-cid"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(value), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var path string
	c, stop := newClientWith(t, secretBridge{r: secret.NewFileResolver(dir)}, "", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		_ = json.NewEncoder(w).Encode(map[string]any{})
	}))
	defer stop()
	var out map[string]any
	if _, err := c.get(context.Background(), "/issue/OPS-1", nil, &out); err != nil {
		t.Fatal(err)
	}
	if want := "/ex/jira/mounted-cid/rest/api/3/issue/OPS-1"; path != want {
		t.Fatalf("path = %q; want %q", path, want)
	}
}

func TestClient_StaticCloudIDWinsOverMount(t *testing.T) {
	var path string
	// The mount's cloud id fails if consulted; a configured one must not need it.
	secrets := secretFunc{token: "t", cloudErr: errors.New("must not be read")}
	c, stop := newClientWith(t, secrets, "static-cid", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		_ = json.NewEncoder(w).Encode(map[string]any{})
	}))
	defer stop()
	var out map[string]any
	if _, err := c.get(context.Background(), "/x", nil, &out); err != nil {
		t.Fatalf("a configured cloud id must not need the mount: %v", err)
	}
	if !strings.HasPrefix(path, "/ex/jira/static-cid/") {
		t.Fatalf("path = %q; want the configured cloud id", path)
	}
}

type secretFunc struct {
	token    string
	cloudErr error
}

func (s secretFunc) Token() (string, error)   { return s.token, nil }
func (s secretFunc) CloudID() (string, error) { return "", s.cloudErr }

// A broken credential mount must produce a classified error that does not echo
// the mount path, and must not reach the network.
func TestClient_UnreadableCredentialIsClassifiedAndPathFree(t *testing.T) {
	called := false
	cause := errors.New(`secret: read key "access-token": open /mnt/secrets/jira/access-token: no such file`)
	c, stop := newClientWith(t, failingSecrets{tokenErr: cause}, "cid", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
	}))
	defer stop()
	var out map[string]any
	_, err := c.get(context.Background(), "/x", nil, &out)
	if err == nil {
		t.Fatal("want an error")
	}
	code, message := core.ClassifyToolError(err)
	if code != core.ToolErrorBackend {
		t.Fatalf("code = %q; want backend_error", code)
	}
	if strings.Contains(message, "/mnt/secrets") || strings.Contains(err.Error(), "/mnt/secrets") {
		t.Fatalf("model-facing message %q leaks the credential path", message)
	}
	if called {
		t.Fatal("a request was sent without a credential")
	}
	if !errors.Is(err, cause) {
		t.Fatal("the trusted server-side cause must stay reachable for logging")
	}
}

func TestClient_MissingCloudIDIsAnErrorNotAnEmptyPath(t *testing.T) {
	called := false
	c, stop := newClientWith(t, secretFunc{token: "t"}, "", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
	}))
	defer stop()
	var out map[string]any
	if _, err := c.get(context.Background(), "/x", nil, &out); err == nil {
		t.Fatal("want an error when no cloud id is available")
	}
	if called {
		t.Fatal("a request was sent to a path with no tenant")
	}
}

// Whatever the backend returns, nothing credential- or URL-shaped may reach the
// model-facing message.
func TestClient_ErrorMessagesCarryNoTokenOrURL(t *testing.T) {
	const token = "super-secret-token-value"
	for _, status := range []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusInternalServerError, http.StatusBadGateway} {
		c, stop := newClientWith(t, secretFunc{token: token}, "secret-cloud-id", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// A hostile or buggy backend that echoes the request back.
			http.Error(w, "Authorization: "+r.Header.Get("Authorization")+" url="+r.URL.String(), status)
		}))
		var out map[string]any
		_, err := c.get(context.Background(), "/issue/OPS-1", nil, &out)
		stop()
		if err == nil {
			t.Fatalf("status %d: want an error", status)
		}
		_, message := core.ClassifyToolError(err)
		for _, leak := range []string{token, "secret-cloud-id", "OPS-1", "http://", "https://", "127.0.0.1"} {
			if strings.Contains(message, leak) || strings.Contains(err.Error(), leak) {
				t.Fatalf("status %d: message %q leaks %q", status, message, leak)
			}
		}
	}
}

func TestClient_OnlyIssuesGET(t *testing.T) {
	var methods []string
	c, stop := newClientWith(t, secretFunc{token: "t"}, "cid", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		methods = append(methods, r.Method)
		_ = json.NewEncoder(w).Encode(map[string]any{"fields": map[string]any{}})
	}))
	defer stop()
	_, _ = FetchIssue{Client: c}.Invoke(context.Background(), json.RawMessage(`{"key":"OPS-1"}`))
	_, _ = Search{Client: c}.Invoke(context.Background(), json.RawMessage(`{"jql":"x"}`))
	if len(methods) != 2 {
		t.Fatalf("requests = %v; want one per tool call", methods)
	}
	for _, method := range methods {
		if method != http.MethodGet {
			t.Fatalf("issued %s; the Jira tools must be read-only", method)
		}
	}
}

func TestClient_InvalidJSONBodyIsAClassifiedError(t *testing.T) {
	c, stop := newClientWith(t, secretFunc{token: "t"}, "cid", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("<html>gateway error</html>"))
	}))
	defer stop()
	var out map[string]any
	_, err := c.get(context.Background(), "/x", nil, &out)
	if err == nil {
		t.Fatal("want an error")
	}
	if code, _ := core.ClassifyToolError(err); code != core.ToolErrorBackend {
		t.Fatalf("code = %q; want backend_error", code)
	}
}

func TestClient_CancelledContextIsClassifiedAsCancelled(t *testing.T) {
	c, stop := newClientWith(t, secretFunc{token: "t"}, "cid", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer stop()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var out map[string]any
	_, err := c.get(ctx, "/x", nil, &out)
	if err == nil {
		t.Fatal("want an error")
	}
	if code, _ := core.ClassifyToolError(err); code != core.ToolErrorCancelled {
		t.Fatalf("code = %q; want cancelled", code)
	}
}
