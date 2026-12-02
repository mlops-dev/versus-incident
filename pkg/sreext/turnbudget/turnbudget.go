// Package turnbudget keeps a chat turn within its budget of model calls and
// time, and ends it with an answer instead of an error when the budget runs out.
//
// The agent framework fails a turn when the model asks for another call after
// the last one it may make, and the turn's deadline cuts it off the same way.
// Either way the user gets no answer, even though the evidence gathered up to
// that point was enough to say something useful. This package withdraws the
// tools from the model on its last call, and on the call after which too little
// time is left for another one, so that call can only produce the answer. It
// also tells the model the budget up front so it can plan its tool use.
package turnbudget

import (
	"context"
	"fmt"
	"log"
	"time"

	"github.com/cloudwego/eino/adk"

	"github.com/VersusControl/versus-incident/pkg/agent/ai/chat"
	sreextconfig "github.com/VersusControl/versus-incident/pkg/sreext/config"
)

// The cap and the middleware are installed whether or not the settings load:
// they only make a turn end better, so they belong in every deployment. A
// settings error is reported at startup by the loaders that read the same file.
func init() {
	calls := sreextconfig.DefaultMaxModelCalls
	if root, err := sreextconfig.Load(); err == nil {
		calls = root.Chat.ModelCalls()
	}
	chat.SetMaxModelCalls(calls)
	chat.SetTurnMiddleware(New)
}

// New returns the middleware for one chat turn. The agent builds a new one for
// every turn, so its counter starts at zero each time.
func New(limits chat.TurnLimits) adk.ChatModelAgentMiddleware {
	return &middleware{BaseChatModelAgentMiddleware: &adk.BaseChatModelAgentMiddleware{}, limits: limits, now: time.Now}
}

type middleware struct {
	*adk.BaseChatModelAgentMiddleware
	limits    chat.TurnLimits
	now       func() time.Time
	calls     int
	withdrawn bool
}

// budgetNote is added to the end of the system prompt. It names the real cap,
// so it always matches the configured value.
func budgetNote(calls int) string {
	return fmt.Sprintf(`# Investigation budget
This answer may use at most %d model calls, and each call may request several tools at once. Request independent tools together in one call rather than one after another, and look at what matters most first. When the budget or the time for this answer runs out, the tools are withdrawn: then answer with the evidence gathered so far, and say what you could not check.`, calls)
}

func (m *middleware) BeforeAgent(ctx context.Context, runCtx *adk.ChatModelAgentContext) (context.Context, *adk.ChatModelAgentContext, error) {
	if runCtx != nil && m.limits.MaxModelCalls > 0 {
		runCtx.Instruction = runCtx.Instruction + "\n\n" + budgetNote(m.limits.MaxModelCalls)
	}
	return ctx, runCtx, nil
}

func (m *middleware) BeforeModelRewriteState(ctx context.Context, state *adk.ChatModelAgentState, _ *adk.ModelContext) (context.Context, *adk.ChatModelAgentState, error) {
	m.calls++
	if !m.withdrawn {
		if reason := m.exhausted(ctx); reason != "" {
			m.withdrawn = true
			log.Printf("sreext turn budget: tools withdrawn on model call %d of %d (%s); the model answers with the evidence gathered so far", m.calls, m.limits.MaxModelCalls, reason)
		}
	}
	if m.withdrawn && state != nil {
		state.ToolInfos = nil
		state.DeferredToolInfos = nil
	}
	return ctx, state, nil
}

// exhausted names the budget that leaves this call as the last one, or returns
// "" while another call is still possible.
func (m *middleware) exhausted(ctx context.Context) string {
	if m.limits.MaxModelCalls > 0 && m.calls >= m.limits.MaxModelCalls {
		return "model call budget"
	}
	// The first call always keeps its tools: a run cap shorter than one model
	// call would otherwise remove them before any evidence is gathered. That
	// misconfiguration is warned about at startup.
	if m.calls > 1 && m.limits.ModelTimeout > 0 {
		if deadline, ok := ctx.Deadline(); ok && deadline.Sub(m.now()) < m.limits.ModelTimeout {
			return "time budget"
		}
	}
	return ""
}
