package configs

type ModelTransform struct {
	// Model is the standard model id.
	Model string `json:"model" yaml:"model"`

	// Alias is the model id used in the provider.
	Alias string `json:"alias" yaml:"alias"`
}

type ModelProvider struct {
	Name    string `json:"name"                yaml:"name"`
	ApiKey  string `json:"api_key"             yaml:"api_key"`
	ChatURL string `json:"chat_url"            yaml:"chat_url"`

	// ImageGenURL and ImageEditURL are the image endpoints of the provider, ex:
	// https://api.openai.com/v1/images/generations and https://api.openai.com/v1/images/edits.
	ImageGenURL  string           `json:"image_gen_url,omitzero"  yaml:"image_gen_url,omitempty"`
	ImageEditURL string           `json:"image_edit_url,omitzero" yaml:"image_edit_url,omitempty"`
	Transforms   []ModelTransform `json:"transforms,omitzero" yaml:"transforms,omitempty"`
}

func (mp *ModelProvider) GetAlias(model string) string {
	for _, t := range mp.Transforms {
		if t.Model == model {
			return t.Alias
		}
	}

	return ""
}
