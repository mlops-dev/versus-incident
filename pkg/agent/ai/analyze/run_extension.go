package analyze

import (
	"sync/atomic"
	"time"

	"github.com/cloudwego/eino/components/model"
)

// RunLimits are the bounds of one analyze run, handed to a registered model
// wrapper so it can work within them.
type RunLimits struct {
	// MaxModelCalls is the most model calls one run may make. The run fails
	// when the model asks for tools on the last one.
	MaxModelCalls int
	// ModelTimeout caps one model call; zero means no cap is known.
	ModelTimeout time.Duration
}

var maxModelCalls atomic.Int64

// SetMaxModelCalls replaces the cap on model calls in one run, so an external
// module can size it without editing this package. It takes effect from the
// next run. A non-positive value restores the built-in cap.
func SetMaxModelCalls(calls int) {
	if calls < 0 {
		calls = 0
	}
	maxModelCalls.Store(int64(calls))
}

// currentMaxModelCalls is the cap for the next run. The built-in cap allows
// defaultMaxToolIterations tool rounds plus the call that writes the answer.
func currentMaxModelCalls() int {
	if calls := int(maxModelCalls.Load()); calls > 0 {
		return calls
	}
	return defaultMaxToolIterations + 1
}

type modelWrapperFactory func(model.ToolCallingChatModel, RunLimits) model.ToolCallingChatModel

var modelWrapper atomic.Pointer[modelWrapperFactory]

// SetModelWrapper installs a factory that wraps the model of every analyze
// run. The factory runs once per run, so the model it returns may keep
// per-run state. A nil factory removes it.
func SetModelWrapper(factory func(model.ToolCallingChatModel, RunLimits) model.ToolCallingChatModel) {
	if factory == nil {
		modelWrapper.Store(nil)
		return
	}
	f := modelWrapperFactory(factory)
	modelWrapper.Store(&f)
}

func wrapModel(chatModel model.ToolCallingChatModel, limits RunLimits) model.ToolCallingChatModel {
	if factory := modelWrapper.Load(); factory != nil {
		if wrapped := (*factory)(chatModel, limits); wrapped != nil {
			return wrapped
		}
	}
	return chatModel
}
