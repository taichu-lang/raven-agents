package underlying

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
)

type lookupTool struct{}

func (lookupTool) Name() string        { return "lookup" }
func (lookupTool) Description() string { return "looks up a word" }

func (lookupTool) InSchema() *jsonschema.Schema {
	return &jsonschema.Schema{Type: "object", Required: []string{"word"}}
}

func (lookupTool) OutSchema() *jsonschema.Schema {
	return &jsonschema.Schema{Type: "string"}
}

// A request survives the wire: it encodes to the same document after it is decoded.
func TestGenerateRequestRoundTrip(t *testing.T) {
	toolResult := NewToolResultContent("call_1", "lookup", "found", false)
	toolResult.Media = []*MediaContent{NewMediaReference("med_3", MediaTypeImagePNG, "a cat")}

	request := &GenerateRequest{
		Model:        "m",
		Instructions: "be brief",
		Messages: []*Message{
			NewMessage(RoleUser, MessageContents{
				NewSummaryContent("earlier"),
				NewTextContent("hi"),
				NewMediaContentFromData(MediaTypeImagePNG, []byte("img")),
				maskMedia(NewMediaReference("med_2", MediaTypeImagePNG, "")),
			}),
			NewMessage(RoleAssistant, MessageContents{
				&ReasoningContent{ID: "rs_1", Summary: "thinking", EncryptedContent: "opaque"},
				NewToolCallContent("call_1", "lookup", "", `{"word":"cat"}`),
				NewToolSearchCallContent("ts_1", "call_2", json.RawMessage(`{"query":"x"}`)),
			}),
			NewMessage(RoleTool, MessageContents{
				toolResult,
				NewToolSearchResultContent("call_2", []*ToolDefinition{{Name: "found"}}),
			}),
		},
		Tools:            Tools{lookupTool{}},
		Stream:           true,
		GenerationConfig: &GenerationConfig{ReasoningLevel: ReasoningLevelLow, MaxOutputTokens: 100},
		ResponseFormat: []*ResponseFormat{
			{Type: ResponseFormatText, Name: "Out", Schema: &jsonschema.Schema{Type: "object"}},
		},
	}

	encoded, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}

	var decoded GenerateRequest
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatal(err)
	}

	if err := decoded.Validate(); err != nil {
		t.Fatalf("the decoded request is refused: %v", err)
	}

	again, err := json.Marshal(&decoded)
	if err != nil {
		t.Fatal(err)
	}

	if string(again) != string(encoded) {
		t.Errorf("round trip\n got %s\nwant %s", again, encoded)
	}

	if _, mask := decoded.Images(); mask == nil || mask.URI != MediaURIScheme+"med_2" {
		t.Errorf("mask = %+v", mask)
	}

	if len(decoded.Tools) != 1 || decoded.Tools[0].Name() != "lookup" ||
		decoded.Tools[0].Description() != "looks up a word" || decoded.Tools[0].InSchema().Type != "object" {
		t.Errorf("tools = %+v", decoded.Tools)
	}
}

func TestGenerateRequestWithoutToolsOmitsThem(t *testing.T) {
	encoded, err := json.Marshal(&GenerateRequest{Model: "m"})
	if err != nil {
		t.Fatal(err)
	}

	if strings.Contains(string(encoded), "tools") {
		t.Errorf("encoded = %s", encoded)
	}
}

func TestGenerateRequestValidate(t *testing.T) {
	const user = `"messages":[{"role":"user","contents":[{"type":"text","text":"hi"}]}]`

	tests := []struct {
		name    string
		request string
		wantErr string
	}{
		{name: "minimal", request: `{"model":"m",` + user + `}`},
		{name: "no model", request: `{` + user + `}`, wantErr: "model is required"},
		{name: "no message", request: `{"model":"m"}`, wantErr: "messages are required"},
		{name: "null message", request: `{"model":"m","messages":[null]}`, wantErr: "null message"},
		{name: "unnamed tool", request: `{"model":"m",` + user + `,"tools":[{}]}`, wantErr: "name is required"},
		{
			name:    "reasoning level",
			request: `{"model":"m",` + user + `,"generation_config":{"reasoning_level":"extreme"}}`,
			wantErr: "unknown reasoning level",
		},
		{
			name:    "max output tokens",
			request: `{"model":"m",` + user + `,"generation_config":{"max_output_tokens":-1}}`,
			wantErr: "must not be negative",
		},
		{
			name:    "text format without schema",
			request: `{"model":"m",` + user + `,"response_format":[{"type":"text"}]}`,
			wantErr: "schema is required",
		},
		{
			name:    "unknown format",
			request: `{"model":"m",` + user + `,"response_format":[{"type":"audio"}]}`,
			wantErr: "unknown type",
		},
		{
			name:    "two image formats",
			request: `{"model":"m",` + user + `,"response_format":[{"type":"image"},{"type":"image"}]}`,
			wantErr: "more than one image format",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var request GenerateRequest
			if err := json.Unmarshal([]byte(tt.request), &request); err != nil {
				t.Fatal(err)
			}

			err := request.Validate()
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}

			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("expected error containing %q, got %v", tt.wantErr, err)
			}
		})
	}
}
