package gemini

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"slices"
	"strings"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/taichu-lang/raven-agents/generative/underlying"
	"google.golang.org/genai/interactions/models/interactions"
)

const imageResponse = `{"id":"i1","status":"completed","steps":[
	{"type":"thought","signature":"sig","summary":[{"type":"image","mime_type":"image/png","data":"ZHJhZnQ="}]},
	{"type":"model_output","content":[
		{"type":"text","text":"Here it is"},
		{"type":"image","mime_type":"image/jpeg","data":"ZmluYWw="}
	]}
],"usage":{"input_tokens_by_modality":[{"modality":"text","tokens":7}],
	"output_tokens_by_modality":[{"modality":"image","tokens":1120}],
	"total_input_tokens":7,"total_output_tokens":1120,"total_thought_tokens":30,"total_tokens":1157}}`

func encodePNG(t *testing.T, canvas image.Image) []byte {
	t.Helper()

	var buffer bytes.Buffer
	if err := png.Encode(&buffer, canvas); err != nil {
		t.Fatal(err)
	}

	return buffer.Bytes()
}

func pngMedia(data []byte) *underlying.MediaContent {
	return underlying.NewMediaContentFromData(underlying.MediaTypeImagePNG, data)
}

func testImageServer(t *testing.T, responses ...string) (*Provider, *[]map[string]any) {
	t.Helper()

	provider, requests := testServer(t, "application/json", responses...)
	provider.options.Catalog.Modalities = underlying.Modalities{
		Input:  []string{"text", "image"},
		Output: []string{"image"},
	}
	return provider, requests
}

func imageRequest(
	prompt string,
	format *underlying.ResponseFormat,
	media ...*underlying.MediaContent,
) *underlying.GenerateRequest {
	contents := underlying.MessageContents{underlying.NewTextContent(prompt)}
	for _, item := range media {
		contents = append(contents, item)
	}

	options := underlying.ResponseFormat{Type: underlying.ResponseFormatImage}
	if format != nil {
		options = *format
		options.Type = underlying.ResponseFormatImage
	}

	return &underlying.GenerateRequest{
		Messages:       []*underlying.Message{underlying.NewMessage(underlying.RoleUser, contents)},
		ResponseFormat: []*underlying.ResponseFormat{&options},
	}
}

func masked(media *underlying.MediaContent) *underlying.MediaContent {
	maskedMedia := *media
	maskedMedia.Metadata = &underlying.MediaMetadata{ReferenceType: underlying.MediaReferenceMask}
	return &maskedMedia
}

func runImage(
	t *testing.T,
	provider *Provider,
	req *underlying.GenerateRequest,
) (underlying.MessageContents, *underlying.UsageContent) {
	t.Helper()

	var contents underlying.MessageContents
	var usage *underlying.UsageContent
	var final bool
	for chunk, err := range provider.Generate(t.Context(), req) {
		if err != nil {
			t.Fatal(err)
		}

		switch chunk.Type {
		case underlying.ResponseChunkTypeUsage:
			usage, _ = chunk.Contents[0].(*underlying.UsageContent)
		case underlying.ResponseChunkTypeFinal:
			contents = chunk.Contents
			final = true
		}
	}

	if !final {
		t.Fatal("the stream ended without a final chunk")
	}

	return contents, usage
}

func imageStreamError(
	t *testing.T,
	provider *Provider,
	req *underlying.GenerateRequest,
) error {
	t.Helper()

	var streamErr error
	for _, err := range provider.Generate(t.Context(), req) {
		if err != nil {
			streamErr = err
		}
	}

	return streamErr
}

