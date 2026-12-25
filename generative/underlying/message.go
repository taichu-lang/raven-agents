package underlying

import (
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/google/uuid"
)

type MessageContents []MessageContent

type Role string

const (
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
	RoleTool      Role = "tool"
)

type Message struct {
	ID       string          `json:"id"`
	Role     Role            `json:"role"`
	Contents MessageContents `json:"contents,omitzero"`
}

// FinishReasonDone represents that the response is completed successfully.
const FinishReasonDone = "done"

type ResponseChunkType string

const (
	ResponseChunkTypeReasoningDelta ResponseChunkType = "reasoning.delta"
	ResponseChunkTypeDelta          ResponseChunkType = "delta"
	ResponseChunkTypeFinal          ResponseChunkType = "final"
	ResponseChunkTypeUsage          ResponseChunkType = "usage"

	// ResponseChunkTypeSummary marks the final chunk of a context compaction call, re-tagged by the
	// SummaryTagMiddleware so that middlewares on the shared chain can attribute the call (and its usage) to
	// compaction. The agent loop never sees this type: the compaction stream is consumed inside the compactor.
	ResponseChunkTypeSummary ResponseChunkType = "summary"
)

type ResponseChunk struct {
	Message
	Type         ResponseChunkType `json:"type"`
	FinishReason string            `json:"finish_reason,omitzero"`
}

// LogValue logs the contents with bulky payloads replaced by tags.
func (c MessageContents) LogValue() slog.Value {
	return LogValue(c)
}

// LogValue logs the message with bulky payloads replaced by tags.
func (m *Message) LogValue() slog.Value {
	return LogValue(m)
}

// LogValue logs the chunk with bulky payloads replaced by tags. It is required next to Message.LogValue, which
// would otherwise be promoted and log the embedded message only.
func (c *ResponseChunk) LogValue() slog.Value {
	return LogValue(c)
}

func (c MessageContents) CollectText() string {
	sb := strings.Builder{}
	for _, content := range c {
		if textContent, ok := content.(*TextContent); ok {
			sb.WriteString(textContent.Text)
		}
	}

	return sb.String()
}

func NewMessage(role Role, contents MessageContents) *Message {
	return &Message{
		ID:       uuid.NewString(),
		Role:     role,
		Contents: contents,
	}
}

// Output types of a ResponseFormat.
const (
	ResponseFormatText  = "text"
	ResponseFormatImage = "image"
)

// GenerateRequest is the IR of generative request for all modalities.
type GenerateRequest struct {
	Model string `json:"model"`

	// Instructions is the system prompt; the server adds none.
	Instructions string `json:"instructions,omitzero"`

	Messages []*Message `json:"messages"`

	// Tools are declared to the model; they run on the client.
	Tools Tools `json:"tools,omitzero"`

	// Stream answers with server-sent events rather than one response. Image models do not stream.
	Stream bool `json:"stream,omitzero"`

	GenerationConfig *GenerationConfig `json:"generation_config,omitzero"`

	// ResponseFormat configures the output, at most one entry per output type.
	ResponseFormat []*ResponseFormat `json:"response_format,omitzero"`
}

// LogValue logs the request with the bytes of its media replaced by tags.
func (r *GenerateRequest) LogValue() slog.Value {
	return LogValue(r)
}

// GenerationConfig is the configuration of the generation shared by all the models.
type GenerationConfig struct {
	ReasoningLevel  ReasoningLevel `json:"reasoning_level,omitzero"`
	MaxOutputTokens int64          `json:"max_output_tokens,omitzero"`
}

// ResponseFormat configures one output type. The text one carries the schema of a structured output, the image
// one the options of the generated images; the prompt, the source images and the mask are inputs, carried by
// the messages.
type ResponseFormat struct {
	Type string `json:"type"`

	// Text.
	Name   string             `json:"name,omitzero"`
	Schema *jsonschema.Schema `json:"schema,omitzero"`

	// Image.
	Size        string       `json:"size,omitzero"`
	AspectRatio string       `json:"aspect_ratio,omitzero"`
	Quality     ImageQuality `json:"quality,omitzero"`
	Format      ImageFormat  `json:"format,omitzero"`
}

func (r *GenerateRequest) GetTextResponseFormat() *ResponseFormat {
	if len(r.ResponseFormat) == 0 {
		return nil
	}

	for _, format := range r.ResponseFormat {
		if format.Type == ResponseFormatText {
			if format.Schema != nil {
				return format
			}
		}
	}

	return nil
}

