package underlying

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/taichu-lang/raven-agents/tool"
)

type roundTripInput struct {
	Path string `json:"path" jsonschema:"File path."`
}

// The tool search contents are persisted with the conversation; a kind missing from unmarshalMessageContent
// would break restoreIfPresent and panic agent.New for every session that contains a search.
func TestToolSearchContentsRoundTrip(t *testing.T) {
	schema, err := tool.SchemaFor[roundTripInput]()
	if err != nil {
		t.Fatal(err)
	}

	contents := MessageContents{
		NewToolSearchCallContent("tsc_1", "call_1", json.RawMessage(`{"query":"convert pdf","limit":5}`)),
		NewToolSearchResultContent("call_1", []*ToolDefinition{
			{
				Name:        "pdf_convert",
				Description: "Converts PDF files to markdown.",
				InputSchema: schema,
			},
		}),
	}

	data, err := json.Marshal(contents)
	if err != nil {
		t.Fatal(err)
	}

	restored, err := UnmarshalMessageContents(data)
	if err != nil {
		t.Fatal(err)
	}

	if len(restored) != 2 {
		t.Fatalf("expected 2 restored contents, got %d: %s", len(restored), data)
	}

	call, ok := restored[0].(*ToolSearchCallContent)
	if !ok {
		t.Fatalf("the search call restored as %T", restored[0])
	}
	if call.ID != "tsc_1" || call.CallID != "call_1" {
		t.Fatalf("unexpected search call: %+v", call)
	}
	if string(call.Arguments) != `{"query":"convert pdf","limit":5}` {
		t.Fatalf("search call arguments not kept raw: %s", call.Arguments)
	}

	result, ok := restored[1].(*ToolSearchResultContent)
	if !ok {
		t.Fatalf("the search result restored as %T", restored[1])
	}
	if result.CallID != "call_1" || len(result.Tools) != 1 {
		t.Fatalf("unexpected search result: %+v", result)
	}
	definition := result.Tools[0]
	if definition.Name != "pdf_convert" || definition.Description != "Converts PDF files to markdown." {
		t.Fatalf("unexpected tool definition: %+v", definition)
	}
	if definition.InputSchema == nil {
		t.Fatal("the tool definition lost its input schema")
	}
	if _, ok := definition.InputSchema.Properties["path"]; !ok {
		t.Fatalf("the input schema lost its properties: %+v", definition.InputSchema)
	}
}

// Summary contents are synthesized into the compacted view rather than persisted, but a kind missing from
// unmarshalMessageContent would turn an accidental round trip into a hard error, so the round trip is guarded
// here.
func TestSummaryContentRoundTrip(t *testing.T) {
	contents := MessageContents{
		NewSummaryContent("user asked for a pdf conversion; the file was written to /tmp/out.md"),
	}

	data, err := json.Marshal(contents)
	if err != nil {
		t.Fatal(err)
	}

	restored, err := UnmarshalMessageContents(data)
	if err != nil {
		t.Fatal(err)
	}

	if len(restored) != 1 {
		t.Fatalf("expected 1 restored content, got %d: %s", len(restored), data)
	}

	summary, ok := restored[0].(*SummaryContent)
	if !ok {
		t.Fatalf("the summary restored as %T", restored[0])
	}
	if summary.Text != "user asked for a pdf conversion; the file was written to /tmp/out.md" {
		t.Fatalf("unexpected summary: %+v", summary)
	}
}

// Media contents carry image addresses for vision understanding and generated image results; a kind missing
// from
// unmarshalMessageContent would break conversation restore, so the round trip is guarded here.
func TestMediaContentRoundTrip(t *testing.T) {
	contents := MessageContents{
		NewMediaContentFromURI(MediaTypeImagePNG, "https://example.com/image.png"),
		NewMediaContentFromData(MediaTypeImageWebP, []byte("webp-bytes")),
	}

	data, err := json.Marshal(contents)
	if err != nil {
		t.Fatal(err)
	}

	restored, err := UnmarshalMessageContents(data)
	if err != nil {
		t.Fatal(err)
	}

	if len(restored) != 2 {
		t.Fatalf("expected 2 restored contents, got %d: %s", len(restored), data)
	}

	uri, ok := restored[0].(*MediaContent)
	if !ok {
		t.Fatalf("the uri content restored as %T", restored[0])
	}
	if uri.MediaType != MediaTypeImagePNG || uri.URI != "https://example.com/image.png" {
		t.Fatalf("unexpected uri content: %+v", uri)
	}

	binary, ok := restored[1].(*MediaContent)
	if !ok {
		t.Fatalf("the data content restored as %T", restored[1])
	}
	if binary.MediaType != MediaTypeImageWebP || string(binary.Data) != "webp-bytes" {
		t.Fatalf("unexpected data content: %+v", binary)
	}
}

func TestUsageContentRoundTrip(t *testing.T) {
	tests := map[string]struct {
		usage *UsageContent
		want  string
	}{
		"text only": {
			&UsageContent{
				Input: 10, Output: 5, CacheRead: 4, CacheWrite: 3, Reasoning: 2,
				Total: 22,
			},
			`{"input":10,"output":5,"cache_read":4,"cache_write":3,"reasoning":2,"total":22,"type":"usage"}`,
		},
		"text and image": {
			&UsageContent{
				Input: 44,
				Image: &ModalityUsage{Input: 1024, Output: 515},
				Total: 1583,
			},
			`{"input":44,"image":{"input":1024,"output":515},"total":1583,"type":"usage"}`,
		},
	}

	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			data, err := json.Marshal(MessageContents{test.usage})
			if err != nil {
				t.Fatal(err)
			}

			if want := "[" + test.want + "]"; string(data) != want {
				t.Fatalf("unexpected json\n got %s\nwant %s", data, want)
			}

			restored, err := UnmarshalMessageContents(data)
			if err != nil {
				t.Fatal(err)
			}

			if len(restored) != 1 || !reflect.DeepEqual(restored[0], test.usage) {
				t.Fatalf("unexpected restored usage: %+v", restored)
			}
		})
	}
}
