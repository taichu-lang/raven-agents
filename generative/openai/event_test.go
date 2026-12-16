package openai

import (
	"encoding/json"
	"testing"

	"github.com/openai/openai-go/v3/responses"
)

// The cached tokens are part of input_tokens on the wire, and apart from Input in the usage.
func TestToUsageContent(t *testing.T) {
	var usage responses.ResponseUsage
	if err := json.Unmarshal([]byte(`{
		"input_tokens":1000,"input_tokens_details":{"cached_tokens":600,"cache_write_tokens":100},
		"output_tokens":50,"output_tokens_details":{"reasoning_tokens":30},"total_tokens":1050
	}`), &usage); err != nil {
		t.Fatal(err)
	}

	assertUsage(
		t,
		toUsageContent(usage),
		`{"type":"usage","input":300,"output":50,"cache_read":600,"cache_write":100,"reasoning":30,"total":1050}`,
	)
}
