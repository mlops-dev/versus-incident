package turnbudget

import (
	"context"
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

// thinkingModel replies with reasoning only, as a model stuck in a thinking
// loop does, for its first `empty` calls, and with `answer` after that.
type thinkingModel struct {
	mu     sync.Mutex
	empty  int
	answer string
	calls  int
}

func (m *thinkingModel) reply() *schema.Message {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls++
	if m.calls <= m.empty {
		return &schema.Message{Role: schema.Assistant, ReasoningContent: "get_pod_events, get_pod_events, get_pod_events"}
	}
	return schema.AssistantMessage(m.answer, nil)
}

func (m *thinkingModel) Generate(context.Context, []*schema.Message, ...model.Option) (*schema.Message, error) {
	return m.reply(), nil
}

func (m *thinkingModel) Stream(context.Context, []*schema.Message, ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	message := m.reply()
	reader, writer := schema.Pipe[*schema.Message](2)
	go func() {
		defer writer.Close()
		// Reasoning and text arrive as separate chunks, as they do from vLLM.
		if message.ReasoningContent != "" {
			writer.Send(&schema.Message{Role: schema.Assistant, ReasoningContent: message.ReasoningContent}, nil)
		}
		if message.Content != "" {
			writer.Send(schema.AssistantMessage(message.Content, nil), nil)
		}
	}()
	return reader, nil
}

func (m *thinkingModel) WithTools([]*schema.ToolInfo) (model.ToolCallingChatModel, error) {
	return m, nil
}

func TestChatRepeatsAReplyWithOnlyReasoning(t *testing.T) {
	withLimits(t, 10, New)
	m := &thinkingModel{empty: emptyReplyRetries, answer: "the answer"}
	agent, err := chat.New(context.Background(), config.AgentAIConfig{Model: "test-model"}, nil, chat.Options{ChatModel: m, Timeout: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	result, err := agent.RunChatTurn(context.Background(), core.ChatTask{Message: "status?"})
	if err != nil {
		t.Fatalf("turn failed after empty replies: %v", err)
	}
	if !strings.Contains(result.Markdown, "the answer") {
		t.Fatalf("answer = %q", result.Markdown)
	}
	if m.calls != emptyReplyRetries+1 {
		t.Fatalf("model calls = %d, want %d", m.calls, emptyReplyRetries+1)
	}
}

// The repeats are bounded: a model that never answers still ends the turn,
// with the agent's own empty-reply error, after a fixed number of calls.
func TestChatEmptyReplyRepeatsAreBounded(t *testing.T) {
	withLimits(t, 10, New)
	m := &thinkingModel{empty: 1000, answer: "never"}
	agent, err := chat.New(context.Background(), config.AgentAIConfig{Model: "test-model"}, nil, chat.Options{ChatModel: m, Timeout: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := agent.RunChatTurn(context.Background(), core.ChatTask{Message: "status?"}); err == nil {
		t.Fatal("turn succeeded with no answer")
	}
	if m.calls != emptyReplyRetries+1 {
		t.Fatalf("model calls = %d, want %d", m.calls, emptyReplyRetries+1)
	}
}

func TestAnalyzeRepeatsAReplyWithOnlyReasoning(t *testing.T) {
	for name, ctx := range map[string]context.Context{
		"generate": context.Background(),
		"stream":   core.WithAnalyzeObserver(context.Background(), ignoreEvents{}),
	} {
		t.Run(name, func(t *testing.T) {
			withAnalyzeLimits(t, 10, true)
			m := &thinkingModel{empty: emptyReplyRetries, answer: finding}
			agent, err := analyze.New(context.Background(), config.AgentAIConfig{Model: "test-model", APIKey: "x"}, nil, analyze.Options{ChatModel: m, Timeout: time.Minute})
			if err != nil {
				t.Fatal(err)
			}
			result, err := agent.Run(ctx, core.AnalyzeTask{Snapshot: core.AnalyzeIncidentSnapshot{IncidentID: "inc-empty"}})
			if err != nil {
				t.Fatalf("run failed after empty replies: %v", err)
			}
			if result.Finding == nil {
				t.Fatalf("no finding: %+v", result)
			}
		})
	}
}

func lastIsAnswerNow(messages []*schema.Message) bool {
	last := len(messages) - 1
	return last >= 0 && messages[last].Role == schema.User && messages[last].Content == answerNowNote
}

func TestAnswerNowIsAddedLastWithoutChangingTheInput(t *testing.T) {
	messages := []*schema.Message{schema.SystemMessage("s"), schema.UserMessage("q"), schema.ToolMessage("r", "c")}
	out := withAnswerNow(messages)
	if len(messages) != 3 || len(out) != 4 || !lastIsAnswerNow(out) || out[2] != messages[2] {
		t.Fatalf("out = %v", out)
	}
	if out[0].Content != "s" {
		t.Fatal("system message changed")
	}
}

// toolCallModel always asks for a tool, whatever it is offered.
type toolCallModel struct{}

func (toolCallModel) Generate(context.Context, []*schema.Message, ...model.Option) (*schema.Message, error) {
	index := 0
	return schema.AssistantMessage("partial answer", []schema.ToolCall{{Index: &index, ID: "c", Type: "function", Function: schema.FunctionCall{Name: "probe", Arguments: "{}"}}}), nil
}

func (m toolCallModel) Stream(ctx context.Context, messages []*schema.Message, opts ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	message, _ := m.Generate(ctx, messages, opts...)
	return schema.StreamReaderFromArray([]*schema.Message{message}), nil
}

// Once the tools are withdrawn a tool call in the reply is dropped, so the
// agent takes the reply as the answer instead of running one more round.
func TestWithdrawnToolsDropToolCallsFromTheReply(t *testing.T) {
	withdrawn := false
	g := &answerGuard{inner: toolCallModel{}, scope: "test", toolsOff: func([]model.Option) bool { return withdrawn }}
	reply, _ := g.Generate(context.Background(), nil)
	if len(reply.ToolCalls) != 1 {
		t.Fatal("tool call dropped while the tools were still offered")
	}
	withdrawn = true
	reply, _ = g.Generate(context.Background(), nil)
	if len(reply.ToolCalls) != 0 || reply.Content != "partial answer" {
		t.Fatalf("reply = %+v, want the text without the tool call", reply)
	}
	stream, err := g.Stream(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	streamed, err := schema.ConcatMessageStream(stream)
	if err != nil {
		t.Fatal(err)
	}
	if len(streamed.ToolCalls) != 0 || streamed.Content != "partial answer" {
		t.Fatalf("streamed reply = %+v", streamed)
	}
}
