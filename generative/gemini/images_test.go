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

func TestGenImage(t *testing.T) {
	provider, requests := testServer(t, "application/json", imageResponse)

	result, err := provider.GenImage(t.Context(), &underlying.ImageRequest{
		Prompt:      "a cat",
		AspectRatio: "3:2",
		Format:      underlying.ImageFormatJPEG,
	})
	if err != nil {
		t.Fatal(err)
	}

	assertJSON(t, (*requests)[0], `{
		"model":"gemini-4-argon","store":false,"stream":false,
		"response_format":{"type":"image","mime_type":"image/jpeg","aspect_ratio":"3:2"},
		"input":[{"type":"user_input","content":[{"type":"text","text":"a cat"}]}]
	}`)

	// The draft of the thought is not a result.
	if len(result.Images) != 1 || string(result.Images[0].Data) != "final" ||
		result.Images[0].MediaType != underlying.MediaTypeImageJPG {
		t.Fatalf("unexpected images %+v", result.Images)
	}

	assertJSON(t, result.Usage, `{
		"type":"usage","input":7,"output":30,"reasoning":30,"image":{"output":1120},"total":1157
	}`)
}

func TestImageQualityTiers(t *testing.T) {
	levels := []underlying.ReasoningOption{{Type: "effort", Values: []string{"none", "minimal", "high"}}}
	tests := map[string]struct {
		req       *underlying.ImageRequest
		reasoning []underlying.ReasoningOption
		wantSize  any
		wantLevel any
	}{
		"default":         {&underlying.ImageRequest{}, levels, nil, nil},
		"auto":            {&underlying.ImageRequest{Quality: "auto"}, levels, nil, nil},
		"low":             {&underlying.ImageRequest{Quality: "low"}, levels, "1K", "minimal"},
		"medium":          {&underlying.ImageRequest{Quality: "medium"}, levels, "2K", nil},
		"high":            {&underlying.ImageRequest{Quality: "high"}, levels, "2K", "high"},
		"explicit size":   {&underlying.ImageRequest{Quality: "low", Size: "4K"}, levels, "4K", "minimal"},
		"level not known": {&underlying.ImageRequest{Quality: "low"}, nil, "1K", nil},
	}

	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			provider, requests := testServer(t, "application/json", imageResponse)
			provider.options.Catalog.ReasoningOptions = test.reasoning
			test.req.Prompt = "a cat"
			if _, err := provider.GenImage(t.Context(), test.req); err != nil {
				t.Fatal(err)
			}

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

func TestGenImageStream(t *testing.T) {
	provider, _ := testServer(t, "application/json", imageResponse)

	stream, err := provider.GenImageStream(
		t.Context(),
		&underlying.ImageRequest{Prompt: "a cat", PartialImages: 2},
	)
	if err != nil {
		t.Fatal(err)
	}

	chunks := make([]*underlying.ImageChunk, 0)
	for chunk, err := range stream {
		if err != nil {
			t.Fatal(err)
		}

		chunks = append(chunks, chunk)
	}

	if len(chunks) != 1 || chunks[0].Result == nil || len(chunks[0].Result.Images) != 1 {
		t.Fatalf("want only the terminal chunk, got %+v", chunks)
	}
}

func TestMaskedEdit(t *testing.T) {
	provider, requests := testServer(t, "application/json", imageResponse)

	canvas := image.NewNRGBA(image.Rect(0, 0, 3, 1))
	canvas.Set(1, 0, color.NRGBA{A: 1})
	canvas.Set(2, 0, color.NRGBA{A: 255})
	source := encodePNG(t, canvas)

	_, err := provider.GenImage(t.Context(), &underlying.ImageRequest{
		Prompt: "a hat",
		Images: []*underlying.MediaContent{
			pngMedia(source),
			underlying.NewMediaContentFromURI(underlying.MediaTypeImageJPG, "https://example.com/a.jpg"),
		},
		Mask: pngMedia(source),
	})
	if err != nil {
		t.Fatal(err)
	}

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
	provider, requests := testServer(t, "application/json")

	transparent := pngMedia(encodePNG(t, image.NewNRGBA(image.Rect(0, 0, 2, 2))))
	opaque := pngMedia(encodePNG(t, image.NewGray(image.Rect(0, 0, 2, 2))))
	larger := pngMedia(encodePNG(t, image.NewGray(image.Rect(0, 0, 4, 2))))
	reference := underlying.NewMediaReference("med_1", underlying.MediaTypeImagePNG, "")

	for name, req := range map[string]*underlying.ImageRequest{
		"no prompt":      {},
		"count":          {Prompt: "p", Count: 2},
		"quality":        {Prompt: "p", Quality: "ultra"},
		"moderation":     {Prompt: "p", Moderation: "low"},
		"size":           {Prompt: "p", Size: underlying.ImageSizeSquare},
		"lowercase size": {Prompt: "p", Size: "1k"},
		"aspect ratio":   {Prompt: "p", AspectRatio: "7:5"},
		"format":         {Prompt: "p", Format: underlying.ImageFormatWebP},
		"unresolved":     {Prompt: "p", Images: []*underlying.MediaContent{reference}},
		"too many": {
			Prompt: "p", Images: slices.Repeat([]*underlying.MediaContent{transparent}, maxSourceImages+1),
		},
		"opaque mask": {
			Prompt: "p", Images: []*underlying.MediaContent{opaque}, Mask: opaque,
		},
		"mask size": {
			Prompt: "p", Images: []*underlying.MediaContent{larger}, Mask: transparent,
		},
	} {
		if _, err := provider.GenImage(t.Context(), req); err == nil {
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
		provider, _ := testServer(t, "application/json", response)
		_, err := provider.GenImage(t.Context(), &underlying.ImageRequest{Prompt: "p"})
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("got error %v, want %q", err, want)
		}
	}
}

// The image endpoint stands on its own: a provider may serve images without text.
func TestImageEndpoint(t *testing.T) {
	provider, requests := testServer(t, "application/json", imageResponse)
	options := *provider.options
	options.ImageGenURL = options.ChatURL
	options.ChatURL = "https://gw.example/v1/responses"

	if _, err := NewProvider(&options).GenImage(t.Context(), &underlying.ImageRequest{Prompt: "p"}); err != nil {
		t.Fatal(err)
	}

	if len(*requests) != 1 {
		t.Fatalf("got %d requests, want 1", len(*requests))
	}
}
