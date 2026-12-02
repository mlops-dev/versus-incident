package turnbudget

import (
	"context"
	"sync"
	"time"

	"github.com/cloudwego/eino/components"
	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"

	"github.com/VersusControl/versus-incident/pkg/agent/ai/analyze"
)

// WrapAnalyzeModel wraps the model of one analyze run. The analyze agent uses
// a graph without middleware hooks, so the budget is applied at the model: the
// last call is sent with an empty tool list, which the model treats as having
// no tools to call.
func WrapAnalyzeModel(inner model.ToolCallingChatModel, limits analyze.RunLimits) model.ToolCallingChatModel {
	if inner == nil {
		return nil
	}
	return &analyzeModel{inner: inner, state: &analyzeState{
		note:         budgetNote("This analysis", limits.MaxModelCalls),
		contextBytes: analyzeContextBytes,
		budget:       budget{scope: "analyze", maxCalls: limits.MaxModelCalls, modelTimeout: limits.ModelTimeout, now: time.Now},
	}}
}

// analyzeState is shared by the wrapper and the copies WithTools returns, so a
// run counts every call whichever bound model makes it.
type analyzeState struct {
	mu           sync.Mutex
	note         string
	contextBytes int
	budget       budget
	trimmed      bool
}

type analyzeModel struct {
	inner model.ToolCallingChatModel
	state *analyzeState
}

// guard routes one call through the answer guard. The analyze graph binds the
// tools to the model rather than passing them per call, so only the budget
// takes them away.
func (m *analyzeModel) guard() *answerGuard {
	return &answerGuard{inner: m.inner, scope: "analyze", toolsOff: func([]model.Option) bool {
		m.state.mu.Lock()
		defer m.state.mu.Unlock()
		return m.state.budget.withdrawn
	}}
}

func (m *analyzeModel) prepare(ctx context.Context, messages []*schema.Message, opts []model.Option) ([]*schema.Message, []model.Option) {
	m.state.mu.Lock()
	withdraw := m.state.budget.next(ctx)
	// The graph keeps the full conversation and passes it on every call, so
	// the trim is applied to a copy each time.
	trimmed, removed := trimToolResults(messages, m.state.contextBytes)
	if removed > 0 && !m.state.trimmed {
		m.state.trimmed = true
		logTrim("analyze", removed, m.state.contextBytes)
	}
	m.state.mu.Unlock()
	messages = trimmed
	if withdraw {
		opts = append(append([]model.Option(nil), opts...), model.WithTools(nil))
	}
	return withNote(messages, m.state.note), opts
}

func (m *analyzeModel) Generate(ctx context.Context, messages []*schema.Message, opts ...model.Option) (*schema.Message, error) {
	messages, opts = m.prepare(ctx, messages, opts)
	return m.guard().Generate(ctx, messages, opts...)
}

func (m *analyzeModel) Stream(ctx context.Context, messages []*schema.Message, opts ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	messages, opts = m.prepare(ctx, messages, opts)
	return m.guard().Stream(ctx, messages, opts...)
}

func (m *analyzeModel) WithTools(tools []*schema.ToolInfo) (model.ToolCallingChatModel, error) {
	bound, err := m.inner.WithTools(tools)
	if err != nil {
		return nil, err
	}
	return &analyzeModel{inner: bound, state: m.state}, nil
}

// IsCallbacksEnabled reports what the wrapped model reports. A model that
// emits its own callbacks must not get a second set from the framework, which
// adds them around any model that does not say it handles them.
func (m *analyzeModel) IsCallbacksEnabled() bool {
	return components.IsCallbacksEnabled(m.inner)
}

func (m *analyzeModel) GetType() string {
	if name, ok := components.GetType(m.inner); ok {
		return name
	}
	return "AnalyzeBudget"
}

// withNote returns the messages with the budget note added to the leading
// system message. The input is not modified: the graph keeps it as history.
func withNote(messages []*schema.Message, note string) []*schema.Message {
	if note == "" || len(messages) == 0 || messages[0] == nil || messages[0].Role != schema.System {
		return messages
	}
	out := append([]*schema.Message(nil), messages...)
	system := *messages[0]
	system.Content = system.Content + "\n\n" + note
	out[0] = &system
	return out
}
