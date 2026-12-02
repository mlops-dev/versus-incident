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
	"github.com/VersusControl/versus-incident/pkg/config"
	"github.com/VersusControl/versus-incident/pkg/core"
)

const finding = `{"title":"t","summary":"answer from the evidence so far","next_steps":["x"]}`

// eagerAnalyzeModel asks for a tool whenever it has one, and writes the
// finding only when it has none. Tools come from WithTools unless a call
// passes its own list, which is how the analyze graph and the wrapper work.
type eagerAnalyzeModel struct {
	bound  []*schema.ToolInfo
	shared *eagerRecord
}

type eagerRecord struct {
	mu          sync.Mutex
	calls       int
	offered     []bool
	instruction string
	answerNow   []bool
}

func (m *eagerAnalyzeModel) reply(messages []*schema.Message, opts []model.Option) *schema.Message {
	r := m.shared
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls++
	tools := model.GetCommonOptions(&model.Options{Tools: m.bound}, opts...).Tools
	r.offered = append(r.offered, len(tools) > 0)
	if len(messages) > 0 && messages[0].Role == schema.System {
		r.instruction = messages[0].Content
	}
	r.answerNow = append(r.answerNow, strings.Contains(r.instruction, "# Answer now"))
	if len(tools) == 0 {
		return schema.AssistantMessage(finding, nil)
	}
	index := 0
	call := schema.ToolCall{Index: &index, ID: "call", Type: "function", Function: schema.FunctionCall{Name: "probe", Arguments: `{}`}}
	return schema.AssistantMessage("", []schema.ToolCall{call})
}

func (m *eagerAnalyzeModel) Generate(_ context.Context, messages []*schema.Message, opts ...model.Option) (*schema.Message, error) {
	return m.reply(messages, opts), nil
}

func (m *eagerAnalyzeModel) Stream(_ context.Context, messages []*schema.Message, opts ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	message := m.reply(messages, opts)
	reader, writer := schema.Pipe[*schema.Message](1)
	go func() {
		defer writer.Close()
		writer.Send(message, nil)
	}()
	return reader, nil
}

func (m *eagerAnalyzeModel) WithTools(tools []*schema.ToolInfo) (model.ToolCallingChatModel, error) {
	return &eagerAnalyzeModel{bound: tools, shared: m.shared}, nil
}

type ignoreEvents struct{}

func (ignoreEvents) OnAnalyzeEvent(core.AnalyzeEvent) {}

func withAnalyzeLimits(t *testing.T, calls int, wrap bool) {
	t.Helper()
	analyze.SetMaxModelCalls(calls)
	if wrap {
		analyze.SetModelWrapper(WrapAnalyzeModel)
	} else {
		analyze.SetModelWrapper(nil)
	}
	t.Cleanup(func() {
		analyze.SetMaxModelCalls(0)
		analyze.SetModelWrapper(nil)
	})
}

func runAnalysis(t *testing.T, ctx context.Context) (*eagerRecord, *core.AICallResult, error) {
	t.Helper()
	record := &eagerRecord{}
	agent, err := analyze.New(context.Background(), config.AgentAIConfig{Model: "test-model", APIKey: "x"}, []core.Tool{&probeTool{}}, analyze.Options{ChatModel: &eagerAnalyzeModel{shared: record}, Timeout: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	result, err := agent.Run(ctx, core.AnalyzeTask{Snapshot: core.AnalyzeIncidentSnapshot{IncidentID: "inc-budget"}})
	return record, result, err
}

// Without the wrapper a model that keeps asking for tools ends the run in an
// error at the cap, which is the failure the wrapper exists to prevent.
func TestAnalyzeCapAloneFailsTheRun(t *testing.T) {
	withAnalyzeLimits(t, 3, false)
	record, _, err := runAnalysis(t, context.Background())
	if err == nil {
		t.Fatal("run succeeded without the wrapper; the test no longer shows the failure it guards against")
	}
	if record.calls != 3 {
		t.Fatalf("model calls = %d, want the cap of 3", record.calls)
	}
}

func TestAnalyzeLastCallAnswersInsteadOfFailing(t *testing.T) {
	for name, ctx := range map[string]context.Context{
		"generate": context.Background(),
		"stream":   core.WithAnalyzeObserver(context.Background(), ignoreEvents{}),
	} {
		t.Run(name, func(t *testing.T) {
			withAnalyzeLimits(t, 3, true)
			record, result, err := runAnalysis(t, ctx)
			if err != nil {
				t.Fatalf("run failed at the cap: %v", err)
			}
			if result.Finding == nil || !strings.Contains(result.RawResponse, "answer from the evidence so far") {
				t.Fatalf("result = %+v", result)
			}
			if got := record.offered; len(got) != 3 || !got[0] || !got[1] || got[2] {
				t.Fatalf("tools offered per call = %v, want [true true false]", got)
			}
			if got := record.answerNow; len(got) != 3 || got[0] || got[1] || !got[2] {
				t.Fatalf("answer-now note per call = %v, want [false false true]", got)
			}
			if !strings.Contains(record.instruction, "at most 3 model calls") {
				t.Fatalf("system prompt does not name the cap:\n%s", record.instruction)
			}
		})
	}
}

// The note is added to what the model receives, never to the messages the
// graph keeps, so it appears once per call rather than piling up.
func TestWithNoteDoesNotModifyTheInput(t *testing.T) {
	system := schema.SystemMessage("base")
	messages := []*schema.Message{system, schema.UserMessage("q")}
	out := withNote(messages, "note")
	if system.Content != "base" || messages[0] != system {
		t.Fatal("input messages were modified")
	}
	if out[0].Content != "base\n\nnote" || out[1] != messages[1] {
		t.Fatalf("out = %q, %v", out[0].Content, out[1])
	}
	if got := withNote(messages[1:], "note"); got[0] != messages[1] {
		t.Fatal("a conversation without a leading system message was changed")
	}
}
