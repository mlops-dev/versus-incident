package chat

import (
	"sync/atomic"
	"time"

	"github.com/cloudwego/eino/adk"
)

// TurnLimits are the bounds of one chat turn, handed to a registered turn
// middleware so it can work within them.
type TurnLimits struct {
	// MaxModelCalls is the most model calls one turn may make. The turn fails
	// when the model asks for another call after the last one.
	MaxModelCalls int
	// ModelTimeout caps one model call; zero means no cap is known.
	ModelTimeout time.Duration
}

var maxModelCalls atomic.Int64

// SetMaxModelCalls replaces the cap on model calls in one turn, so an external
// module can size it without editing this package. It takes effect from the
// next turn. A non-positive value restores MaxToolIterations.
func SetMaxModelCalls(calls int) {
	if calls <= 0 {
		calls = 0
	}
	maxModelCalls.Store(int64(calls))
}

func currentMaxModelCalls() int {
	if calls := int(maxModelCalls.Load()); calls > 0 {
		return calls
	}
	return MaxToolIterations
}

type turnMiddlewareFactory func(TurnLimits) adk.ChatModelAgentMiddleware

var turnMiddlewareProvider atomic.Pointer[turnMiddlewareFactory]

// SetTurnMiddleware installs a factory for a middleware added to every chat
// turn after the built-in ones. The factory runs once per turn, so the
// middleware it returns may keep per-turn state. A nil factory removes it.
func SetTurnMiddleware(factory func(TurnLimits) adk.ChatModelAgentMiddleware) {
	if factory == nil {
		turnMiddlewareProvider.Store(nil)
		return
	}
	f := turnMiddlewareFactory(factory)
	turnMiddlewareProvider.Store(&f)
}

// turnHandlers returns the built-in middleware followed by the installed one.
func turnHandlers(limits TurnLimits) []adk.ChatModelAgentMiddleware {
	handlers := []adk.ChatModelAgentMiddleware{&turnMiddleware{BaseChatModelAgentMiddleware: &adk.BaseChatModelAgentMiddleware{}}}
	if factory := turnMiddlewareProvider.Load(); factory != nil {
		if extra := (*factory)(limits); extra != nil {
			handlers = append(handlers, extra)
		}
	}
	return handlers
}
