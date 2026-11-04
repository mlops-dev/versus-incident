package jira

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// staticSecrets is a test resolver with fixed values.
type staticSecrets struct{ token, cloud string }

func (s staticSecrets) Token() (string, error)   { return s.token, nil }
func (s staticSecrets) CloudID() (string, error) { return s.cloud, nil }

// upperScrubber is a visible stand-in for the redactor so a test can assert the
// scrubber is applied on the way out.
type upperScrubber struct{}

func (upperScrubber) Scrub(s string) string { return strings.ToUpper(s) }

// newTestClient points a Jira client at a fake server. The gateway origin and
// cloud-id path are fixed by the client, so the fake must mirror that path
// shape. allowPrivate is required because the test server listens on loopback.
func newTestClient(t *testing.T, h http.Handler) (*Client, func()) {
	t.Helper()
	srv := httptest.NewServer(h)
	// The client builds requests against the fixed Jira gateway origin; a
	// host-rewriting transport redirects them to the test server so the unit
	// test exercises the tool logic without the real host or egress policy.
	c := &Client{
		http:    &http.Client{Transport: rewriteHost{to: srv.URL, base: srv.Client().Transport}},
		secrets: staticSecrets{token: "tok", cloud: "cid"},
		cloudID: "cid",
	}
	return c, srv.Close
}

// rewriteHost sends every request to the test server regardless of the fixed
// gateway origin the client builds, so the egress policy and real host are not
// involved in a unit test.
type rewriteHost struct {
	to   string
	base http.RoundTripper
}

func (r rewriteHost) RoundTrip(req *http.Request) (*http.Response, error) {
	target, _ := url.Parse(r.to)
	req.URL.Scheme = target.Scheme
	req.URL.Host = target.Host
	rt := r.base
	if rt == nil {
		rt = http.DefaultTransport
	}
	return rt.RoundTrip(req)
}

func TestFetchIssue_NormalizesBoundsCommentsAndSurfacesImages(t *testing.T) {
	issue := map[string]any{
		"key": "OPS-1",
		"fields": map[string]any{
			"summary": "disk full",
			"description": map[string]any{
				"type":    "doc",
				"content": []any{map[string]any{"type": "paragraph", "content": []any{map[string]any{"type": "text", "text": "node down"}}}},
			},
			"status":   map[string]any{"name": "Open"},
			"reporter": map[string]any{"displayName": "alice"},
			"comment": map[string]any{"comments": []any{
				commentJSON("c1"), commentJSON("c2"), commentJSON("c3"),
			}},
			"attachment": []any{
				map[string]any{"filename": "err.png", "mimeType": "image/png", "content": "https://api.atlassian.com/x/err.png", "size": 10},
				map[string]any{"filename": "log.txt", "mimeType": "text/plain", "content": "https://api.atlassian.com/x/log.txt", "size": 5},
			},
		},
	}
	c, stop := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.URL.Path, "/issue/OPS-1") {
			t.Errorf("unexpected path %q", r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer tok" {
			t.Errorf("missing bearer auth")
		}
		_ = json.NewEncoder(w).Encode(issue)
	}))
	defer stop()

	tool := FetchIssue{Client: c, Scrubber: upperScrubber{}, MaxComments: 2}
	res, err := tool.Invoke(context.Background(), json.RawMessage(`{"key":"OPS-1"}`))
	if err != nil {
		t.Fatal(err)
	}
	if !res.Found {
		t.Fatal("expected found")
	}
	// Scrubber applied to free text.
	if got := res.Data["summary"]; got != "DISK FULL" {
		t.Errorf("summary = %v; want scrubbed", got)
	}
	if got := res.Data["description_text"]; got != "NODE DOWN" {
		t.Errorf("description = %v; want scrubbed flattened text", got)
	}
	// Comments bounded to the most recent MaxComments.
	comments, _ := res.Data["comments"].([]map[string]any)
	if len(comments) != 2 {
		t.Fatalf("comments = %d; want 2 (bounded)", len(comments))
	}
	// Only the image attachment is surfaced, not the text file.
	images, _ := res.Data["image_attachments"].([]ImageRef)
	if len(images) != 1 || images[0].Filename != "err.png" {
		t.Fatalf("images = %+v; want only err.png", images)
	}
}