func TestGenImage(t *testing.T) {
	provider, requests := testImageServer(t, imageResponse)

	contents, usage := runImage(t, provider, imageRequest("a cat", &underlying.ResponseFormat{
		AspectRatio: "3:2",
		Format:      underlying.ImageFormatJPEG,
	}))

	assertJSON(t, (*requests)[0], `{
		"model":"gemini-4-argon","store":false,"stream":false,
		"response_format":{"type":"image","mime_type":"image/jpeg","aspect_ratio":"3:2"},
		"input":[{"type":"user_input","content":[{"type":"text","text":"a cat"}]}]
	}`)

	// The draft of the thought is not a result.
	image, ok := contents[0].(*underlying.MediaContent)
	if len(contents) != 1 || !ok || string(image.Data) != "final" ||
		image.MediaType != underlying.MediaTypeImageJPG {
		t.Fatalf("unexpected images %+v", contents)
	}

	assertJSON(t, usage, `{
		"type":"usage","input":7,"output":30,"reasoning":30,"image":{"output":1120},"total":1157
	}`)
}

func TestImageQualityTiers(t *testing.T) {
	levels := []underlying.ReasoningOption{{Type: "effort", Values: []string{"none", "minimal", "high"}}}
	tests := map[string]struct {
		format    underlying.ResponseFormat
		reasoning []underlying.ReasoningOption
		wantSize  any
		wantLevel any
	}{
		"default":         {underlying.ResponseFormat{}, levels, nil, nil},
		"auto":            {underlying.ResponseFormat{Quality: "auto"}, levels, nil, nil},
		"low":             {underlying.ResponseFormat{Quality: "low"}, levels, "1K", "minimal"},
		"medium":          {underlying.ResponseFormat{Quality: "medium"}, levels, "2K", nil},
		"high":            {underlying.ResponseFormat{Quality: "high"}, levels, "2K", "high"},
		"explicit size":   {underlying.ResponseFormat{Quality: "low", Size: "4K"}, levels, "4K", "minimal"},
		"level not known": {underlying.ResponseFormat{Quality: "low"}, nil, "1K", nil},
	}

	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			provider, requests := testImageServer(t, imageResponse)
			provider.options.Catalog.ReasoningOptions = test.reasoning
			runImage(t, provider, imageRequest("a cat", &test.format))

			body := (*requests)[0]
			format, _ := body["response_format"].(map[string]any)
			config, _ := body["generation_config"].(map[string]any)
			if format["image_size"] != test.wantSize || config["thinking_level"] != test.wantLevel {
				t.Fatalf("unexpected body %v", body)
			}
		})
	}
}

func TestImageUsage(t *testing.T) {
	tests := map[string]struct {
		usage string
		want  string
	}{
		"thoughts are text output": {
			`{"initial_input_tokens":45,"input_tokens_by_modality":[{"modality":"text","tokens":45}],
			"output_tokens_by_modality":[{"modality":"image","tokens":1120}],"total_cached_tokens":0,
			"total_input_tokens":45,"total_output_tokens":1120,"total_thought_tokens":2049,"total_tokens":3214,
			"total_tool_use_tokens":0}`,
			`{"type":"usage","input":45,"output":2049,"reasoning":2049,"image":{"output":1120},"total":3214}`,
		},
		"image input, cache and text output": {
			`{"input_tokens_by_modality":[{"modality":"text","tokens":40},{"modality":"image","tokens":1000}],
			"cached_tokens_by_modality":[{"modality":"text","tokens":10},{"modality":"image","tokens":500}],
			"output_tokens_by_modality":[{"modality":"text","tokens":20},{"modality":"image","tokens":1120}],
			"total_cached_tokens":510,"total_input_tokens":1040,"total_output_tokens":1140,"total_thought_tokens":30,
			"total_tokens":2210}`,
			`{"type":"usage","input":30,"output":50,"cache_read":10,"reasoning":30,
			"image":{"input":500,"output":1120,"cache_read":500},"total":2210}`,
		},
		"tokens out of the breakdown are in the total only": {
			`{"input_tokens_by_modality":[{"modality":"text","tokens":40},{"modality":"document","tokens":60}],
			"total_input_tokens":100,"total_output_tokens":1120,"total_tokens":1220}`,
			`{"type":"usage","input":40,"image":{},"total":1220}`,
		},
		"nothing spent": {`{"total_input_tokens":0,"total_tokens":0}`, `null`},
	}

	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			var usage interactions.Usage
			if err := json.Unmarshal([]byte(test.usage), &usage); err != nil {
				t.Fatal(err)
			}

			assertJSON(t, imageUsageFrom(&usage), test.want)
		})
	}

	if usage := imageUsageFrom(nil); usage != nil {
		t.Fatalf("unexpected usage %+v", usage)
	}
}

