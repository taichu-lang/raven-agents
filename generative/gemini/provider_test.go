package gemini

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/taichu-lang/raven-agents/generative/underlying"
	"github.com/taichu-lang/raven-agents/tool"
	"github.com/taichu-lang/raven-agents/tool/functool"
)

type searchInput struct {
	Query string `json:"query" jsonschema:"What to look for."`
}

func newTestTool(t *testing.T, name string) tool.SchemaTool {
	t.Helper()

	created, err := functool.New(functool.Config{Name: name, Description: "Describes " + name},
		func(context.Context, searchInput) (string, error) { return "ok", nil })
	if err != nil {
		t.Fatal(err)
	}

	return created
}

// testServer answers the n-th request with the n-th response and records the decoded request bodies.
func testServer(t *testing.T, contentType string, responses ...string) (*Provider, *[]map[string]any) {
	t.Helper()

	requests := make([]map[string]any, 0)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/gateway/v1beta/interactions" || r.Header.Get("Authorization") != "Bearer key" {
			t.Errorf("unexpected request %s, authorization %q", r.URL.Path, r.Header.Get("Authorization"))
		}

		decoder := json.NewDecoder(r.Body)
		decoder.UseNumber()
		var body map[string]any
		if err := decoder.Decode(&body); err != nil {
			t.Errorf("decode request: %v", err)
		}

		requests = append(requests, body)
		w.Header().Set("Content-Type", contentType)
		_, _ = io.WriteString(w, responses[len(requests)-1])
	}))
	t.Cleanup(server.Close)

	return NewProvider(&underlying.ProviderOptions{
		ApiKey:       "key",
		Instructions: "Be brief.",
		ChatURL:      server.URL + "/gateway/v1beta/interactions",
		Catalog:      &underlying.Catalog{ID: "gemini-4-argon", Lab: underlying.LabGoogle, Reasoning: true},
	}), &requests
}

func sse(events ...string) string {
	var sb strings.Builder
	for _, event := range events {
		fmt.Fprintf(&sb, "data: %s\n\n", event)
	}

	return sb.String() + "data: [DONE]\n\n"
}

func userMessage(text string) *underlying.Message {
	return underlying.NewMessage(
		underlying.RoleUser,
		underlying.MessageContents{underlying.NewTextContent(text)},
	)
}

func collect(t *testing.T, stream underlying.ResponseStream) []*underlying.ResponseChunk {
	t.Helper()

	chunks := make([]*underlying.ResponseChunk, 0)
	for chunk, err := range stream {
		if err != nil {
			t.Fatal(err)
		}

		chunks = append(chunks, chunk)
	}

	return chunks
}

func assertJSON(t *testing.T, got any, want string) {
	t.Helper()

	encoded, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}

	// Sort the keys, and keep the numbers as they were written.
	normalize := func(data string) string {
		decoder := json.NewDecoder(strings.NewReader(data))
		decoder.UseNumber()
		var value any
		if err := decoder.Decode(&value); err != nil {
			t.Fatal(err)
		}

		normalized, _ := json.Marshal(value)
		return string(normalized)
	}

	if got, want := normalize(string(encoded)), normalize(want); got != want {
		t.Fatalf("unexpected json\n got: %s\nwant: %s", got, want)
	}
}

func TestStreamThoughtTextAndToolCall(t *testing.T) {
	provider, _ := testServer(t, "text/event-stream", sse(
		`{"event_type":"interaction.created","interaction":{"id":"i1","status":"in_progress"}}`,
		`{"event_type":"step.start","index":0,"step":{"type":"thought","signature":"","summary":[{"type":"text","text":"Let "}]}}`,
		`{"event_type":"step.delta","index":0,"delta":{"type":"thought_summary","content":{"type":"text","text":"me think"}}}`,
		`{"event_type":"step.delta","index":0,"delta":{"type":"thought_signature","signature":"sig"}}`,
		`{"event_type":"step.stop","index":0}`,
		`{"event_type":"step.start","index":1,"step":{"type":"model_output"}}`,
		`{"event_type":"step.delta","index":1,"delta":{"type":"text","text":"Hello"}}`,
		`{"event_type":"step.stop","index":1}`,
		`{"event_type":"step.start","index":2,"step":{"type":"function_call","id":"c1","name":"weather","arguments":{}}}`,
		`{"event_type":"step.delta","index":2,"delta":{"type":"arguments_delta","arguments":"{\"city\":"}}`,
		`{"event_type":"step.delta","index":2,"delta":{"type":"arguments_delta","arguments":"9007199254740993}"}}`,
		`{"event_type":"step.stop","index":2}`,
		`{"event_type":"step.start","index":3,"step":{"type":"function_call","id":"c2","name":"tool_search","arguments":{"query":"pdf"}}}`,
		`{"event_type":"step.stop","index":3}`,
		`{"event_type":"interaction.completed","interaction":{"id":"i1","status":"requires_action","usage":{"total_input_tokens":62,"total_cached_tokens":10,"total_output_tokens":171,"total_thought_tokens":297,"total_tokens":530}}}`,
	))

	chunks := collect(
		t,
		provider.Generate(
			t.Context(),
			&underlying.GenerateRequest{Messages: []*underlying.Message{userMessage("hi")}},
		),
	)
	assertJSON(t, chunks, `[
		{"id":"i1","role":"assistant","contents":[{"text":"Let ","type":"text"}],"type":"reasoning.delta"},
		{"id":"i1","role":"assistant","contents":[{"text":"me think","type":"text"}],"type":"reasoning.delta"},
		{"id":"i1","role":"assistant","contents":[{"text":"Hello","type":"text"}],"type":"delta"},
		{"id":"","role":"assistant","contents":[
			{"input":52,"output":468,"total":530,"cache_read":10,"reasoning":297,"type":"usage"}
		],"type":"usage"},
		{"id":"i1","role":"assistant","contents":[
			{"id":"gemini_thought","summary":"Let me think","encrypted_content":"sig","type":"reasoning"},
			{"text":"Hello","type":"text"},
			{"id":"c1","name":"weather","arguments":"{\"city\":9007199254740993}","type":"tool_call"},
			{"call_id":"c2","arguments":{"query":"pdf"},"type":"tool_search_call"}
		],"type":"final","finish_reason":"done"}
	]`)
}

