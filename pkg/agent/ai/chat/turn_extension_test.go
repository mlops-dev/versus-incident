package chat

import (
	"testing"
	"time"

	"github.com/cloudwego/eino/adk"
)

func TestMaxModelCallsDefaultsToTheBuiltInCap(t *testing.T) {
	t.Cleanup(func() { SetMaxModelCalls(0) })
	if got := currentMaxModelCalls(); got != MaxToolIterations {
		t.Fatalf("unset cap = %d, want %d", got, MaxToolIterations)
	}
	SetMaxModelCalls(40)
	if got := currentMaxModelCalls(); got != 40 {
		t.Fatalf("set cap = %d, want 40", got)
	}
	SetMaxModelCalls(-1)
	if got := currentMaxModelCalls(); got != MaxToolIterations {
		t.Fatalf("non-positive cap = %d, want the built-in %d", got, MaxToolIterations)
	}
}

// The installed middleware runs after the built-in one and sees the turn's
// real limits.
func TestTurnMiddlewareReceivesLimitsAndRunsLast(t *testing.T) {
	t.Cleanup(func() { SetTurnMiddleware(nil) })
	var seen TurnLimits
	extra := &adk.BaseChatModelAgentMiddleware{}
	SetTurnMiddleware(func(limits TurnLimits) adk.ChatModelAgentMiddleware {
		seen = limits
		return extra
	})
	limits := TurnLimits{MaxModelCalls: 12, ModelTimeout: time.Minute}
	handlers := turnHandlers(limits)
	if len(handlers) != 2 || handlers[1] != extra {
		t.Fatalf("handlers = %v, want the built-in one followed by the installed one", handlers)
	}
	if _, ok := handlers[0].(*turnMiddleware); !ok {
		t.Fatalf("first handler = %T, want the built-in turn middleware", handlers[0])
	}
	if seen != limits {
		t.Fatalf("factory saw %+v, want %+v", seen, limits)
	}
	SetTurnMiddleware(nil)
	if got := turnHandlers(limits); len(got) != 1 {
		t.Fatalf("handlers after removal = %d, want 1", len(got))
	}
}
