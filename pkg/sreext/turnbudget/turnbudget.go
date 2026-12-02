// Package turnbudget keeps a chat turn or an analyze run within its budget of
// model calls and time, and ends it with an answer instead of an error when the
// budget runs out.
//
// The agent framework fails a turn when the model asks for tools on the last
// call it may make, and the turn's deadline cuts it off the same way. Either
// way the user gets no answer, even though the evidence gathered up to that
// point was enough to say something useful. This package withdraws the tools
// from the model on its last call, and on the call after which too little time
// is left for another one, so that call can only produce the answer. It also
// tells the model the budget up front so it can plan its tool use.
package turnbudget

import (
	"context"
	"fmt"
	"log"
	"time"

	"github.com/VersusControl/versus-incident/pkg/agent/ai/analyze"
	"github.com/VersusControl/versus-incident/pkg/agent/ai/chat"
	sreextconfig "github.com/VersusControl/versus-incident/pkg/sreext/config"
)

// The caps and hooks are installed whether or not the settings load: they only
// make a turn end better, so they belong in every deployment. A settings error
// is reported at startup by the loaders that read the same file.
func init() {
	chatCalls, analyzeCalls := sreextconfig.DefaultMaxModelCalls, sreextconfig.DefaultAnalyzeMaxModelCalls
	if root, err := sreextconfig.Load(); err == nil {
		chatCalls, analyzeCalls = root.Chat.ModelCalls(), root.Analyze.ModelCalls()
		chatContextBytes, analyzeContextBytes = root.Chat.ContextBytes(), root.Analyze.ContextBytes()
	}
	chat.SetMaxModelCalls(chatCalls)
	chat.SetTurnMiddleware(New)
	analyze.SetMaxModelCalls(analyzeCalls)
	analyze.SetModelWrapper(WrapAnalyzeModel)
}

// The context bounds, in bytes, for chat turns and analyze runs. They are read
// once at startup; tests set them directly.
var (
	chatContextBytes    = sreextconfig.DefaultMaxContextBytes
	analyzeContextBytes = sreextconfig.DefaultMaxContextBytes
)

// logTrim reports the first trim of a turn or run.
func logTrim(scope string, removed, limit int) {
	log.Printf("sreext turn budget: %s conversation passed %d bytes; replaced %d earlier tool results with a notice", scope, limit, removed)
}

// budget counts the model calls of one turn or run and decides when the tools
// are withdrawn. It is used by one turn at a time; the agents call the model
// sequentially within a turn.
type budget struct {
	scope        string
	maxCalls     int
	modelTimeout time.Duration
	now          func() time.Time
	calls        int
	withdrawn    bool
}

// next records one model call and reports whether that call must be made
// without tools.
func (b *budget) next(ctx context.Context) bool {
	b.calls++
	if !b.withdrawn {
		if reason := b.exhausted(ctx); reason != "" {
			b.withdrawn = true
			log.Printf("sreext turn budget: %s tools withdrawn on model call %d of %d (%s); the model answers with the evidence gathered so far", b.scope, b.calls, b.maxCalls, reason)
		}
	}
	return b.withdrawn
}

// exhausted names the budget that leaves this call as the last one, or returns
// "" while another call is still possible.
func (b *budget) exhausted(ctx context.Context) string {
	if b.maxCalls > 0 && b.calls >= b.maxCalls {
		return "model call budget"
	}
	// The first call always keeps its tools: a run cap shorter than one model
	// call would otherwise remove them before any evidence is gathered. That
	// misconfiguration is warned about at startup.
	if b.calls > 1 && b.modelTimeout > 0 {
		if deadline, ok := ctx.Deadline(); ok && deadline.Sub(b.now()) < b.modelTimeout {
			return "time budget"
		}
	}
	return ""
}

// budgetNote is added to the end of the system prompt. It names the real cap,
// so it always matches the configured value.
func budgetNote(subject string, calls int) string {
	return fmt.Sprintf(`# Investigation budget
%s may use at most %d model calls, and each call may request several tools at once. Request independent tools together in one call rather than one after another, and look at what matters most first. When the budget or the time runs out, the tools are withdrawn: then answer with the evidence gathered so far, and say what you could not check.`, subject, calls)
}