// The SDK resumes a generation stopped at the decode limit with a second request on the same stream.
func TestStreamContinuation(t *testing.T) {
	provider, requests := testServer(t, "text/event-stream", sse(
		`{"event_type":"interaction.created","interaction":{"id":"i1","status":"in_progress"}}`,
		`{"event_type":"step.start","index":0,"step":{"type":"model_output"}}`,
		`{"event_type":"step.delta","index":0,"delta":{"type":"text","text":"one "}}`,
		`{"event_type":"step.stop","index":0}`,
		`{"event_type":"interaction.completed","interaction":{"id":"i1","status":"requires_continuation","continuation_token":"next","usage":{"total_input_tokens":5,"total_output_tokens":1}}}`,
	), sse(
		`{"event_type":"interaction.created","interaction":{"id":"i2","status":"in_progress"}}`,
		`{"event_type":"step.start","index":0,"step":{"type":"model_output"}}`,
		`{"event_type":"step.delta","index":0,"delta":{"type":"text","text":"two"}}`,
		`{"event_type":"step.stop","index":0}`,
		`{"event_type":"interaction.completed","interaction":{"id":"i2","status":"completed","usage":{"total_input_tokens":6,"total_output_tokens":2}}}`,
	))

	chunks := collect(
		t,
		provider.Generate(
			t.Context(),
			&underlying.GenerateRequest{
				Messages: []*underlying.Message{userMessage("hi")},
				Stream:   true,
			},
		),
	)
	if len(*requests) != 2 || (*requests)[1]["continuation_token"] != "next" {
		t.Fatalf("the generation was not resumed: %v", *requests)
	}

	assertJSON(t, chunks[len(chunks)-2:], `[
		{"id":"","role":"assistant","contents":[{"input":11,"output":3,"total":14,"type":"usage"}],"type":"usage"},
		{"id":"i1","role":"assistant","contents":[{"text":"one two","type":"text"}],
			"type":"final","finish_reason":"done"}
	]`)
}

func TestNonStreaming(t *testing.T) {
	provider, _ := testServer(t, "application/json", `{"status":"incomplete","steps":[
		{"type":"user_input","content":[{"type":"text","text":"hi"}]},
		{"type":"model_output","content":[{"type":"text","text":"Hello"}]}
	],"usage":{"total_input_tokens":1,"total_output_tokens":2}}`)

	chunks := collect(
		t,
		provider.Generate(
			t.Context(),
			&underlying.GenerateRequest{Messages: []*underlying.Message{userMessage("hi")}},
		),
	)
	if len(chunks) != 2 {
		t.Fatalf("got %d chunks, want usage and final", len(chunks))
	}

	// An interaction that is not stored may have no id, but the message is persisted under it.
	final := chunks[1]
	if final.ID == "" || final.FinishReason != "incomplete" || final.Contents.CollectText() != "Hello" {
		t.Fatalf("unexpected final chunk %+v", final)
	}
}

func TestStreamFailures(t *testing.T) {
	for name, events := range map[string]string{
		"error event": sse(`{"event_type":"error","error":{"code":"internal","message":"boom"}}`),
		"failed":      sse(`{"event_type":"interaction.completed","interaction":{"id":"i1","status":"failed"}}`),
		"no end":      sse(`{"event_type":"interaction.created","interaction":{"id":"i1","status":"in_progress"}}`),
	} {
		t.Run(name, func(t *testing.T) {
			provider, _ := testServer(t, "text/event-stream", events)
			var failure error
			for _, err := range provider.Generate(t.Context(), &underlying.GenerateRequest{Messages: []*underlying.Message{userMessage("hi")}, Stream: true}) {
				failure = err
			}

			if failure == nil {
				t.Fatal("the failure was not reported")
			}
		})
	}
}

