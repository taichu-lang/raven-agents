package configs

import "context"

type ModelTransform struct {
	// Model is the standard model id.
	Model string `json:"model" yaml:"model"`

	// Alias is the model id used in the provider.
	Alias string `json:"alias" yaml:"alias"`
}

type ModelProvider struct {
	Name       string           `json:"name"                yaml:"name"`
	ApiKey     string           `json:"api_key"             yaml:"api_key"`
	ChatURL    string           `json:"chat_url"            yaml:"chat_url"`
	Transforms []ModelTransform `json:"transforms,omitzero" yaml:"transforms,omitempty"`
}

func (mp *ModelProvider) GetAlias(model string) string {
	for _, t := range mp.Transforms {
		if t.Model == model {
			return t.Alias
		}
	}

	return ""
}

type modelProviderContextKey struct{}

// ContextWithModelProvider installs a provider for the duration of one request. The chat service prefers it
// over the provider named by the catalog, which lets a deployment route a model to a provider other than the
// configured one (ex: a per-user provider held upstream).
func ContextWithModelProvider(ctx context.Context, provider *ModelProvider) context.Context {
	return context.WithValue(ctx, modelProviderContextKey{}, provider)
}

// ModelProviderFromContext returns the provider installed by ContextWithModelProvider, or nil.
func ModelProviderFromContext(ctx context.Context) *ModelProvider {
	provider, _ := ctx.Value(modelProviderContextKey{}).(*ModelProvider)
	return provider
}
