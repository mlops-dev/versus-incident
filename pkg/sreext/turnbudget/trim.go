package turnbudget

import (
	"github.com/cloudwego/eino/schema"
)

// omittedToolResult replaces a tool result removed to keep the conversation
// within the context limit. It tells the model the evidence existed and how to
// get it back, so the model does not read the gap as an empty result.
const omittedToolResult = `{"omitted":"This earlier tool result was removed to keep the conversation within the model's context limit. Call the tool again if you still need it."}`

// messageBytes is the size of a message as the model receives it, counting
// text, reasoning and tool call arguments. Reasoning is counted even though
// some chat templates leave it out, which makes the estimate err on the side
// of trimming early.
func messageBytes(message *schema.Message) int {
	if message == nil {
		return 0
	}
	size := len(message.Content) + len(message.ReasoningContent)
	for _, call := range message.ToolCalls {
		size += len(call.Function.Name) + len(call.Function.Arguments)
	}
	return size
}

// trimToolResults keeps a conversation within limit bytes by replacing the
// oldest tool results with omittedToolResult. The results of the latest tool
// round are kept, because the next reply is about them; system, user and
// assistant messages are never changed. The input is not modified. When every
// older result is already replaced the conversation is returned as it is, even
// if it is still over the limit.
func trimToolResults(messages []*schema.Message, limit int) (out []*schema.Message, removed int) {
	if limit <= 0 {
		return messages, 0
	}
	total := 0
	for _, message := range messages {
		total += messageBytes(message)
	}
	if total <= limit {
		return messages, 0
	}
	latestRound := len(messages)
	for index := len(messages) - 1; index >= 0; index-- {
		if message := messages[index]; message != nil && message.Role == schema.Assistant && len(message.ToolCalls) > 0 {
			latestRound = index
			break
		}
	}
	out = append([]*schema.Message(nil), messages...)
	for index := 0; index < latestRound && total > limit; index++ {
		message := out[index]
		if message == nil || message.Role != schema.Tool || message.Content == omittedToolResult {
			continue
		}
		replaced := *message
		replaced.Content = omittedToolResult
		out[index] = &replaced
		total -= len(message.Content) - len(omittedToolResult)
		removed++
	}
	if removed == 0 {
		return messages, 0
	}
	return out, removed
}
