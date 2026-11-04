package jira

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/VersusControl/versus-incident/pkg/core"
	sreextconfig "github.com/VersusControl/versus-incident/pkg/sreext/config"
	"github.com/VersusControl/versus-incident/pkg/tenancy"
)

// Characters that are meaningful in a URL must survive in the JQL value rather
// than splitting the query string into extra parameters.
func TestSearch_JQLWithURLMetacharactersArrivesIntact(t *testing.T) {
	const jql = `summary ~ "a&b=c" AND text ~ "100%#x +y" ORDER BY created DESC`
	var got string
	var extra []string
	c, stop := newClientWith(t, secretFunc{token: "t"}, "cid", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.URL.Query().Get("jql")
		for key := range r.URL.Query() {
			if key != "jql" && key != "maxResults" && key != "fields" {
				extra = append(extra, key)
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"total": 0, "issues": []any{}})
	}))
	defer stop()
	if _, err := (Search{Client: c}).Invoke(context.Background(), mustJSON(map[string]any{"jql": jql})); err != nil {
		t.Fatal(err)
	}
	if got != jql {
		t.Fatalf("jql = %q; want %q", got, jql)
	}
	if len(extra) != 0 {
		t.Fatalf("the JQL leaked into extra query parameters: %v", extra)
	}
}

func TestSearch_BlankScopeLeavesJQLUnchanged(t *testing.T) {
	for _, scope := range []string{"", "   "} {
		if got := (Search{ProjectScope: scope}).scopedJQL("status = Open"); got != "status = Open" {
			t.Fatalf("scope %q: jql = %q; want it unchanged", scope, got)
		}
	}
}

// The project conjunction must stay outermost even when the model's own query
// has top-level OR.
func TestSearch_ScopeWrapsTopLevelOR(t *testing.T) {
	got := (Search{ProjectScope: "OPS"}).scopedJQL("a = 1 OR b = 2")
	if got != "project = OPS AND (a = 1 OR b = 2)" {
		t.Fatalf("scoped = %q", got)
	}
}

func TestSearch_NonPositiveMaxResultsUsesDefault(t *testing.T) {
	for _, requested := range []int{-5, 0} {
		var seen string
		c, stop := newClientWith(t, secretFunc{token: "t"}, "cid", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			seen = r.URL.Query().Get("maxResults")
			_ = json.NewEncoder(w).Encode(map[string]any{"total": 0, "issues": []any{}})
		}))
		_, err := (Search{Client: c}).Invoke(context.Background(), mustJSON(map[string]any{"jql": "x", "max_results": requested}))
		stop()
		if err != nil {
			t.Fatal(err)
		}
		if seen != "20" {
			t.Fatalf("max_results=%d: maxResults = %q; want the default 20", requested, seen)
		}
	}
}

func TestSearch_InvalidArgumentsAreClassified(t *testing.T) {
	for _, raw := range []string{`{"jql": 5}`, `[]`, `"text"`, `{"jql":"x","max_results":"many"}`} {
		_, err := (Search{Client: &Client{}}).Invoke(context.Background(), json.RawMessage(raw))
		if err == nil {
			t.Fatalf("%s: want an error", raw)
		}
		if code, _ := core.ClassifyToolError(err); code != core.ToolErrorInvalidArguments {
			t.Fatalf("%s: code = %q; want invalid_arguments", raw, code)
		}
	}
}

func TestFetchIssue_NullAndEmptyArgumentsAreInvalid(t *testing.T) {
	for _, raw := range []json.RawMessage{nil, json.RawMessage(`null`), json.RawMessage(`{}`), json.RawMessage(`{"key":"   "}`)} {
		_, err := (FetchIssue{Client: &Client{}}).Invoke(context.Background(), raw)
		if err == nil {
			t.Fatalf("%q: want an error", raw)
		}
		if code, _ := core.ClassifyToolError(err); code != core.ToolErrorInvalidArguments {
			t.Fatalf("%q: code = %q; want invalid_arguments", raw, code)
		}
	}
}

