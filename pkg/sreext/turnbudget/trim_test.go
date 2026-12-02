package turnbudget

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"

	"github.com/VersusControl/versus-incident/pkg/agent/ai/analyze"
	"github.com/VersusControl/versus-incident/pkg/agent/ai/chat"
	"github.com/VersusControl/versus-incident/pkg/config"
	"github.com/VersusControl/versus-incident/pkg/core"
)

func toolRound(id, result string) []*schema.Message {
	index := 0
	call := schema.ToolCall{Index: &index, ID: id, Type: "function", Function: schema.FunctionCall{Name: "probe", Arguments: "{}"}}
	return []*schema.Message{schema.AssistantMessage("", []schema.ToolCall{call}), schema.ToolMessage(result, id)}
}

func conversation(results ...string) []*schema.Message {
	messages := []*schema.Message{schema.SystemMessage("system"), schema.UserMessage("question")}
	for index, result := range results {
		messages = append(messages, toolRound(string(rune('a'+index)), result)...)
	}
	return messages
}

func totalBytes(messages []*schema.Message) int {
	total := 0
	for _, message := range messages {
		total += messageBytes(message)
	}
	return total
}

func TestTrimLeavesASmallConversationAlone(t *testing.T) {
	messages := conversation("one", "two")
	out, removed := trimToolResults(messages, 1<<20)
	if removed != 0 || &out[0] != &messages[0] {
		t.Fatal("conversation under the limit was changed")
	}
}

func TestTrimReplacesOldestResultsFirstAndKeepsTheLatestRound(t *testing.T) {
	big := strings.Repeat("x", 1000)
	messages := conversation(big, big, big, big)
	limit := totalBytes(messages) - 1500 // needs two results replaced
	out, removed := trimToolResults(messages, limit)
	if removed != 2 {
		t.Fatalf("removed = %d, want 2", removed)
	}
	var contents []string
	for _, message := range out {
		if message.Role == schema.Tool {
			contents = append(contents, message.Content)
		}
	}
	if contents[0] != omittedToolResult || contents[1] != omittedToolResult || contents[2] != big || contents[3] != big {
		t.Fatal("results were not replaced oldest first")
	}
	if totalBytes(out) > limit {
		t.Fatalf("trimmed size %d is over the limit %d", totalBytes(out), limit)
	}
	for _, message := range messages {
		if message.Role == schema.Tool && message.Content != big {
			t.Fatal("input messages were modified")
		}
	}
}

// The latest round is what the next reply is about, so it survives even when
// the conversation cannot be brought under the limit without it.
func TestTrimNeverRemovesTheLatestRound(t *testing.T) {
	big := strings.Repeat("x", 5000)
	out, removed := trimToolResults(conversation(big, big), 100)
	if removed != 1 {
		t.Fatalf("removed = %d, want only the older result", removed)
	}
	if last := out[len(out)-1]; last.Content != big {
		t.Fatal("the latest tool result was replaced")
	}
	if again, more := trimToolResults(out, 100); more != 0 || len(again) != len(out) {
		t.Fatal("an already replaced result was counted again")
	}
}

// bigTool returns about size bytes, different on every call.
type bigTool struct {
	mu    sync.Mutex
	size  int
	calls int
}

func (*bigTool) Name() string               { return "probe" }
func (*bigTool) Description() string        { return "returns a large result" }
func (*bigTool) ArgsSchema() map[string]any { return map[string]any{"type": "object"} }
func (tool *bigTool) Invoke(context.Context, json.RawMessage) (*core.ToolResult, error) {
	tool.mu.Lock()
	defer tool.mu.Unlock()
	tool.calls++
	return &core.ToolResult{Tool: "probe", Found: true, Data: map[string]any{"call": tool.calls, "rows": strings.Repeat("r", tool.size)}}, nil
}

// sizeLog records the size of every model input, shared by a recorder and the
// copies WithTools returns.
type sizeLog struct {
	mu      sync.Mutex
	sizes   []int
	omitted []bool
}

// sizeRecorder wraps a model and records every input it receives.
type sizeRecorder struct {
	inner model.ToolCallingChatModel
	log   *sizeLog
}

