package underlying

import (
	"context"
	"errors"
	"iter"
	"log/slog"
	"reflect"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/taichu-lang/raven-agents/tool"
)

type ResponseStream = iter.Seq2[*ResponseChunk, error]

// Protocol declares the model family and the api schema used by the provider.
type Protocol string

const (
	// ProtocolCompletion represents OpenAI completion api, endpoint is '/v1/chat/completions'.
	ProtocolCompletion Protocol = "completion"

	// ProtocolResponses represents OpenAI responses api, endpoint is '/v1/responses'.
	ProtocolResponses Protocol = "responses"

	// ProtocolClaude represents Claude message api, endpoint is '/v1/messages'.
	ProtocolClaude Protocol = "claude"
)

// ToolSearchToolName is the broadcast name of the tool search entry (name as protocol): an adapter that
// supports the native form (ex: OpenAI tool_search with client execution) renders the tool carrying this name
// as the native item instead of a plain function tool.
const ToolSearchToolName = "tool_search"

// ProviderOptions is the constructor options of an instance of llm provider. Different models in the same
// family may have different instructions, context windows size, and conversation history (ex: reasoning) may
// not be directly transferable to another model. So by design, each provider instance owns the `model` and
// `instructions`.
type ProviderOptions struct {
	ApiKey string `yaml:"api_key"               json:"api_key"`
	// TODO(Leo): remove. Use instructions in GenerateRequest instead.
	Instructions string   `yaml:"instructions,omitzero" json:"instructions,omitzero"`
	Catalog      *Catalog `yaml:"catalog"               json:"catalog"`

	// ChatURL is the full endpoint used for text generation, ex: https://api.openai.com/v1/responses, or
	// https://generativelanguage.googleapis.com/v1beta/interactions for the models of Google.
	ChatURL string `yaml:"chat_url,omitzero"       json:"chat_url,omitzero"`
	// ImageGenURL is used for image generation, ex: https://api.openai.com/v1/images/generations. The models of
	// Google generate and edit images at this one endpoint, which defaults to ChatURL.
	ImageGenURL string `yaml:"image_gen_url,omitzero"  json:"image_gen_url,omitzero"`
	// ImageEditURL is used for image editing, ex: https://api.openai.com/v1/images/edits
	ImageEditURL string `yaml:"image_edit_url,omitzero" json:"image_edit_url,omitzero"`
	// Alias is the model id used in the backend provider.
	Alias string `yaml:"alias,omitempty"         json:"alias,omitzero"`
}

func (p *ProviderOptions) Validate() error {
	if p.Catalog == nil {
		return errors.New("catalog is required")
	}

	return nil
}

func WithTextOutputFormat[Out any]() (string, *jsonschema.Schema) {
	schema, err := tool.SchemaFor[Out]()
	if err != nil {
		slog.Error("failed to resolve output format", "err", err)
		return "", nil
	}

	var zero Out
	t := reflect.TypeOf(&zero).Elem()

	return t.Name(), schema
}

// ImageStream is the pull-based stream of image generation chunks, mirroring ResponseStream. The terminal chunk
// always carries Result.
type ImageStream = iter.Seq2[*ImageChunk, error]

// Provider defines the full set of capabilities a model provider offers:
// - GenText: input is text/image/file, output is text
// - GenImageStream: input is text/image, output is image. Streaming
// - GenImage: input is text/image, output is image. Non-streaming
//
// If a provider does not support a capability, it may implement it as e.g. panic("not implemented").
// Callers should decide based on the model's catalog.
type Provider interface {
	GenText(ctx context.Context, input *GenerateRequest) ResponseStream
	GenImageStream(ctx context.Context, req *ImageRequest) (ImageStream, error)
	GenImage(ctx context.Context, req *ImageRequest) (*ImageResult, error)
}