// GetImageResponseFormat returns the image output options of the request, nil when the request has none. An
// image model uses its defaults when the options are absent.
func (r *GenerateRequest) GetImageResponseFormat() *ResponseFormat {
	for _, format := range r.ResponseFormat {
		if format != nil && format.Type == ResponseFormatImage {
			return format
		}
	}

	return nil
}

// ImagePrompt returns the prompt of an image generation or edit request: the text of the latest user
// message. Image generation and edit are single turn; text requests do not use it.
func (r *GenerateRequest) ImagePrompt() string {
	for i := len(r.Messages) - 1; i >= 0; i-- {
		message := r.Messages[i]
		if message == nil || message.Role != RoleUser {
			continue
		}

		return message.Contents.CollectText()
	}

	return ""
}

// Images returns the source images of an image generation or edit request, in order; plus the mark if present.
func (r *GenerateRequest) Images() ([]*MediaContent, *MediaContent) {
	sources := make([]*MediaContent, 0)
	var mask *MediaContent
	for _, message := range r.Messages {
		if message == nil || message.Role != RoleUser {
			continue
		}

		for _, content := range message.Contents {
			media, ok := content.(*MediaContent)
			if !ok || media == nil || !media.MediaType.Image() {
				continue
			}

			if media.IsMask() {
				mask = media
				continue
			}

			sources = append(sources, media)
		}
	}

	return sources, mask
}

// ValidateImage checks the provider-independent invariants of an image request.
func (r *GenerateRequest) ValidateImage() error {
	if strings.TrimSpace(r.ImagePrompt()) == "" {
		return errors.New("image request: prompt is required")
	}

	if format := r.GetImageResponseFormat(); format != nil {
		if !format.Quality.Valid() {
			return fmt.Errorf(
				"image request: quality must be auto, low, medium or high, got %q",
				format.Quality,
			)
		}

		if format.Size != "" && format.AspectRatio != "" {
			return errors.New("image request: size and aspect ratio are mutually exclusive")
		}
	}

	sources, masks := 0, 0
	for mi, message := range r.Messages {
		if message == nil || message.Role != RoleUser {
			continue
		}

		for ci, content := range message.Contents {
			media, ok := content.(*MediaContent)
			if !ok {
				continue
			}

			if media == nil {
				return fmt.Errorf("image request: messages[%d].contents[%d]: media is nil", mi, ci)
			}

			if err := media.Validate(); err != nil {
				return fmt.Errorf("image request: messages[%d].contents[%d]: %w", mi, ci, err)
			}

			switch {
			case media.IsMask():
				masks++
			case media.MediaType.Image():
				sources++
			}
		}
	}

	if masks > 1 {
		return fmt.Errorf("image request: at most one mask, got %d", masks)
	}

	if masks > 0 && sources == 0 {
		return errors.New("image request: mask requires at least one source image")
	}

	return nil
}

// Validate checks that the request is well formed, whatever the model; an image request also has to pass
// ValidateImage. It is meant for a request coming from outside the process, as the adapters take the shape of
// the messages for granted.
func (r *GenerateRequest) Validate() error {
	if r.Model == "" {
		return errors.New("model is required")
	}

	if len(r.Messages) == 0 {
		return errors.New("messages are required")
	}

	for i, message := range r.Messages {
		if message == nil {
			return fmt.Errorf("messages[%d]: null message", i)
		}
	}

	for i, declared := range r.Tools {
		if declared == nil || declared.Name() == "" {
			return fmt.Errorf("tools[%d]: name is required", i)
		}
	}

	if config := r.GenerationConfig; config != nil {
		if !config.ReasoningLevel.Valid() {
			return fmt.Errorf("unknown reasoning level %q", config.ReasoningLevel)
		}

		if config.MaxOutputTokens < 0 {
			return errors.New("max_output_tokens must not be negative")
		}
	}

	return r.validateResponseFormat()
}

func (r *GenerateRequest) validateResponseFormat() error {
	seen := make(map[string]struct{}, len(r.ResponseFormat))
	for i, format := range r.ResponseFormat {
		if format == nil {
			return fmt.Errorf("response_format[%d]: null format", i)
		}

		switch format.Type {
		case ResponseFormatText:
			if format.Schema == nil {
				return fmt.Errorf("response_format[%d]: schema is required", i)
			}
		case ResponseFormatImage:
		default:
			return fmt.Errorf("response_format[%d]: unknown type %q", i, format.Type)
		}

		if _, ok := seen[format.Type]; ok {
			return fmt.Errorf("response_format[%d]: more than one %s format", i, format.Type)
		}

		seen[format.Type] = struct{}{}
	}

	return nil
}
