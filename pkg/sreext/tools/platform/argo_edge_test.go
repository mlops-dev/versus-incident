package platform

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/VersusControl/versus-incident/pkg/core"
	sreextconfig "github.com/VersusControl/versus-incident/pkg/sreext/config"
	"github.com/VersusControl/versus-incident/pkg/tenancy"
)

func mustJSON(v any) json.RawMessage {
	encoded, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return encoded
}

// Namespace and name come from the model and are placed in a URL path, so only
// Kubernetes-shaped names may reach a request.
func TestArgoInvoke_RejectsNamesThatAreNotKubernetesNames(t *testing.T) {
	requested := false
	c, stop := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requested = true
		w.WriteHeader(http.StatusNotFound)
	}))
	defer stop()
	bad := []struct{ namespace, name string }{
		{"argo", ".."}, {"argo", "."}, {"..", "wf"}, {"argo", "../../admin"}, {"argo", "wf/extra"},
		{"argo/x", "wf"}, {"argo", "wf?x=1"}, {"argo", "wf#frag"}, {"argo", "WF-1"}, {"Argo", "wf"},
		{"argo", "-wf"}, {"argo", "wf-"}, {"ar_go", "wf"}, {"argo", "wf name"}, {"argo", "한글"},
		{"argo", "wf\nx"}, {"argo", strings.Repeat("a", 254)}, {strings.Repeat("a", 64), "wf"},
		{"argo.dotted", "wf"}, // a namespace is a DNS label: no dots
	}
	for _, tc := range bad {
		requested = false
		_, err := ArgoWorkflowAnalyze{Client: c}.Invoke(context.Background(), mustJSON(map[string]any{"namespace": tc.namespace, "name": tc.name}))
		if err == nil {
			t.Errorf("namespace=%q name=%q was accepted", tc.namespace, tc.name)
			continue
		}
		if code, _ := core.ClassifyToolError(err); code != core.ToolErrorInvalidArguments {
			t.Errorf("namespace=%q name=%q: code = %q; want invalid_arguments", tc.namespace, tc.name, code)
		}
		if requested {
			t.Errorf("namespace=%q name=%q: a request was sent", tc.namespace, tc.name)
		}
	}
}

func TestArgoInvoke_AcceptsKubernetesNames(t *testing.T) {
	var path string
	c, stop := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/v1/workflows/") {
			path = r.URL.EscapedPath()
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer stop()
	good := []struct{ namespace, name string }{
		{"argo", "wf-1"}, {"user-ns-42", "train-job-abc12"}, {"a", "b"}, {"argo", "my.workflow.v2"},
		{"argo", "gen-" + strings.Repeat("x", 249)}, // 253 characters is the limit
	}
	for _, tc := range good {
		path = ""
		if _, err := (ArgoWorkflowAnalyze{Client: c}).Invoke(context.Background(), mustJSON(map[string]any{"namespace": tc.namespace, "name": tc.name})); err != nil {
			t.Errorf("namespace=%q name=%q: %v", tc.namespace, tc.name, err)
			continue
		}
		if want := "/api/v1/workflows/" + tc.namespace + "/" + tc.name; path != want {
			t.Errorf("path = %q; want %q", path, want)
		}
	}
}

func TestArgoInvoke_InvalidJSONArgumentsAreClassified(t *testing.T) {
	for _, raw := range []string{`[]`, `"x"`, `{"namespace": 5}`, `{"name": []}`} {
		_, err := ArgoWorkflowAnalyze{Client: &argoClient{}}.Invoke(context.Background(), json.RawMessage(raw))
		if err == nil {
			t.Fatalf("%s: want an error", raw)
		}
		if code, _ := core.ClassifyToolError(err); code != core.ToolErrorInvalidArguments {
			t.Fatalf("%s: code = %q; want invalid_arguments", raw, code)
		}
	}
}

func TestFailedSteps_MessageClampDoesNotSplitMultibyteCharacters(t *testing.T) {
	nodes := map[string]node{
		"a": {Type: "Pod", Phase: "Failed", DisplayName: "학습", Message: strings.Repeat("메모리 부족 ", 100), FinishedAt: "2026-01-01T00:00:00Z"},
	}
	got := failedSteps(nodes, 5)
	if len(got) != 1 {
		t.Fatalf("got %d steps", len(got))
	}
	if !utf8.ValidString(got[0].Message) {
		t.Fatalf("message %q was cut inside a character", got[0].Message)
	}
	if len(got[0].Message) > argoMessageLimit {
		t.Fatalf("message length %d exceeds %d", len(got[0].Message), argoMessageLimit)
	}
}

