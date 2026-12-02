package turnbudget

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cloudwego/eino/adk"
	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"

	"github.com/VersusControl/versus-incident/pkg/agent/ai/chat"
	"github.com/VersusControl/versus-incident/pkg/config"
	"github.com/VersusControl/versus-incident/pkg/core"
)

// eagerModel asks for a tool whenever it is offered one, and answers only when
// it is offered none: the worst case for a turn's budget.
type eagerModel struct {
	mu           sync.Mutex
	calls        int
	toolsOffered []bool
	instruction  string
	answerNow    []bool
}

func (m *eagerModel) reply(messages []*schema.Message, opts []model.Option) *schema.Message {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls++
	tools := model.GetCommonOptions(&model.Options{}, opts...).Tools
	m.toolsOffered = append(m.toolsOffered, len(tools) > 0)
	if len(messages) > 0 && messages[0].Role == schema.System {
		m.instruction = messages[0].Content
	}
	m.answerNow = append(m.answerNow, strings.Contains(m.instruction, "# Answer now"))
	if len(tools) == 0 {
		return schema.AssistantMessage("answer from the evidence so far", nil)
	}
	index := 0
	call := schema.ToolCall{Index: &index, ID: "call", Type: "function", Function: schema.FunctionCall{Name: "probe", Arguments: `{}`}}
	return schema.AssistantMessage("", []schema.ToolCall{call})
}

func (m *eagerModel) Generate(_ context.Context, messages []*schema.Message, opts ...model.Option) (*schema.Message, error) {
	return m.reply(messages, opts), nil
}

func (m *eagerModel) Stream(_ context.Context, messages []*schema.Message, opts ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	message := m.reply(messages, opts)
	reader, writer := schema.Pipe[*schema.Message](1)
	go func() {
		defer writer.Close()
		writer.Send(message, nil)
	}()
	return reader, nil
}

func (m *eagerModel) WithTools([]*schema.ToolInfo) (model.ToolCallingChatModel, error) { return m, nil }

// probeTool returns a different result on every call, so the agent's own
// repeated-evidence breaker never stops the loop and only the budget can.
type probeTool struct {
	mu    sync.Mutex
	calls int
}

func (*probeTool) Name() string               { return "probe" }
func (*probeTool) Description() string        { return "returns a new value each call" }
func (*probeTool) ArgsSchema() map[string]any { return map[string]any{"type": "object"} }
func (tool *probeTool) Invoke(context.Context, json.RawMessage) (*core.ToolResult, error) {
	tool.mu.Lock()
	defer tool.mu.Unlock()
	tool.calls++
	return &core.ToolResult{Tool: "probe", Found: true, Data: map[string]any{"value": tool.calls}}, nil
}

// withLimits installs a cap and middleware for one test and restores the
// package defaults afterwards.
func withLimits(t *testing.T, calls int, factory func(chat.TurnLimits) adk.ChatModelAgentMiddleware) {
	t.Helper()
	chat.SetMaxModelCalls(calls)
	chat.SetTurnMiddleware(factory)
	t.Cleanup(func() {
		chat.SetMaxModelCalls(0)
		chat.SetTurnMiddleware(nil)
	})
}

func runTurn(t *testing.T, ctx context.Context, chatModel *eagerModel) (*core.ChatTurnResult, error) {
	t.Helper()
	agent, err := chat.New(context.Background(), config.AgentAIConfig{Model: "test-model"}, []core.Tool{&probeTool{}}, chat.Options{ChatModel: chatModel, Timeout: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	return agent.RunChatTurn(ctx, core.ChatTask{Message: "what is wrong?"})
}

// Without this package a model that keeps asking for tools ends the turn in an
// error at the cap, which is the failure the package exists to prevent.
func TestCapAloneFailsTheTurn(t *testing.T) {
	withLimits(t, 3, nil)
	chatModel := &eagerModel{}
	if _, err := runTurn(t, context.Background(), chatModel); err == nil {
		t.Fatal("turn succeeded without the middleware; the test no longer shows the failure it guards against")
	}
	if chatModel.calls != 3 {
		t.Fatalf("model calls = %d, want the cap of 3", chatModel.calls)
	}
}

// With the middleware the last allowed call has no tools, so it answers.
func TestLastCallAnswersInsteadOfFailing(t *testing.T) {
	withLimits(t, 3, New)
	chatModel := &eagerModel{}
	result, err := runTurn(t, context.Background(), chatModel)
	if err != nil {
		t.Fatalf("turn failed at the cap: %v", err)
	}
	if !strings.Contains(result.Markdown, "answer from the evidence so far") {
		t.Fatalf("answer = %q", result.Markdown)
	}
	if got := chatModel.toolsOffered; len(got) != 3 || !got[0] || !got[1] || got[2] {
		t.Fatalf("tools offered per call = %v, want [true true false]", got)
	}
	// Only the call made without tools is told to answer now.
	if got := chatModel.answerNow; len(got) != 3 || got[0] || got[1] || !got[2] {
		t.Fatalf("answer-now note per call = %v, want [false false true]", got)
	}
}

// The model is told the configured cap, so its plan matches the real limit.
func TestPromptNamesTheConfiguredCap(t *testing.T) {
	withLimits(t, 7, New)
	chatModel := &eagerModel{}
	if _, err := runTurn(t, context.Background(), chatModel); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(chatModel.instruction, "at most 7 model calls") {
		t.Fatalf("system prompt does not name the cap:\n%s", chatModel.instruction)
	}
}

func TestTimeBudgetWithdrawsToolsAfterTheFirstCall(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	ctx, cancel := context.WithDeadline(context.Background(), now.Add(2*time.Minute))
	defer cancel()
	m := New(chat.TurnLimits{MaxModelCalls: 100, ModelTimeout: 3 * time.Minute}).(*middleware)
	m.budget.now = func() time.Time { return now }
	offered := func() bool {
		state := &adk.ChatModelAgentState{ToolInfos: []*schema.ToolInfo{{Name: "probe"}}}
		_, state, err := m.BeforeModelRewriteState(ctx, state, &adk.ModelContext{})
		if err != nil {
			t.Fatal(err)
		}
		return len(state.ToolInfos) > 0
	}
	// Less time is left than one model call needs, but the first call still
	// gets its tools so that some evidence is gathered.
	if !offered() {
		t.Fatal("first call lost its tools")
	}
	if offered() {
		t.Fatal("second call kept its tools with less time left than one model call")
	}
	if offered() {
		t.Fatal("tools came back after being withdrawn")
	}
}

func TestEnoughTimeKeepsTools(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	ctx, cancel := context.WithDeadline(context.Background(), now.Add(10*time.Minute))
	defer cancel()
	m := New(chat.TurnLimits{MaxModelCalls: 100, ModelTimeout: 3 * time.Minute}).(*middleware)
	m.budget.now = func() time.Time { return now }
	for call := 1; call <= 5; call++ {
		state := &adk.ChatModelAgentState{ToolInfos: []*schema.ToolInfo{{Name: "probe"}}}
		_, state, _ = m.BeforeModelRewriteState(ctx, state, &adk.ModelContext{})
		if len(state.ToolInfos) == 0 {
			t.Fatalf("call %d lost its tools with 10m left and a 3m call cap", call)
		}
	}
}
