package openai

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/taichu-lang/raven-agents/generative/underlying"
)

const testUsage = `"usage":{"input_tokens":10,"output_tokens":5,"total_tokens":15}`

// generateText runs a text generation against a server answering body, returns the chunks and the request body.
func generateText(
	t *testing.T,
	body string,
	input *underlying.GenerateRequest,
) ([]*underlying.ResponseChunk, map[string]any, error) {
	t.Helper()

	sent := make(map[string]any)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&sent); err != nil {
			t.Error(err)
		}

		contentType := "application/json"
		if input.Stream {
			contentType = "text/event-stream"
		}
		w.Header().Set("Content-Type", contentType)
		fmt.Fprint(w, body)
	}))
	defer server.Close()

	provider := NewProvider(&underlying.ProviderOptions{
		BaseURL: server.URL,
		Catalog: &underlying.Catalog{
			ID:        "model-a",
			Reasoning: true,
			ReasoningOptions: []underlying.ReasoningOption{
				{Type: "effort", Values: []string{"minimal", "medium", "high"}},
			},
		},
	})

	input.Messages = []*underlying.Message{
		underlying.NewMessage(underlying.RoleUser, underlying.MessageContents{underlying.NewTextContent("hi")}),
	}

	chunks := make([]*underlying.ResponseChunk, 0)
	for chunk, err := range provider.Generate(t.Context(), input) {
		if err != nil {
			return chunks, sent, err
		}
		chunks = append(chunks, chunk)
	}

	return chunks, sent, nil
}

func assertUsageThenFinal(t *testing.T, chunks []*underlying.ResponseChunk) *underlying.ResponseChunk {
	t.Helper()
	if len(chunks) != 2 || chunks[0].Type != underlying.ResponseChunkTypeUsage ||
		chunks[1].Type != underlying.ResponseChunkTypeFinal {
		t.Fatalf("chunks = %+v, want the usage then the final one", chunks)
	}

	if usage := chunks[0].Contents[0].(*underlying.UsageContent); usage.Total != 15 {
		t.Errorf("usage = %+v", usage)
	}

	return chunks[1]
}

func TestGenerationConfigIsSent(t *testing.T) {
	body := `{"id":"resp_1","status":"completed","output":[],` + testUsage + `}`

	_, sent, err := generateText(t, body, &underlying.GenerateRequest{
		GenerationConfig: &underlying.GenerationConfig{
			ReasoningLevel:  underlying.ReasoningLevelLow,
			MaxOutputTokens: 100,
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	// The model lists no low effort: minimal and medium are as close, the lesser one wins.
	reasoning, _ := sent["reasoning"].(map[string]any)
	if reasoning["effort"] != "minimal" || sent["max_output_tokens"] != float64(100) {
		t.Errorf("sent = %v", sent)
	}

	_, sent, err = generateText(t, body, &underlying.GenerateRequest{})
	if err != nil {
		t.Fatal(err)
	}

	for _, key := range []string{"reasoning", "max_output_tokens"} {
		if value, ok := sent[key]; ok {
			t.Errorf("%s = %v is sent without a generation config", key, value)
		}
	}
}

// A blocking response is one message, whatever the number of its output items.
func TestBlockingResponseIsOneFinalChunk(t *testing.T) {
	chunks, _, err := generateText(t, `{"id":"resp_1","status":"completed","output":[
		{"type":"reasoning","id":"rs_1","summary":[{"type":"summary_text","text":"thinking"}]},
		{"type":"message","id":"msg_1","role":"assistant","status":"completed",
			"content":[{"type":"output_text","text":"hello","annotations":[]}]},
		{"type":"function_call","id":"fc_1","call_id":"call_1","name":"lookup","arguments":"{}","status":"completed"}
	],`+testUsage+`}`, &underlying.GenerateRequest{})
	if err != nil {
		t.Fatal(err)
	}

	final := assertUsageThenFinal(t, chunks)
	if final.ID != "resp_1" || final.FinishReason != underlying.FinishReasonDone || len(final.Contents) != 3 {
		t.Fatalf("final = %+v", final)
	}

	if reasoning, ok := final.Contents[0].(*underlying.ReasoningContent); !ok ||
		reasoning.Summary != "thinking" {
		t.Errorf("reasoning = %+v", final.Contents[0])
	}

	if final.Contents.CollectText() != "hello" {
		t.Errorf("text = %q", final.Contents.CollectText())
	}

	if call, ok := final.Contents[2].(*underlying.ToolCallContent); !ok || call.ID != "call_1" {
		t.Errorf("tool call = %+v", final.Contents[2])
	}
}

func TestFailedResponse(t *testing.T) {
	response := `{"id":"resp_1","status":"failed","error":{"code":"server_error","message":"overloaded"},"output":[]}`
	bodies := map[bool]string{
		false: response,
		true: "event: response.failed\n" +
			`data: {"type":"response.failed","sequence_number":1,"response":` + response + "}\n\n",
	}
	for stream, body := range bodies {
		t.Run(fmt.Sprintf("stream=%t", stream), func(t *testing.T) {
			chunks, _, err := generateText(t, body, &underlying.GenerateRequest{Stream: stream})
			if err == nil || !strings.Contains(err.Error(), "overloaded") || len(chunks) != 0 {
				t.Errorf("chunks = %+v, err = %v", chunks, err)
			}
		})
	}
}

// A response cut by max_output_tokens ends with response.incomplete: its text and its usage must not be lost,
// while the call it was cut in is dropped.
func TestIncompleteResponse(t *testing.T) {
	response := `{"id":"resp_1","status":"incomplete","incomplete_details":{"reason":"max_output_tokens"},"output":[` +
		`{"type":"message","id":"msg_1","role":"assistant","status":"completed",` +
		`"content":[{"type":"output_text","text":"hel","annotations":[]}]},` +
		`{"type":"function_call","id":"fc_1","call_id":"call_1","name":"lookup","arguments":"{\"wo","status":"incomplete"}` +
		`],` + testUsage + `}`

	bodies := map[bool]string{
		false: response,
		true: "event: response.incomplete\n" +
			`data: {"type":"response.incomplete","sequence_number":1,"response":` + response + "}\n\n",
	}
	for stream, body := range bodies {
		t.Run(fmt.Sprintf("stream=%t", stream), func(t *testing.T) {
			chunks, _, err := generateText(t, body, &underlying.GenerateRequest{Stream: stream})
			if err != nil {
				t.Fatal(err)
			}

			final := assertUsageThenFinal(t, chunks)
			if final.FinishReason != "max_output_tokens" || len(final.Contents) != 1 ||
				final.Contents.CollectText() != "hel" {
				t.Errorf("final = %+v", final)
			}
		})
	}
}
