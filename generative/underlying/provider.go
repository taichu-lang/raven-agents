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
	// ProtocolResponses represents OpenAI responses api, endpoint is '/v1/responses'.
	ProtocolResponses Protocol = "responses"

	// ProtocolMessages represents Claude messages api, endpoint is '/v1/messages'.
	ProtocolMessages Protocol = "messages"

	// ProtocolImages represents OpenAI images api, endpoints are '/v1/images/generations' and
	// '/v1/images/edits'.
	ProtocolImages Protocol = "images"

	// ProtocolInteractions represents Gemini interactions api for both text and images, endpoint is
	// '/v1beta/interactions'.
	ProtocolInteractions Protocol = "interactions"

	// ProtocolRaven represents the generation api of the apiserver for both text and images, endpoint is
	// '/v1/generations'. Only the caller speaks it: the server generates with the provider it picks for the
	// model.
	ProtocolRaven Protocol = "raven"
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

	// Protocol is the api the provider speaks. When empty, the lab of the model decides, see
	// generative.NewProvider.
	Protocol Protocol `yaml:"protocol,omitzero" json:"protocol,omitzero"`

	// BaseURL is the root of the api without the version, ex: https://api.openai.com, https://api.anthropic.com
	// or https://generativelanguage.googleapis.com. It may carry a path prefix, ex: https://gw.example/api. For
	// ProtocolRaven it may also carry a query, which is sent with every request.
	BaseURL string `yaml:"base_url" json:"base_url"`

	// The resource paths under BaseURL, only used by ProtocolResponses and ProtocolImages. The other protocols
	// have fixed ones.

	// TextPath is used for text generation, /v1/responses by default.
	TextPath string `yaml:"text_path,omitzero"       json:"text_path,omitzero"`
	// ImageGenPath is used for image generation, /v1/images/generations by default.
	ImageGenPath string `yaml:"image_gen_path,omitzero"  json:"image_gen_path,omitzero"`
	// ImageEditPath is used for image editing, /v1/images/edits by default.
	ImageEditPath string `yaml:"image_edit_path,omitzero" json:"image_edit_path,omitzero"`

	// Alias is the model id used in the backend provider.
	Alias string `yaml:"alias,omitempty" json:"alias,omitzero"`

	// UseMediaReference exchanges the media with the provider as references to the library: it takes them as
	// they are, and answers the generated images as references it saved. ProtocolRaven does not imply it: a
	// server may forward to another one that has a library of its own.
	UseMediaReference bool `yaml:"use_media_reference,omitzero" json:"use_media_reference,omitzero"`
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

// Provider defines the generation capability of a model provider. The provider instance is bound to one model
// catalog, so Generate serves every output modality the model supports.
type Provider interface {
	Generate(ctx context.Context, input *GenerateRequest) ResponseStream
}
