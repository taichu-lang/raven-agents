package openai

import (
	"encoding/json"
	"strings"

	"github.com/openai/openai-go/v3/responses"
	"github.com/taichu-lang/raven-agents/generative/underlying"
)

func responsesFinishReason(resp *responses.Response) string {
	switch resp.Status {
	case responses.ResponseStatusCompleted:
		return underlying.FinishReasonDone
	case responses.ResponseStatusIncomplete:
		return resp.IncompleteDetails.Reason
	default:
		return ""
	}
}

// streamEventToResponse parses the stream event, returns `usage` (if exists), chunk.
func streamEventToResponse(
	event responses.ResponseStreamEventUnion,
) (*underlying.ResponseChunk, *underlying.ResponseChunk) {
	switch e := event.AsAny().(type) {
	case responses.ResponseTextDeltaEvent:
		return nil, &underlying.ResponseChunk{
			ID:       e.ItemID,
			Type:     underlying.ResponseChunkTypeDelta,
			Role:     underlying.RoleAssistant,
			Contents: underlying.MessageContents{underlying.NewTextContent(e.Delta)},
		}

	// The Responses API streams two kinds of reasoning deltas:
	// - response.reasoning_text.delta: the raw chain-of-thought tokens, only sent when the request includes
	//   "reasoning.text"; verbose and unpolished, it is not meant for end users, so it is deliberately not
	//   consumed here.
	// - response.reasoning_summary_text.delta: a condensed, human-readable summary of the reasoning, enabled
	//   via the reasoning.summary request option; this is what user-facing agents display (ex: ChatGPT's
	//   "thinking" section), so it is the one handled below.

	// Some providers (ex: qwen3.8-max) don't support encrypted_content, so with thinking mode enabled they only
	// output the reasoning summary, which is also delivered via the response.reasoning_text.delta event.
	// TODO(Leo): determine how to detect the form in which a model outputs its reasoning (raw text vs summary),
	// so the two events can be handled accordingly.
	case responses.ResponseReasoningTextDeltaEvent:
		return nil, &underlying.ResponseChunk{
			ID:       e.ItemID,
			Type:     underlying.ResponseChunkTypeReasoningDelta,
			Role:     underlying.RoleAssistant,
			Contents: underlying.MessageContents{underlying.NewTextContent(e.Delta)},
		}

	case responses.ResponseReasoningSummaryTextDeltaEvent:
		return nil, &underlying.ResponseChunk{
			ID:       e.ItemID,
			Type:     underlying.ResponseChunkTypeReasoningDelta,
			Role:     underlying.RoleAssistant,
			Contents: underlying.MessageContents{underlying.NewTextContent(e.Delta)},
		}

	case responses.ResponseOutputItemDoneEvent:
		// One item is completed, no usage.

	case responses.ResponseCompletedEvent:
		return responseToChunks(&e.Response)

	// The response was cut, ex: by max_output_tokens. It comes in place of the completed event, and its tokens
	// are billed as well.
	case responses.ResponseIncompleteEvent:
		return responseToChunks(&e.Response)
	}

	return nil, nil
}

// responseToChunks converts a finished response, streamed or not, returns `usage` (if exists), `final`.
func responseToChunks(response *responses.Response) (*underlying.ResponseChunk, *underlying.ResponseChunk) {
	// TODO(Leo): handle annotations.
	final := &underlying.ResponseChunk{
		ID:           response.ID,
		Type:         underlying.ResponseChunkTypeFinal,
		Role:         underlying.RoleAssistant,
		FinishReason: responsesFinishReason(response),
	}
	for _, output := range response.Output {
		switch item := output.AsAny().(type) {
		case responses.ResponseOutputMessage:
			final.Contents = responsesToMessageContents(item.Content, final.Contents)

		case responses.ResponseFunctionToolCall:
			// The arguments of a call the response was cut in are not valid json: the call cannot run, nor be
			// sent back to a model.
			if item.Status == responses.ResponseFunctionToolCallStatusIncomplete {
				continue
			}

			final.Contents = append(
				final.Contents,
				underlying.NewToolCallContent(item.CallID, item.Name, item.Namespace, item.Arguments),
			)

		case responses.ResponseReasoningItem:
			final.Contents = append(final.Contents, reasoningItemToContent(item))

		// There is no dedicated tool search SSE delta event: a client-executed search only surfaces as an
		// output item of the completed response.
		case responses.ResponseToolSearchCall:
			final.Contents = append(final.Contents, toolSearchCallToContent(item))
		}
	}

	// Do not append usage to the contents of message chunk, as consumers of those chunks are different.
	usage := toUsageContent(response.Usage)
	if usage == nil {
		return nil, final
	}

	return &underlying.ResponseChunk{
		Type:     underlying.ResponseChunkTypeUsage,
		Role:     underlying.RoleAssistant,
		Contents: underlying.MessageContents{usage},
	}, final
}

func responsesToMessageContents(
	outputs []responses.ResponseOutputMessageContentUnion,
	contents underlying.MessageContents,
) underlying.MessageContents {
	for _, c := range outputs {
		switch c := c.AsAny().(type) {
		case responses.ResponseOutputText:
			text := underlying.NewTextContent(c.Text)
			contents = append(contents, text)
		}
	}

	return contents
}

// toolSearchCallToContent converts a tool_search_call output item. The SDK decodes the untyped Arguments field
// via gjson, losing the byte-exact JSON, so the raw wire text is captured first and re-marshalling the decoded
// value is only the fallback.
func toolSearchCallToContent(call responses.ResponseToolSearchCall) *underlying.ToolSearchCallContent {
	var args json.RawMessage
	if call.JSON.Arguments.Valid() {
		args = json.RawMessage(call.JSON.Arguments.Raw())
	} else if call.Arguments != nil {
		args, _ = json.Marshal(call.Arguments)
	}

	return underlying.NewToolSearchCallContent(call.ID, call.CallID, args)
}

// reasoningItemToContent converts a completed reasoning item of a finished response. The summary
// parts are joined into Summary for display (ex: replaying the "thinking" section from persisted history)
// and round-trip back to the API as summary parts on subsequent turns. The item ID and the encrypted content
// also round-trip: the encrypted content is the opaque payload the model needs to keep its reasoning context.
func reasoningItemToContent(item responses.ResponseReasoningItem) *underlying.ReasoningContent {
	var sb strings.Builder
	for _, part := range item.Summary {
		sb.WriteString(part.Text)
	}

	content := underlying.NewReasoningContent(item.ID, sb.String())
	content.EncryptedContent = item.EncryptedContent
	return content
}

func toUsageContent(usage responses.ResponseUsage) *underlying.UsageContent {
	if usage.InputTokens == 0 && usage.OutputTokens == 0 {
		return nil
	}

	// The api counts the cached tokens in the input, while they are priced apart.
	cacheRead, cacheWrite := usage.InputTokensDetails.CachedTokens, usage.InputTokensDetails.CacheWriteTokens

	return &underlying.UsageContent{
		Input:      max(usage.InputTokens-cacheRead-cacheWrite, 0),
		Output:     usage.OutputTokens,
		CacheRead:  cacheRead,
		CacheWrite: cacheWrite,
		Reasoning:  usage.OutputTokensDetails.ReasoningTokens,
		Total:      usage.TotalTokens,
	}
}
