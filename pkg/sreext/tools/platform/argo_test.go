package platform

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func newTestClient(t *testing.T, h http.Handler) (*argoClient, func()) {
	t.Helper()
	srv := httptest.NewServer(h)
	return &argoClient{http: srv.Client(), baseURL: srv.URL}, srv.Close
}

func TestFailedSteps_LeafOnlyNewestFirstBounded(t *testing.T) {
	nodes := map[string]node{
		// Parent DAG reports Failed only because a child did; it must be excluded
		// so the same failure is not double-counted.
		"dag": {Type: "DAG", Phase: "Failed", DisplayName: "main"},
		"a":   {Type: "Pod", Phase: "Failed", DisplayName: "step-a", Message: "oom", FinishedAt: "2026-01-01T10:00:00Z"},
		"b":   {Type: "Pod", Phase: "Error", DisplayName: "step-b", FinishedAt: "2026-01-01T12:00:00Z"},
		"ok":  {Type: "Pod", Phase: "Succeeded", DisplayName: "step-ok"},
	}
	got := failedSteps(nodes, 10)
	if len(got) != 2 {
		t.Fatalf("got %d steps; want 2 failed leaves (DAG and succeeded excluded)", len(got))
	}
	// Newest first: step-b (12:00) before step-a (10:00).
	if got[0].Step != "step-b" || got[1].Step != "step-a" {
		t.Fatalf("order = %q,%q; want step-b,step-a (newest first)", got[0].Step, got[1].Step)
	}
}

func TestFailedSteps_ClampsCountAndMessage(t *testing.T) {
	nodes := map[string]node{}
	for i := 'a'; i <= 'z'; i++ {
		nodes[string(i)] = node{Type: "Pod", Phase: "Failed", DisplayName: string(i), FinishedAt: "2026-01-01T10:00:0" + string(i)}
	}
	nodes["big"] = node{Type: "Pod", Phase: "Failed", Message: strings.Repeat("x", argoMessageLimit+50), FinishedAt: "2026-02-01T00:00:00Z"}
	got := failedSteps(nodes, argoFailedLimit)
	if len(got) != argoFailedLimit {
		t.Fatalf("got %d; want clamped to %d", len(got), argoFailedLimit)
	}
	if len(got[0].Message) > argoMessageLimit {
		t.Fatalf("message not clamped: %d bytes", len(got[0].Message))
	}
}

func TestArgoInvoke_LiveHit(t *testing.T) {
	c, stop := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.URL.Path, "/api/v1/workflows/argo/wf-1") {
			t.Errorf("unexpected live path %q", r.URL.Path)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"metadata": map[string]any{"name": "wf-1", "namespace": "argo"},
			"status": map[string]any{"phase": "Failed", "nodes": map[string]any{
				"a": map[string]any{"type": "Pod", "phase": "Failed", "displayName": "step-a", "message": "boom"},
			}},
		})
	}))
	defer stop()

	res, err := ArgoWorkflowAnalyze{Client: c}.Invoke(context.Background(), json.RawMessage(`{"namespace":"argo","name":"wf-1"}`))
	if err != nil {
		t.Fatal(err)
	}
	if !res.Found || res.Data["source"] != "live" || res.Data["phase"] != "Failed" {
		t.Fatalf("unexpected result: %+v", res.Data)
	}
	steps, _ := res.Data["failed_steps"].([]FailedStep)
	if len(steps) != 1 || steps[0].Step != "step-a" {
		t.Fatalf("failed_steps = %+v; want one step-a", steps)
	}
}

func TestArgoInvoke_ArchiveFallback(t *testing.T) {
	c, stop := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/api/v1/workflows/"):
			// Live workflow is gone.
			w.WriteHeader(http.StatusNotFound)
		case r.URL.Path == "/api/v1/archived-workflows":
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []any{
				map[string]any{"metadata": map[string]any{"uid": "u-1", "name": "wf-1", "namespace": "argo"}},
			}})
		case strings.HasPrefix(r.URL.Path, "/api/v1/archived-workflows/u-1"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"metadata": map[string]any{"name": "wf-1", "namespace": "argo", "uid": "u-1"},
				"status":   map[string]any{"phase": "Failed", "nodes": map[string]any{}},
			})
		default:
			t.Errorf("unexpected path %q", r.URL.Path)
		}
	}))
	defer stop()

	res, err := ArgoWorkflowAnalyze{Client: c}.Invoke(context.Background(), json.RawMessage(`{"namespace":"argo","name":"wf-1"}`))
	if err != nil {
		t.Fatal(err)
	}
	if !res.Found || res.Data["source"] != "archive" {
		t.Fatalf("expected archive fallback; got %+v", res.Data)
	}
}

