package turnbudget

import (
	"context"
	"time"

	"github.com/cloudwego/eino/adk"

	"github.com/VersusControl/versus-incident/pkg/agent/ai/chat"
)

// New returns the middleware for one chat turn. The agent builds a new one for
// every turn, so its counter starts at zero each time.
func New(limits chat.TurnLimits) adk.ChatModelAgentMiddleware {
	return &middleware{
		BaseChatModelAgentMiddleware: &adk.BaseChatModelAgentMiddleware{},
		limits:                       limits,
		budget:                       budget{scope: "chat", maxCalls: limits.MaxModelCalls, modelTimeout: limits.ModelTimeout, now: time.Now},
	}
}

type middleware struct {
	*adk.BaseChatModelAgentMiddleware
	limits chat.TurnLimits
	budget budget
}

func (m *middleware) BeforeAgent(ctx context.Context, runCtx *adk.ChatModelAgentContext) (context.Context, *adk.ChatModelAgentContext, error) {
	if runCtx != nil && m.limits.MaxModelCalls > 0 {
		runCtx.Instruction = runCtx.Instruction + "\n\n" + budgetNote("This answer", m.limits.MaxModelCalls)
	}
	return ctx, runCtx, nil
}

func (m *middleware) BeforeModelRewriteState(ctx context.Context, state *adk.ChatModelAgentState, _ *adk.ModelContext) (context.Context, *adk.ChatModelAgentState, error) {
	if m.budget.next(ctx) && state != nil {
		state.ToolInfos = nil
		state.DeferredToolInfos = nil
	}
	return ctx, state, nil
}