func commentJSON(id string) map[string]any {
	return map[string]any{
		"author":  map[string]any{"displayName": "bob"},
		"created": "2026-01-01",
		"body": map[string]any{
			"type":    "doc",
			"content": []any{map[string]any{"type": "paragraph", "content": []any{map[string]any{"type": "text", "text": id}}}},
		},
	}
}

func TestFetchIssue_MissingKeyIsCleanMiss(t *testing.T) {
	c, stop := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer stop()
	tool := FetchIssue{Client: c}
	res, err := tool.Invoke(context.Background(), json.RawMessage(`{"key":"NOPE-9"}`))
	if err != nil {
		t.Fatalf("404 must not be an error: %v", err)
	}
	if res.Found {
		t.Fatal("missing key must be found=false")
	}
}

func TestFetchIssue_RequiresKey(t *testing.T) {
	tool := FetchIssue{Client: &Client{}}
	if _, err := tool.Invoke(context.Background(), json.RawMessage(`{}`)); err == nil {
		t.Fatal("empty key must error")
	}
}

func TestFetchIssue_OversizeResponseIsBoundedError(t *testing.T) {
	// A body past the size cap must surface as a clear bounded error, not as an
	// opaque JSON-parse failure from a truncated document.
	huge := strings.Repeat("x", maxResponse+16)
	c, stop := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(huge))
	}))
	defer stop()
	tool := FetchIssue{Client: c}
	_, err := tool.Invoke(context.Background(), json.RawMessage(`{"key":"OPS-1"}`))
	if err == nil {
		t.Fatal("oversize response must error")
	}
	if !strings.Contains(err.Error(), "size bound") {
		t.Fatalf("error %q should name the size bound, not a parse failure", err)
	}
}

func TestSearch_ScopesJQLToConfiguredProject(t *testing.T) {
	var sawJQL string
	c, stop := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawJQL = r.URL.Query().Get("jql")
		_ = json.NewEncoder(w).Encode(map[string]any{"total": 0, "issues": []any{}})
	}))
	defer stop()

	tool := Search{Client: c, ProjectScope: "OPS"}
	_, err := tool.Invoke(context.Background(), json.RawMessage(`{"jql":"status = Open OR status = Reopened"}`))
	if err != nil {
		t.Fatal(err)
	}
	// The model's query must be parenthesized and fenced inside the operator
	// project scope so it cannot range outside it.
	want := "project = OPS AND (status = Open OR status = Reopened)"
	if sawJQL != want {
		t.Fatalf("scoped jql = %q; want %q", sawJQL, want)
	}
}

func TestSearch_ClampsMaxResults(t *testing.T) {
	var sawMax string
	c, stop := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawMax = r.URL.Query().Get("maxResults")
		_ = json.NewEncoder(w).Encode(map[string]any{"total": 0, "issues": []any{}})
	}))
	defer stop()
	tool := Search{Client: c}
	if _, err := tool.Invoke(context.Background(), json.RawMessage(`{"jql":"x","max_results":9999}`)); err != nil {
		t.Fatal(err)
	}
	if sawMax != "100" {
		t.Fatalf("maxResults = %q; want clamped 100", sawMax)
	}
}

func TestSearch_RequiresJQL(t *testing.T) {
	tool := Search{Client: &Client{}}
	if _, err := tool.Invoke(context.Background(), json.RawMessage(`{"jql":"  "}`)); err == nil {
		t.Fatal("blank jql must error")
	}
}

func TestTools_UnconfiguredClientIsUnavailable(t *testing.T) {
	if res, _ := (FetchIssue{}).Invoke(context.Background(), nil); res.IsAvailable() {
		t.Error("nil client fetch must be unavailable")
	}
	if res, _ := (Search{}).Invoke(context.Background(), nil); res.IsAvailable() {
		t.Error("nil client search must be unavailable")
	}
}