func TestGenerateImageChunkOrder(t *testing.T) {
	provider, _ := testImageServer(t, imageResponse)

	var types []underlying.ResponseChunkType
	var contents underlying.MessageContents
	for chunk, err := range provider.Generate(
		t.Context(),
		imageRequest("a cat", nil),
	) {
		if err != nil {
			t.Fatal(err)
		}

		types = append(types, chunk.Type)
		if chunk.Type == underlying.ResponseChunkTypeFinal {
			contents = chunk.Contents
		}
	}

	want := []underlying.ResponseChunkType{
		underlying.ResponseChunkTypeUsage,
		underlying.ResponseChunkTypeFinal,
	}
	if !slices.Equal(types, want) {
		t.Fatalf("chunk types = %v, want %v", types, want)
	}

	if len(contents) != 1 {
		t.Fatalf("final contents = %+v", contents)
	}
}

func TestMaskedEdit(t *testing.T) {
	provider, requests := testImageServer(t, imageResponse)

	canvas := image.NewNRGBA(image.Rect(0, 0, 3, 1))
	canvas.Set(1, 0, color.NRGBA{A: 1})
	canvas.Set(2, 0, color.NRGBA{A: 255})
	source := encodePNG(t, canvas)

	runImage(t, provider, imageRequest("a hat", nil,
		pngMedia(source),
		underlying.NewMediaContentFromURI(underlying.MediaTypeImageJPG, "https://example.com/a.jpg"),
		masked(pngMedia(source)),
	))

	input := (*requests)[0]["input"].([]any)[0].(map[string]any)["content"].([]any)
	mask, _ := input[1].(map[string]any)["data"].(string)
	assertJSON(t, input, `[
		{"type":"image","mime_type":"image/png","data":"`+base64.StdEncoding.EncodeToString(source)+`",
			"annotations":[{"type":"image_metadata","reference_type":"base_image"}]},
		{"type":"image","mime_type":"image/png","data":"`+mask+`",
			"annotations":[{"type":"image_metadata","reference_type":"mask"}]},
		{"type":"image","mime_type":"image/jpeg","uri":"https://example.com/a.jpg"},
		{"type":"text","text":"a hat"}
	]`)

	data, err := base64.StdEncoding.DecodeString(mask)
	if err != nil {
		t.Fatal(err)
	}

	decoded, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}

	// Only the fully transparent pixel is editable, ie. white.
	for x, want := range []uint8{255, 0, 0} {
		if got := color.GrayModel.Convert(decoded.At(x, 0)).(color.Gray).Y; got != want {
			t.Errorf("pixel %d is %d, want %d", x, got, want)
		}
	}
}

