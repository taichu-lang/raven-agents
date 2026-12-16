package claude

import (
	"testing"

	"github.com/anthropics/anthropic-sdk-go"
	"github.com/taichu-lang/raven-agents/generative/underlying"
)

// input_tokens excludes the cached tokens on the wire, as Input does.
func TestUsageChunk(t *testing.T) {
	chunk := usageChunk(&anthropic.Usage{
		InputTokens:              300,
		CacheReadInputTokens:     600,
		CacheCreationInputTokens: 100,
		OutputTokens:             50,
	})

	usage, ok := chunk.Contents[0].(*underlying.UsageContent)
	if !ok {
		t.Fatalf("unexpected content %T", chunk.Contents[0])
	}

	want := underlying.UsageContent{
		Input: 300, Output: 50, CacheRead: 600, CacheWrite: 100,
		Total: 1050,
	}
	if *usage != want {
		t.Fatalf("got %+v, want %+v", *usage, want)
	}
}
