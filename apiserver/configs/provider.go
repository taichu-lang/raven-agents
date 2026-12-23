package configs

import "github.com/taichu-lang/raven-agents/generative/underlying"

type ModelTransform struct {
	// Model is the standard model id.
	Model string `json:"model" yaml:"model"`

	// Alias is the model id used in the provider.
	Alias string `json:"alias" yaml:"alias"`
}

type ModelProvider struct {
	Name   string `json:"name"     yaml:"name"`
	ApiKey string `json:"api_key"  yaml:"api_key"`

	// BaseURL is the root of the api without the version, ex: https://api.openai.com.
	BaseURL string `json:"base_url" yaml:"base_url"`

	// TextProtocol and ImageProtocol are the apis serving the models of each kind. When empty, the lab of the
	// model decides.
	TextProtocol  underlying.Protocol `json:"text_protocol,omitzero"  yaml:"text_protocol,omitempty"`
	ImageProtocol underlying.Protocol `json:"image_protocol,omitzero" yaml:"image_protocol,omitempty"`

	// The resource paths under BaseURL, only used by the responses and images protocols. The other protocols have
	// fixed ones. See underlying.ProviderOptions for the defaults.
	TextPath      string `json:"text_path,omitzero"       yaml:"text_path,omitempty"`
	ImageGenPath  string `json:"image_gen_path,omitzero"  yaml:"image_gen_path,omitempty"`
	ImageEditPath string `json:"image_edit_path,omitzero" yaml:"image_edit_path,omitempty"`

	Transforms []ModelTransform `json:"transforms,omitzero" yaml:"transforms,omitempty"`
}

// GetProtocol returns the api serving the models of the kind.
func (mp *ModelProvider) GetProtocol(kind underlying.ModelKind) underlying.Protocol {
	if kind == underlying.ModelKindImage {
		return mp.ImageProtocol
	}

	return mp.TextProtocol
}

func (mp *ModelProvider) GetAlias(model string) string {
	for _, t := range mp.Transforms {
		if t.Model == model {
			return t.Alias
		}
	}

	return ""
}