func TestInvalidImageRequests(t *testing.T) {
	provider, requests := testImageServer(t)

	transparent := pngMedia(encodePNG(t, image.NewNRGBA(image.Rect(0, 0, 2, 2))))
	opaque := pngMedia(encodePNG(t, image.NewGray(image.Rect(0, 0, 2, 2))))
	larger := pngMedia(encodePNG(t, image.NewGray(image.Rect(0, 0, 4, 2))))
	reference := underlying.NewMediaReference("med_1", underlying.MediaTypeImagePNG, "")
	tooMany := make([]*underlying.MediaContent, 0, maxSourceImages+1)
	for range maxSourceImages + 1 {
		tooMany = append(tooMany, transparent)
	}

	for name, req := range map[string]*underlying.GenerateRequest{
		"no prompt":      imageRequest("", nil),
		"quality":        imageRequest("p", &underlying.ResponseFormat{Quality: "ultra"}),
		"size":           imageRequest("p", &underlying.ResponseFormat{Size: underlying.ImageSizeSquare}),
		"lowercase size": imageRequest("p", &underlying.ResponseFormat{Size: "1k"}),
		"aspect ratio":   imageRequest("p", &underlying.ResponseFormat{AspectRatio: "7:5"}),
		"format":         imageRequest("p", &underlying.ResponseFormat{Format: underlying.ImageFormatWebP}),
		"unresolved":     imageRequest("p", nil, reference),
		"too many":       imageRequest("p", nil, tooMany...),
		"opaque mask":    imageRequest("p", nil, opaque, masked(opaque)),
		"mask size":      imageRequest("p", nil, larger, masked(transparent)),
	} {
		if err := imageStreamError(t, provider, req); err == nil {
			t.Errorf("%s: the request was accepted", name)
		}
	}

	if len(*requests) != 0 {
		t.Errorf("%d invalid requests were sent", len(*requests))
	}
}

func TestImageFailures(t *testing.T) {
	for response, want := range map[string]string{
		`{"status":"completed","steps":[
			{"type":"model_output","content":[{"type":"text","text":"I cannot draw that"}]}]}`: "I cannot draw that",
		`{"status":"incomplete"}`: "incomplete",
		`{"status":"failed","errors":[{"code":"internal","message":"boom"}]}`: "boom",
	} {
		provider, _ := testImageServer(t, response)
		err := imageStreamError(t, provider, imageRequest("p", nil))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("got error %v, want %q", err, want)
		}
	}
}

// The image endpoint stands on its own: a provider may serve images without text.
func TestImageEndpoint(t *testing.T) {
	provider, requests := testImageServer(t, imageResponse)
	options := *provider.options
	options.ImageGenURL = options.ChatURL
	options.ChatURL = "https://gw.example/v1/responses"

	runImage(t, NewProvider(&options), imageRequest("p", nil))

	if len(*requests) != 1 {
		t.Fatalf("got %d requests, want 1", len(*requests))
	}
}

func TestGenerateDispatchesByModelKind(t *testing.T) {
	t.Run("text model rejects image response format", func(t *testing.T) {
		provider, _ := testServer(t, "application/json")

		err := imageStreamError(t, provider, imageRequest("a cat", nil))
		if err == nil || !strings.Contains(err.Error(), "text model does not support image response format") {
			t.Fatalf("unexpected error: %v", err)
		}
	})

	t.Run("image model rejects text response format", func(t *testing.T) {
		provider, _ := testImageServer(t)
		request := &underlying.GenerateRequest{
			Messages: []*underlying.Message{underlying.NewMessage(
				underlying.RoleUser,
				underlying.MessageContents{underlying.NewTextContent("a cat")},
			)},
			ResponseFormat: []*underlying.ResponseFormat{{
				Type:   underlying.ResponseFormatText,
				Schema: &jsonschema.Schema{},
			}},
		}

		err := imageStreamError(t, provider, request)
		if err == nil || !strings.Contains(err.Error(), "image model does not support text response format") {
			t.Fatalf("unexpected error: %v", err)
		}
	})
}

func TestImageRequestWithoutResponseFormat(t *testing.T) {
	provider, requests := testImageServer(t, imageResponse)
	request := &underlying.GenerateRequest{
		Messages: []*underlying.Message{underlying.NewMessage(
			underlying.RoleUser,
			underlying.MessageContents{underlying.NewTextContent("a cat")},
		)},
	}

	runImage(t, provider, request)

	if len(*requests) != 1 {
		t.Fatalf("got %d requests, want 1", len(*requests))
	}

	format, ok := (*requests)[0]["response_format"].(map[string]any)
	if !ok || format["type"] != "image" {
		t.Fatalf("unexpected response format: %v", (*requests)[0]["response_format"])
	}
}