func TestRequestBody(t *testing.T) {
	provider, requests := testServer(t, "application/json", `{"id":"i1","status":"completed"}`)

	foreign := underlying.NewReasoningContent("rs_1", "other model")
	foreign.EncryptedContent = "foreign"
	thought := underlying.NewReasoningContent(thoughtID, "thinking")
	thought.EncryptedContent = "sig"

	messages := []*underlying.Message{
		underlying.NewMessage(underlying.RoleUser, underlying.MessageContents{
			underlying.NewSummaryContent("earlier"),
			underlying.NewMediaContentFromData(underlying.MediaTypeImagePNG, []byte("png")),
			underlying.NewMediaContentFromURI(underlying.MediaTypeImageJPG, "https://example.com/a.jpg"),
			underlying.NewMediaContentFromData(underlying.MediaTypePDF, []byte("%PDF")),
			underlying.NewMediaReference("med_1", underlying.MediaTypeImagePNG, ""),
		}),
		underlying.NewMessage(underlying.RoleAssistant, underlying.MessageContents{
			foreign,
			thought,
			underlying.NewTextContent("calling"),
			underlying.NewToolCallContent("c1", "weather", "", `{"id":9007199254740993}`),
			underlying.NewToolSearchCallContent("", "c2", json.RawMessage(`{"query":"pdf"}`)),
		}),
		underlying.NewMessage(underlying.RoleTool, underlying.MessageContents{
			underlying.NewToolSearchResultContent("c2", []*underlying.ToolDefinition{
				{Name: "pdf_convert", Description: "Converts."},
			}),
			underlying.NewToolResultContent("c1", "weather", "sunny", true),
		}),
	}

	name, format := underlying.WithTextOutputFormat[searchInput]()
	if format == nil {
		t.FailNow()
		return
	}

	collect(
		t,
		provider.Generate(
			t.Context(),
			&underlying.GenerateRequest{
				Messages: messages,
				Tools: []tool.SchemaTool{
					newTestTool(t, "weather"),
					newTestTool(t, underlying.ToolSearchToolName),
				},
				ResponseFormat: []*underlying.ResponseFormat{
					{
						Type:   "text",
						Name:   name,
						Schema: format,
					},
				},
			},
		),
	)

	schema := `{"additionalProperties":false,"properties":{"query":{"description":"What to look for.","type":"string"}},"required":["query"],"type":"object"}`
	assertJSON(t, (*requests)[0], `{
		"model":"gemini-4-argon","store":false,"stream":false,"system_instruction":"Be brief.",
		"generation_config":{"thinking_summaries":"auto"},
		"response_format":{"type":"text","mime_type":"application/json","schema":`+schema+`},
		"tools":[
			{"type":"function","name":"weather","description":"Describes weather","parameters":`+schema+`},
			{"type":"tool_search","execution":"client","name":"tool_search",
				"description":"Describes tool_search","parameters":`+schema+`}
		],
		"input":[
			{"type":"user_input","content":[
				{"type":"text","text":"[context summary]\nearlier"},
				{"type":"image","mime_type":"image/png","data":"cG5n"},
				{"type":"image","mime_type":"image/jpeg","uri":"https://example.com/a.jpg"},
				{"type":"document","mime_type":"application/pdf","data":"JVBERg=="}
			]},
			{"type":"thought","signature":"sig","summary":[{"type":"text","text":"thinking"}]},
			{"type":"model_output","content":[{"type":"text","text":"calling"}]},
			{"type":"function_call","id":"c1","name":"weather","arguments":{"id":9007199254740993}},
			{"type":"function_call","id":"c2","name":"tool_search","arguments":{"query":"pdf"}},
			{"type":"function_result","call_id":"c2","name":"tool_search","result":[
				{"type":"function","name":"pdf_convert","description":"Converts."}
			]},
			{"type":"function_result","call_id":"c1","name":"weather","result":"sunny","is_error":true}
		]
	}`)
}

func TestSplitChatURL(t *testing.T) {
	for chatURL, want := range map[string][2]string{
		"":                                     {"https://generativelanguage.googleapis.com", "v1beta"},
		"https://gw.example/v1/interactions/":  {"https://gw.example", "v1"},
		"https://gw.example/a/v1/interactions": {"https://gw.example/a", "v1"},
	} {
		server, version, err := splitChatURL(chatURL)
		if err != nil || server != want[0] || version != want[1] {
			t.Errorf("%q split into %q, %q, %v", chatURL, server, version, err)
		}
	}

	for _, chatURL := range []string{"https://gw.example/v1/responses", "https://gw.example/interactions"} {
		if _, _, err := splitChatURL(chatURL); err == nil {
			t.Errorf("%q was accepted", chatURL)
		}
	}
}
