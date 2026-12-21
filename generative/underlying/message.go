package underlying

import (
	"log/slog"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/google/uuid"
	"github.com/taichu-lang/raven-agents/tool"
)

type MessageContents []MessageContent

type Role string

const (
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
	RoleSystem    Role = "system"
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
	Tools []tool.SchemaTool `json:"tools,omitzero"`

	// Stream answers with server-sent events rather than one response. Image models do not stream.
	Stream bool `json:"stream,omitzero"`

	GenerationConfig *GenerationConfig `json:"generation_config,omitzero"`

	// ResponseFormat configures the output, at most one entry per output type.
	ResponseFormat []*ResponseFormat `json:"response_format,omitzero"`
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