// A key is model-supplied and ends up in a URL path. Anything that is not an
// issue key or numeric id is rejected before a request is made, which also
// covers dot segments that path escaping alone would pass through.
func TestFetchIssue_RejectsKeysThatAreNotIssueKeys(t *testing.T) {
	requested := false
	c, stop := newClientWith(t, secretFunc{token: "t"}, "cid", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requested = true
		w.WriteHeader(http.StatusNotFound)
	}))
	defer stop()
	for _, key := range []string{"..", ".", "../../myself", "OPS-1/../../../x", "OPS-1?expand=names", "OPS-1#frag", "OPS-1 ", "OPS 1", "OPS-", "-1", "OPS-1-2", "OPS--1", "1OPS-1", "OPS-1\nX", "OPS\n-1", "한글-1", "OPS-１"} {
		requested = false
		_, err := (FetchIssue{Client: c}).Invoke(context.Background(), mustJSON(map[string]any{"key": key}))
		if key == "OPS-1 " {
			// Surrounding whitespace is trimmed, so this one is a valid key.
			continue
		}
		if err == nil {
			t.Errorf("key %q was accepted", key)
			continue
		}
		if code, _ := core.ClassifyToolError(err); code != core.ToolErrorInvalidArguments {
			t.Errorf("key %q: code = %q; want invalid_arguments", key, code)
		}
		if requested {
			t.Errorf("key %q: a request was sent for an invalid key", key)
		}
	}
}

func TestFetchIssue_AcceptsIssueKeysAndNumericIDs(t *testing.T) {
	var path string
	c, stop := newClientWith(t, secretFunc{token: "t"}, "cid", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.EscapedPath()
		w.WriteHeader(http.StatusNotFound)
	}))
	defer stop()
	for _, key := range []string{"OPS-1", "SIM_OPS-12345", "ops-7", "A1-9", "10042", "  OPS-1  "} {
		path = ""
		if _, err := (FetchIssue{Client: c}).Invoke(context.Background(), mustJSON(map[string]any{"key": key})); err != nil {
			t.Errorf("key %q: %v", key, err)
			continue
		}
		if want := "/ex/jira/cid/rest/api/3/issue/" + strings.TrimSpace(key); path != want {
			t.Errorf("key %q: path = %q; want %q", key, path, want)
		}
	}
}

