package turnbudget

import (
	"context"
	"errors"
	"io"
	"log"
	"strings"

	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"
)

// emptyReplyRetries is how many more times a call is made when the model ends
// a reply with neither text nor a tool call. A reasoning model does this when
// its thinking runs into a repetition loop and stops: measured against
// inkling-2-mini with tool results in the conversation, about 1 final answer in
// 12 to 1 in 24 came back this way. The repeat is an ordinary new sample, so
// two more tries make an empty turn rare without much added latency.
const emptyReplyRetries = 2

// answerNowNote is sent as the last message of a call made without tools. The
// base prompt tells the model to start by calling tools; a model that is not
// told that none are available plans another tool call and stops with an empty
// reply, and asking again ends the same way.
//
// It is a user message after the last tool result rather than part of the
// system message: after a long run of tool results inkling-2-mini kept
// replying with nothing when the instruction sat in the system message (11 of
// 12 empty after 40 tool rounds), and answered every time when the same text
// came last (12 of 12).
const answerNowNote = `No tools are available for this reply. Do not plan or announce more tool calls. Write the final answer for me now, from the evidence already gathered in this conversation, and say what you could not check.`

// answerGuard makes one model call produce something the agent can use. On a
// call without tools it tells the model to answer, and drops any tool call
// from the reply: the tools still exist in the agent, so a call made then
// would run and could push the turn past its last allowed call. It repeats a
// call whose reply is still empty.
type answerGuard struct {
	inner model.BaseChatModel
	scope string
	// toolsOff reports whether a call with these options is made without
	// tools.
	toolsOff func(opts []model.Option) bool
}

func (g *answerGuard) Generate(ctx context.Context, messages []*schema.Message, opts ...model.Option) (*schema.Message, error) {
	off := g.toolsOff != nil && g.toolsOff(opts)
	if off {
		messages = withAnswerNow(messages)
	}
	for attempt := 0; ; attempt++ {
		reply, err := g.inner.Generate(ctx, messages, opts...)
		if err != nil {
			return reply, err
		}
		reply = dropToolCalls(reply, off)
		if usable(reply) || attempt >= emptyReplyRetries || ctx.Err() != nil {
			return reply, nil
		}
		g.logRetry(attempt)
	}
}

func (g *answerGuard) Stream(ctx context.Context, messages []*schema.Message, opts ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	off := g.toolsOff != nil && g.toolsOff(opts)
	if off {
		messages = withAnswerNow(messages)
	}
	first, err := g.inner.Stream(ctx, messages, opts...)
	if err != nil {
		return nil, err
	}
	reader, writer := schema.Pipe[*schema.Message](8)
	go func() {
		defer writer.Close()
		current := first
		for attempt := 0; ; attempt++ {
			got, ok := forward(current, writer, off)
			if !ok || got || attempt >= emptyReplyRetries || ctx.Err() != nil {
				return
			}
			g.logRetry(attempt)
			next, err := g.inner.Stream(ctx, messages, opts...)
			if err != nil {
				// The empty reply already sent stands; the agent reports it.
				return
			}
			current = next
		}
	}()
	return reader, nil
}

// forward copies one reply stream, without tool calls when off, to writer and reports whether it carried
// text or a tool call. ok is false when the copy stopped early, because the
// stream failed or the reader went away; nothing more is sent then.
func forward(stream *schema.StreamReader[*schema.Message], writer *schema.StreamWriter[*schema.Message], off bool) (got bool, ok bool) {
	defer stream.Close()
	for {
		chunk, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			return got, true
		}
		if err != nil {
			writer.Send(nil, err)
			return got, false
		}
		chunk = dropToolCalls(chunk, off)
		got = got || usable(chunk)
		if closed := writer.Send(chunk, nil); closed {
			return got, false
		}
	}
}

func dropToolCalls(message *schema.Message, off bool) *schema.Message {
	if !off || message == nil || len(message.ToolCalls) == 0 {
		return message
	}
	copied := *message
	copied.ToolCalls = nil
	return &copied
}

func (g *answerGuard) logRetry(attempt int) {
	log.Printf("sreext turn budget: %s model reply had no text and no tool call; asking again (%d of %d)", g.scope, attempt+1, emptyReplyRetries)
}

// withAnswerNow returns the messages with answerNowNote added as the last
// message. The input is not modified: the agent keeps it as the turn's state,
// and the note belongs only to this call.
func withAnswerNow(messages []*schema.Message) []*schema.Message {
	out := make([]*schema.Message, 0, len(messages)+1)
	out = append(out, messages...)
	return append(out, schema.UserMessage(answerNowNote))
}

// usable reports a reply the agent can act on: text to show, or a tool call
// to run. Reasoning alone is neither.
func usable(message *schema.Message) bool {
	return message != nil && (strings.TrimSpace(message.Content) != "" || len(message.ToolCalls) > 0)
}
