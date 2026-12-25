package underlying

import (
	"bytes"
	"encoding/base64"
	"log/slog"
	"strings"
	"testing"
)

func TestImageSourceValidate(t *testing.T) {
	tests := []struct {
		name    string
		source  *MediaContent
		wantErr string
	}{
		{name: "bytes", source: NewMediaContentFromData(MediaTypeImagePNG, []byte("png"))},
		{name: "uri", source: NewMediaContentFromURI(MediaTypeImageJPG, "https://example.com/a.jpg")},
		{name: "media reference", source: NewMediaReference("med_1", MediaTypeImagePNG, "")},
		{
			name:    "data uri",
			source:  NewMediaContentFromURI(MediaTypeImagePNG, "data:image/png;base64,AAAA"),
			wantErr: "must be an http(s) url",
		},
		{
			name: "both set",
			source: &MediaContent{
				MediaType: MediaTypeImagePNG,
				Data:      []byte("x"),
				URI:       "https://example.com/a.png",
			},
			wantErr: "mutually exclusive",
		},
		{
			name:    "neither set",
			source:  &MediaContent{MediaType: MediaTypeImagePNG},
			wantErr: "one of data or uri",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.source.Validate()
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

func TestImageSourceDataURL(t *testing.T) {
	encoded := NewMediaContentFromData(MediaTypeImagePNG, []byte("png-bytes")).ImageURI()
	if !strings.HasPrefix(encoded, "data:image/png;base64,") {
		t.Fatalf("unexpected data url: %s", encoded)
	}

	passthrough := "https://example.com/a.jpg"
	uri := NewMediaContentFromURI(MediaTypeImageJPG, passthrough).ImageURI()
	if uri != passthrough {
		t.Fatalf("uri not passed through: %s", uri)
	}
}

func imageTestRequest(
	prompt string,
	format *ResponseFormat,
	media ...*MediaContent,
) *GenerateRequest {
	contents := MessageContents{NewTextContent(prompt)}
	for _, item := range media {
		contents = append(contents, item)
	}

	req := &GenerateRequest{
		Messages: []*Message{NewMessage(RoleUser, contents)},
	}
	if format != nil {
		req.ResponseFormat = []*ResponseFormat{format}
	}

	return req
}

func maskMedia(media *MediaContent) *MediaContent {
	masked := *media
	masked.Metadata = &MediaMetadata{ReferenceType: MediaReferenceMask}
	return &masked
}

func TestGenerateRequestValidateImage(t *testing.T) {
	image := NewMediaContentFromData(MediaTypeImagePNG, []byte("img"))
	mask := NewMediaContentFromData(MediaTypeImagePNG, []byte("mask"))

	tests := []struct {
		name    string
		req     *GenerateRequest
		wantErr string
	}{
		{name: "minimal generate", req: imageTestRequest("a cat", nil)},
		{
			name:    "empty prompt",
			req:     &GenerateRequest{},
			wantErr: "image request: prompt is required",
		},
		{
			name: "size and aspect ratio",
			req: imageTestRequest("a cat", &ResponseFormat{
				Type: ResponseFormatImage, Size: ImageSizeSquare, AspectRatio: "1:1",
			}),
			wantErr: "mutually exclusive",
		},
		{
			name: "unknown quality",
			req: imageTestRequest("a cat", &ResponseFormat{
				Type: ResponseFormatImage, Quality: "ultra",
			}),
			wantErr: "quality must be",
		},
		{
			name:    "invalid source image",
			req:     imageTestRequest("a cat", nil, &MediaContent{MediaType: MediaTypeImagePNG}),
			wantErr: "one of data or uri is required",
		},
		{
			name:    "mask without images",
			req:     imageTestRequest("a cat", nil, maskMedia(mask)),
			wantErr: "mask requires at least one source image",
		},
		{
			name:    "two masks",
			req:     imageTestRequest("a cat", nil, image, maskMedia(mask), maskMedia(mask)),
			wantErr: "at most one mask",
		},
		{
			name: "full edit",
			req: imageTestRequest("replace the sky", &ResponseFormat{
				Type:        ResponseFormatImage,
				Size:        ImageSizeSquare,
				Quality:     ImageQualityHigh,
				Format:      ImageFormatWebP,
				AspectRatio: "",
			}, image, maskMedia(mask)),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.req.ValidateImage()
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

func TestGenerateRequestImageAccessors(t *testing.T) {
	source := NewMediaContentFromData(MediaTypeImagePNG, []byte("img"))
	mask := maskMedia(NewMediaContentFromData(MediaTypeImagePNG, []byte("mask")))
	req := imageTestRequest("a cat", &ResponseFormat{Type: ResponseFormatImage}, source, mask)

	if req.ImagePrompt() != "a cat" {
		t.Fatalf("prompt = %q", req.ImagePrompt())
	}

	sources, got := req.Images()
	if len(sources) != 1 || sources[0] != source {
		t.Fatalf("sources = %+v", sources)
	}

	if got != mask {
		t.Fatalf("mask = %+v", got)
	}

	multiTurn := &GenerateRequest{
		Messages: []*Message{
			NewMessage(RoleUser, MessageContents{NewTextContent("first")}),
			NewMessage(RoleAssistant, MessageContents{NewTextContent("answer")}),
			NewMessage(RoleUser, MessageContents{NewTextContent("second")}),
		},
	}
	if got := multiTurn.ImagePrompt(); got != "second" {
		t.Fatalf("prompt of multi-turn request = %q", got)
	}
}

// Every type holding media must hide the bytes when it is the value handed to the logger.
func TestLogValueHidesMediaBytes(t *testing.T) {
	data := []byte("raw image bytes")
	media := NewMediaContentFromData(MediaTypeImagePNG, data).WithName("cat.png")
	toolResult := NewToolResultContent("call_1", "image_generation", "done", false)
	toolResult.Media = []*MediaContent{media}
	message := NewMessage(RoleTool, MessageContents{toolResult, media})
	request := imageTestRequest("a cat", &ResponseFormat{Type: ResponseFormatImage}, media)

	tests := []struct {
		name  string
		value any
	}{
		{name: "media", value: media},
		{name: "tool result", value: toolResult},
		{name: "contents", value: message.Contents},
		{name: "message", value: message},
		{name: "response chunk", value: &ResponseChunk{Message: *message}},
		{name: "generate request", value: request},
		{name: "wrapped messages", value: LogValue([]*Message{message})},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var out bytes.Buffer
			slog.New(slog.NewJSONHandler(&out, nil)).Info("test", "value", tt.value)

			record := out.String()
			if strings.Contains(record, base64.StdEncoding.EncodeToString(data)) {
				t.Fatalf("the bytes reached the log: %s", record)
			}

			if !strings.Contains(record, LogTagImageBase64) || !strings.Contains(record, "cat.png") {
				t.Fatalf("expected the tag and the other fields of the media, got %s", record)
			}
		})
	}

	if string(media.Data) != "raw image bytes" {
		t.Fatalf("logging changed the media: %q", media.Data)
	}
}

func TestLogValueHidesEncryptedReasoning(t *testing.T) {
	reasoning := NewReasoningContent("rs_1", "thinking")
	reasoning.EncryptedContent = "c2VjcmV0"

	var out bytes.Buffer
	slog.New(slog.NewJSONHandler(&out, nil)).Info("test", "value", reasoning)

	record := out.String()
	if strings.Contains(record, "c2VjcmV0") || !strings.Contains(record, LogTagEncryptedThinking) {
		t.Fatalf("unexpected record: %s", record)
	}
}