func TestNormalizeIssue_EmptyAndMissingFields(t *testing.T) {
	data := normalizeIssue(issueResponse{}, "OPS-1", 20, nil)
	if data["description_text"] != "" || data["summary"] != "" {
		t.Fatalf("missing text fields should be empty strings: %+v", data)
	}
	// The model sees JSON; empty collections must be [] rather than null.
	encoded, err := json.Marshal(data)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"comments":[]`, `"image_attachments":[]`} {
		if !strings.Contains(string(encoded), want) {
			t.Fatalf("encoded = %s; want %s", encoded, want)
		}
	}
}

func TestNormalizeIssue_CommentsUnderTheLimitKeepOrder(t *testing.T) {
	resp := issueResponse{}
	resp.Fields.Comment.Comments = []commentT{{Created: "1"}, {Created: "2"}, {Created: "3"}}
	data := normalizeIssue(resp, "OPS-1", 20, nil)
	comments := data["comments"].([]map[string]any)
	if len(comments) != 3 || comments[0]["created"] != "1" || comments[2]["created"] != "3" {
		t.Fatalf("comments = %+v; want all three, oldest first", comments)
	}
}

func TestNormalizeIssue_KeepsTheNewestComments(t *testing.T) {
	resp := issueResponse{}
	for _, created := range []string{"1", "2", "3", "4", "5"} {
		resp.Fields.Comment.Comments = append(resp.Fields.Comment.Comments, commentT{Created: created})
	}
	comments := normalizeIssue(resp, "OPS-1", 2, nil)["comments"].([]map[string]any)
	if len(comments) != 2 || comments[0]["created"] != "4" || comments[1]["created"] != "5" {
		t.Fatalf("comments = %+v; want the newest two", comments)
	}
}

func TestNormalizeIssue_ScrubsCommentBodiesAndDescription(t *testing.T) {
	adf := json.RawMessage(`{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"password hunter2"}]}]}`)
	resp := issueResponse{}
	resp.Fields.Description = adf
	resp.Fields.Comment.Comments = []commentT{{Body: adf}}
	data := normalizeIssue(resp, "OPS-1", 20, upperScrubber{})
	if data["description_text"] != "PASSWORD HUNTER2" {
		t.Fatalf("description not scrubbed: %q", data["description_text"])
	}
	if body := data["comments"].([]map[string]any)[0]["body"]; body != "PASSWORD HUNTER2" {
		t.Fatalf("comment body not scrubbed: %q", body)
	}
}

func TestNormalizeIssue_ImageDetectionIsCaseInsensitiveAndSkipsOthers(t *testing.T) {
	resp := issueResponse{}
	resp.Fields.Attachment = []attachmentT{
		{Filename: "a.PNG", MimeType: "IMAGE/PNG"},
		{Filename: "b.pdf", MimeType: "application/pdf"},
		{Filename: "c.txt", MimeType: ""},
		{Filename: "d.jpg", MimeType: "image/jpeg"},
	}
	images := normalizeIssue(resp, "OPS-1", 20, nil)["image_attachments"].([]ImageRef)
	if len(images) != 2 || images[0].Filename != "a.PNG" || images[1].Filename != "d.jpg" {
		t.Fatalf("images = %+v; want only the two image attachments", images)
	}
}

// Every tool must publish an argument schema the model adapter can use.
func TestToolSchemasAreValidAndConsistent(t *testing.T) {
	for _, tool := range []core.Tool{FetchIssue{}, Search{}} {
		schema := tool.ArgsSchema()
		if schema["type"] != "object" {
			t.Errorf("%s: schema type = %v; want object", tool.Name(), schema["type"])
		}
		encoded, err := json.Marshal(schema)
		if err != nil {
			t.Errorf("%s: schema is not JSON-encodable: %v", tool.Name(), err)
			continue
		}
		var decoded map[string]any
		if err := json.Unmarshal(encoded, &decoded); err != nil {
			t.Errorf("%s: schema does not round trip: %v", tool.Name(), err)
		}
		properties, _ := schema["properties"].(map[string]any)
		required, _ := schema["required"].([]string)
		if len(required) == 0 {
			t.Errorf("%s: no required arguments declared", tool.Name())
		}
		for _, name := range required {
			if _, ok := properties[name]; !ok {
				t.Errorf("%s: required argument %q is not a declared property", tool.Name(), name)
			}
		}
		if tool.Description() == "" || tool.Name() == "" {
			t.Errorf("%s: name and description must be set", tool.Name())
		}
	}
}

func TestContribute_DisabledYieldsNoTools(t *testing.T) {
	restore := stubConfig(sreextconfig.Root{})
	defer restore()
	tools, errs := contribute(tenancy.DefaultOrgScope(), nil, nil)
	if len(tools) != 0 || len(errs) != 0 {
		t.Fatalf("disabled jira: tools=%v errs=%v; want nothing", tools, errs)
	}
}

func TestContribute_EnabledYieldsBothTools(t *testing.T) {
	restore := stubConfig(sreextconfig.Root{Jira: sreextconfig.JiraConfig{Enable: true, SecretDir: t.TempDir(), CloudID: "c", ProjectScope: "OPS", MaxComments: 7}})
	defer restore()
	tools, errs := contribute(tenancy.DefaultOrgScope(), nil, upperScrubber{})
	if len(errs) != 0 {
		t.Fatalf("errs = %v", errs)
	}
	if len(tools) != 2 || tools[0].Name() != "jira_fetch_issue" || tools[1].Name() != "jira_search" {
		t.Fatalf("tools = %v; want jira_fetch_issue and jira_search", tools)
	}
	// The configuration must reach the tools it configures.
	if fetch := tools[0].(FetchIssue); fetch.MaxComments != 7 || fetch.Scrubber == nil {
		t.Fatalf("FetchIssue = %+v; want MaxComments 7 and the scrubber", fetch)
	}
	if search := tools[1].(Search); search.ProjectScope != "OPS" || search.Scrubber == nil {
		t.Fatalf("Search = %+v; want ProjectScope OPS and the scrubber", search)
	}
}

// A configuration error must be reported and must not hand the agent half-built
// tools.
func TestContribute_ConfigErrorIsSurfaced(t *testing.T) {
	previous := loadConfig
	loadConfig = func() (sreextconfig.Root, error) { return sreextconfig.Root{}, errors.New("sreext config: broken") }
	defer func() { loadConfig = previous }()
	tools, errs := contribute(tenancy.DefaultOrgScope(), nil, nil)
	if len(tools) != 0 || len(errs) != 1 {
		t.Fatalf("tools=%v errs=%v; want no tools and one error", tools, errs)
	}
}

func TestEveryToolReportsItsCapability(t *testing.T) {
	for _, tool := range []core.Tool{FetchIssue{}, Search{}} {
		reporter, ok := tool.(interface {
			AvailabilityCapability() (string, string, int)
		})
		if !ok {
			t.Fatalf("%s does not report availability", tool.Name())
		}
		if name, signal, count := reporter.AvailabilityCapability(); name != capability || signal != "" || count != 1 {
			t.Fatalf("%s reports (%q,%q,%d); want (%q,\"\",1)", tool.Name(), name, signal, count, capability)
		}
	}
}

func stubConfig(root sreextconfig.Root) func() {
	previous := loadConfig
	loadConfig = func() (sreextconfig.Root, error) { return root, nil }
	return func() { loadConfig = previous }
}

func mustJSON(v any) json.RawMessage {
	encoded, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return encoded
}