func newSizeRecorder(inner model.ToolCallingChatModel) *sizeRecorder {
	return &sizeRecorder{inner: inner, log: &sizeLog{}}
}

func (r *sizeRecorder) record(messages []*schema.Message) {
	r.log.mu.Lock()
	defer r.log.mu.Unlock()
	r.log.sizes = append(r.log.sizes, totalBytes(messages))
	seen := false
	for _, message := range messages {
		seen = seen || (message.Role == schema.Tool && message.Content == omittedToolResult)
	}
	r.log.omitted = append(r.log.omitted, seen)
}

func (r *sizeRecorder) Generate(ctx context.Context, messages []*schema.Message, opts ...model.Option) (*schema.Message, error) {
	r.record(messages)
	return r.inner.Generate(ctx, messages, opts...)
}

func (r *sizeRecorder) Stream(ctx context.Context, messages []*schema.Message, opts ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	r.record(messages)
	return r.inner.Stream(ctx, messages, opts...)
}

func (r *sizeRecorder) WithTools(tools []*schema.ToolInfo) (model.ToolCallingChatModel, error) {
	bound, err := r.inner.WithTools(tools)
	if err != nil {
		return nil, err
	}
	return &sizeRecorder{inner: bound, log: r.log}, nil
}

// checkBounded fails when an input grew past the bound, or when no input saw a
// replaced result. The latest round and the notes added after the trim may go
// a little past the bound; the growth must stop.
func checkBounded(t *testing.T, log *sizeLog, limit int) {
	t.Helper()
	sawOmitted := false
	for call, size := range log.sizes {
		if size > limit+8_000 {
			t.Fatalf("call %d sent %d bytes, bound %d", call+1, size, limit)
		}
		sawOmitted = sawOmitted || log.omitted[call]
	}
	if !sawOmitted {
		t.Fatalf("no call saw a replaced result; sizes = %v", log.sizes)
	}
}

func withContextBytes(t *testing.T, chatBytes, analyzeBytes int) {
	t.Helper()
	previousChat, previousAnalyze := chatContextBytes, analyzeContextBytes
	chatContextBytes, analyzeContextBytes = chatBytes, analyzeBytes
	t.Cleanup(func() { chatContextBytes, analyzeContextBytes = previousChat, previousAnalyze })
}

// A turn whose tool results add up past the bound keeps going: the model's
// input stays near the bound and the turn ends with an answer.
func TestChatTurnStaysWithinTheContextBound(t *testing.T) {
	const limit = 20_000
	withLimits(t, 8, New)
	withContextBytes(t, limit, limit)
	recorder := newSizeRecorder(&eagerModel{})
	agent, err := chat.New(context.Background(), config.AgentAIConfig{Model: "test-model"}, []core.Tool{&bigTool{size: 6000}}, chat.Options{ChatModel: recorder, Timeout: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	result, err := agent.RunChatTurn(context.Background(), core.ChatTask{Message: "what is wrong?"})
	if err != nil {
		t.Fatalf("turn failed: %v", err)
	}
	if !strings.Contains(result.Markdown, "answer from the evidence so far") {
		t.Fatalf("answer = %q", result.Markdown)
	}
	checkBounded(t, recorder.log, limit)
}

func TestAnalyzeRunStaysWithinTheContextBound(t *testing.T) {
	const limit = 20_000
	withAnalyzeLimits(t, 8, true)
	withContextBytes(t, limit, limit)
	recorder := newSizeRecorder(&eagerAnalyzeModel{shared: &eagerRecord{}})
	agent, err := analyze.New(context.Background(), config.AgentAIConfig{Model: "test-model", APIKey: "x"}, []core.Tool{&bigTool{size: 6000}}, analyze.Options{ChatModel: recorder, Timeout: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	result, err := agent.Run(context.Background(), core.AnalyzeTask{Snapshot: core.AnalyzeIncidentSnapshot{IncidentID: "inc-context"}})
	if err != nil {
		t.Fatalf("run failed: %v", err)
	}
	if result.Finding == nil {
		t.Fatalf("no finding: %+v", result)
	}
	// The wrapper trims before the inner model is called, so the recorder,
	// which sits inside it, sees the trimmed input.
	checkBounded(t, recorder.log, limit)
}