func TestFailedSteps_EdgeCases(t *testing.T) {
	if got := failedSteps(nil, 10); len(got) != 0 {
		t.Fatalf("nil nodes: %v", got)
	}
	nodes := map[string]node{"a": {Type: "Pod", Phase: "Failed"}, "b": {Type: "Pod", Phase: "Failed"}}
	if got := failedSteps(nodes, 0); len(got) != 0 {
		t.Fatalf("limit 0 should return nothing, got %v", got)
	}
	// A failed step with no finish time must still be reported.
	if got := failedSteps(nodes, 10); len(got) != 2 {
		t.Fatalf("steps without a finish time were dropped: %v", got)
	}
	// Only Failed and Error count; Omitted, Skipped and Running do not.
	mixed := map[string]node{
		"1": {Type: "Pod", Phase: "Failed"}, "2": {Type: "Pod", Phase: "Error"},
		"3": {Type: "Pod", Phase: "Omitted"}, "4": {Type: "Pod", Phase: "Skipped"},
		"5": {Type: "Pod", Phase: "Running"}, "6": {Type: "Pod", Phase: "Pending"}, "7": {Type: "Pod", Phase: "Succeeded"},
		"8": {Type: "Steps", Phase: "Failed"}, "9": {Type: "Retry", Phase: "Failed"}, "10": {Type: "Skipped", Phase: "Failed"},
	}
	if got := failedSteps(mixed, 10); len(got) != 2 {
		t.Fatalf("got %v; want only the Failed and Error Pod nodes", got)
	}
}

// The result must be stable across runs: map iteration order is random, so
// equal finish times need a deterministic tie-break or the model sees a
// different list each time.
func TestFailedSteps_OrderIsDeterministic(t *testing.T) {
	nodes := map[string]node{}
	for _, name := range []string{"e", "a", "d", "b", "c"} {
		nodes[name] = node{Type: "Pod", Phase: "Failed", DisplayName: name, FinishedAt: "2026-01-01T00:00:00Z"}
	}
	first := failedSteps(nodes, 10)
	for i := 0; i < 50; i++ {
		again := failedSteps(nodes, 10)
		for j := range first {
			if first[j].Step != again[j].Step {
				t.Fatalf("run %d: order %v differs from %v", i, again, first)
			}
		}
	}
}

func TestArgoClient_EndpointTrailingSlashIsNormalized(t *testing.T) {
	for _, endpoint := range []string{"http://argo:2746/", "http://argo:2746//", " http://argo:2746 "} {
		if got := newArgoClient(endpoint, true, false).baseURL; got != "http://argo:2746" {
			t.Errorf("endpoint %q -> baseURL %q; want http://argo:2746", endpoint, got)
		}
	}
}

func TestArgoTool_SchemaAndCapability(t *testing.T) {
	tool := ArgoWorkflowAnalyze{}
	schema := tool.ArgsSchema()
	if schema["type"] != "object" {
		t.Fatalf("schema type = %v", schema["type"])
	}
	properties, _ := schema["properties"].(map[string]any)
	required, _ := schema["required"].([]string)
	if len(required) != 2 {
		t.Fatalf("required = %v; want namespace and name", required)
	}
	for _, name := range required {
		if _, ok := properties[name]; !ok {
			t.Errorf("required argument %q is not a declared property", name)
		}
	}
	if _, err := json.Marshal(schema); err != nil {
		t.Fatalf("schema is not JSON-encodable: %v", err)
	}
	if name, signal, count := tool.AvailabilityCapability(); name != argoCapability || signal != "" || count != 1 {
		t.Fatalf("capability = (%q,%q,%d)", name, signal, count)
	}
}

func TestContribute_DisabledYieldsNoTools(t *testing.T) {
	defer stubConfig(sreextconfig.Root{})()
	tools, errs := contribute(tenancy.DefaultOrgScope(), nil, nil)
	if len(tools) != 0 || len(errs) != 0 {
		t.Fatalf("tools=%v errs=%v; want nothing", tools, errs)
	}
}

func TestContribute_EnabledYieldsArgoTool(t *testing.T) {
	defer stubConfig(sreextconfig.Root{Argo: sreextconfig.ArgoConfig{Enable: true, Endpoint: "http://argo-workflows-server.argo:2746/"}})()
	tools, errs := contribute(tenancy.DefaultOrgScope(), nil, nil)
	if len(errs) != 0 || len(tools) != 1 || tools[0].Name() != "argo_workflow_analyze" {
		t.Fatalf("tools=%v errs=%v; want argo_workflow_analyze", tools, errs)
	}
	if client := tools[0].(ArgoWorkflowAnalyze).Client; client == nil || client.baseURL != "http://argo-workflows-server.argo:2746" {
		t.Fatalf("client = %+v; want the configured endpoint", client)
	}
}

func TestContribute_ConfigErrorIsSurfaced(t *testing.T) {
	previous := loadConfig
	loadConfig = func() (sreextconfig.Root, error) { return sreextconfig.Root{}, errors.New("sreext config: broken") }
	defer func() { loadConfig = previous }()
	tools, errs := contribute(tenancy.DefaultOrgScope(), nil, nil)
	if len(tools) != 0 || len(errs) != 1 {
		t.Fatalf("tools=%v errs=%v; want no tools and one error", tools, errs)
	}
}

func stubConfig(root sreextconfig.Root) func() {
	previous := loadConfig
	loadConfig = func() (sreextconfig.Root, error) { return root, nil }
	return func() { loadConfig = previous }
}
