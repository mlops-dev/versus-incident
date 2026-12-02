package turnbudget

import (
	"context"
	"time"

	"github.com/cloudwego/eino/adk"
	"github.com/cloudwego/eino/components/model"

	"github.com/VersusControl/versus-incident/pkg/agent/ai/chat"
)

// New returns the middleware for one chat turn. The agent builds a new one for
// every turn, so its counter starts at zero each time.
func New(limits chat.TurnLimits) adk.ChatModelAgentMiddleware {
	return &middleware{
		BaseChatModelAgentMiddleware: &adk.BaseChatModelAgentMiddleware{},
		limits:                       limits,
		contextBytes:                 chatContextBytes,
		budget:                       budget{scope: "chat", maxCalls: limits.MaxModelCalls, modelTimeout: limits.ModelTimeout, now: time.Now},
	}
}

type middleware struct {
	*adk.BaseChatModelAgentMiddleware
	limits       chat.TurnLimits
	contextBytes int
	budget       budget
	trimmed      bool
}

func (m *middleware) BeforeAgent(ctx context.Context, runCtx *adk.ChatModelAgentContext) (context.Context, *adk.ChatModelAgentContext, error) {
	if runCtx != nil && m.limits.MaxModelCalls > 0 {
		runCtx.Instruction = runCtx.Instruction + "\n\n" + budgetNote("This answer", m.limits.MaxModelCalls)
	}
	return ctx, runCtx, nil
}

// WrapModel makes every model call of the turn go through the answer guard.
// The agent passes each call's tools as an option, so a call offering none is
// one made without tools, whichever rule removed them.
func (m *middleware) WrapModel(_ context.Context, inner model.BaseChatModel, _ *adk.ModelContext) (model.BaseChatModel, error) {
	return &answerGuard{inner: inner, scope: "chat", toolsOff: func(opts []model.Option) bool {
		return len(model.GetCommonOptions(&model.Options{}, opts...).Tools) == 0
	}}, nil
}

// BeforeModelRewriteState trims the turn's conversation and withdraws the tools
// when the budget is spent. The agent keeps the rewritten messages as the
// turn's state, so a replaced result stays replaced on later calls.
func (m *middleware) BeforeModelRewriteState(ctx context.Context, state *adk.ChatModelAgentState, _ *adk.ModelContext) (context.Context, *adk.ChatModelAgentState, error) {
	if state != nil {
		if trimmed, removed := trimToolResults(state.Messages, m.contextBytes); removed > 0 {
			state.Messages = trimmed
			if !m.trimmed {
				m.trimmed = true
				logTrim("chat", removed, m.contextBytes)
			}
		}
	}
	if m.budget.next(ctx) && state != nil {
		state.ToolInfos = nil
		state.DeferredToolInfos = nil
	}
	return ctx, state, nil
}