func TestArgoInvoke_CleanMissWhenGoneEverywhere(t *testing.T) {
	c, stop := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/archived-workflows" {
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []any{}})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer stop()

	res, err := ArgoWorkflowAnalyze{Client: c}.Invoke(context.Background(), json.RawMessage(`{"namespace":"argo","name":"ghost"}`))
	if err != nil {
		t.Fatalf("missing workflow must not error: %v", err)
	}
	if res.Found {
		t.Fatal("missing workflow must be found=false")
	}
}

func TestArgoInvoke_RequiresNamespaceAndName(t *testing.T) {
	tool := ArgoWorkflowAnalyze{Client: &argoClient{}}
	if _, err := tool.Invoke(context.Background(), json.RawMessage(`{"namespace":"argo"}`)); err == nil {
		t.Fatal("missing name must error")
	}
}

func TestArgoInvoke_UnconfiguredIsUnavailable(t *testing.T) {
	if res, _ := (ArgoWorkflowAnalyze{}).Invoke(context.Background(), nil); res.IsAvailable() {
		t.Fatal("nil client must be unavailable")
	}
}

func archiveItem(uid, name, ns, finished string) map[string]any {
	return map[string]any{
		"metadata": map[string]any{"uid": uid, "name": name, "namespace": ns},
		"status":   map[string]any{"finishedAt": finished},
	}
}

func TestFindArchived_QueryUsesNamespaceAndPrefixParameters(t *testing.T) {
	var q map[string][]string
	c, stop := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q = r.URL.Query()
		_ = json.NewEncoder(w).Encode(map[string]any{"items": []any{}})
	}))
	defer stop()
	if _, err := c.findArchived(context.Background(), "argo", "wf"); err != nil {
		t.Fatal(err)
	}
	if q["namespace"][0] != "argo" || q["namePrefix"][0] != "wf" {
		t.Fatalf("query = %v; want namespace=argo and namePrefix=wf", q)
	}
}

func TestFindArchived_ExactNameOnlyNewestFirst(t *testing.T) {
	c, stop := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"items": []any{
			archiveItem("old", "wf-1", "argo", "2026-01-01T00:00:00Z"),
			archiveItem("lookalike", "wf-10", "argo", "2026-03-01T00:00:00Z"), // prefix collision
			archiveItem("other-ns", "wf-1", "other", "2026-03-01T00:00:00Z"),  // wrong namespace
			archiveItem("new", "wf-1", "argo", "2026-02-01T00:00:00Z"),
			archiveItem("", "wf-1", "argo", "2026-04-01T00:00:00Z"), // no uid: cannot be detailed
		}})
	}))
	defer stop()
	got, err := c.findArchived(context.Background(), "argo", "wf-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Metadata.UID != "new" || got[1].Metadata.UID != "old" {
		t.Fatalf("got %+v; want only wf-1 in argo, newest (new) before old", got)
	}
}

func TestFindArchived_FallsBackToCreationTimestamp(t *testing.T) {
	c, stop := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		item := func(uid, created string) map[string]any {
			return map[string]any{"metadata": map[string]any{"uid": uid, "name": "wf", "namespace": "argo", "creationTimestamp": created}}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"items": []any{item("a", "2026-01-01T00:00:00Z"), item("b", "2026-02-01T00:00:00Z")}})
	}))
	defer stop()
	got, _ := c.findArchived(context.Background(), "argo", "wf")
	if len(got) != 2 || got[0].Metadata.UID != "b" {
		t.Fatalf("got %+v; want newest creation first", got)
	}
}

// A workflow that finished successfully is still the answer for "what happened
// to this workflow"; it must not be reported as missing.
func TestArgoInvoke_ArchivedSucceededWorkflowIsReturned(t *testing.T) {
	c, stop := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/api/v1/workflows/"):
			w.WriteHeader(http.StatusNotFound)
		case r.URL.Path == "/api/v1/archived-workflows":
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []any{archiveItem("u", "wf", "argo", "2026-01-01T00:00:00Z")}})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"metadata": map[string]any{"name": "wf", "namespace": "argo", "uid": "u"},
				"status":   map[string]any{"phase": "Succeeded", "nodes": map[string]any{}},
			})
		}
	}))
	defer stop()
	res, err := ArgoWorkflowAnalyze{Client: c}.Invoke(context.Background(), json.RawMessage(`{"namespace":"argo","name":"wf"}`))
	if err != nil || !res.Found || res.Data["phase"] != "Succeeded" || res.Data["source"] != "archive" {
		t.Fatalf("res=%+v err=%v; want archived Succeeded workflow found", res, err)
	}
	if steps, _ := res.Data["failed_steps"].([]FailedStep); len(steps) != 0 {
		t.Fatalf("failed_steps = %+v; want none", steps)
	}
}

// Only a 404 on the live lookup may fall back to the archive. A server error
// must surface as an error rather than be mistaken for "workflow is gone".
func TestArgoInvoke_LiveServerErrorIsNotAMiss(t *testing.T) {
	archiveCalled := false
	c, stop := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/v1/archived-workflows") {
			archiveCalled = true
		}
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer stop()
	res, err := ArgoWorkflowAnalyze{Client: c}.Invoke(context.Background(), json.RawMessage(`{"namespace":"argo","name":"wf"}`))
	if err == nil {
		t.Fatalf("500 must be an error; got result %+v", res)
	}
	if archiveCalled {
		t.Fatal("a live server error must not trigger the archive fallback")
	}
	if strings.Contains(err.Error(), "127.0.0.1") {
		t.Fatalf("error %q leaks the endpoint", err)
	}
}

func TestArgoInvoke_ArchiveServerErrorIsAnError(t *testing.T) {
	c, stop := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/v1/workflows/") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer stop()
	if _, err := (ArgoWorkflowAnalyze{Client: c}).Invoke(context.Background(), json.RawMessage(`{"namespace":"argo","name":"wf"}`)); err == nil {
		t.Fatal("archive 502 must be an error, not a miss")
	}
}

func TestArgoInvoke_ArchivedDetailGoneIsCleanMiss(t *testing.T) {
	c, stop := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/archived-workflows" {
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []any{archiveItem("u", "wf", "argo", "2026-01-01T00:00:00Z")}})
			return
		}
		w.WriteHeader(http.StatusNotFound) // listed, then purged before detail
	}))
	defer stop()
	res, err := ArgoWorkflowAnalyze{Client: c}.Invoke(context.Background(), json.RawMessage(`{"namespace":"argo","name":"wf"}`))
	if err != nil || res.Found {
		t.Fatalf("res=%+v err=%v; want clean miss", res, err)
	}
}

// Path segments come from model-supplied arguments and must not be able to
// rewrite the request path.
func TestArgoClient_EscapesPathSegments(t *testing.T) {
	var sawPath string
	c, stop := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawPath = r.URL.EscapedPath()
		w.WriteHeader(http.StatusNotFound)
	}))
	defer stop()
	_, _ = c.getLive(context.Background(), "argo", "../../admin")
	if strings.Contains(sawPath, "/../") || strings.HasSuffix(sawPath, "/admin") {
		t.Fatalf("path %q was not escaped", sawPath)
	}
}

func TestArgoClient_OnlyIssuesGET(t *testing.T) {
	var methods []string
	c, stop := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		methods = append(methods, r.Method)
		w.WriteHeader(http.StatusNotFound)
	}))
	defer stop()
	_, _ = ArgoWorkflowAnalyze{Client: c}.Invoke(context.Background(), json.RawMessage(`{"namespace":"argo","name":"wf"}`))
	for _, m := range methods {
		if m != http.MethodGet {
			t.Fatalf("issued %s; the tool must be read-only", m)
		}
	}
	if len(methods) == 0 {
		t.Fatal("expected at least one request")
	}
}

func TestArgoClient_OversizeResponseIsBoundedError(t *testing.T) {
	c, stop := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(strings.Repeat("x", argoMaxResponse+16)))
	}))
	defer stop()
	_, err := c.getLive(context.Background(), "argo", "wf")
	if err == nil || !strings.Contains(err.Error(), "size bound") {
		t.Fatalf("err = %v; want a size-bound error, not a parse failure", err)
	}
}
