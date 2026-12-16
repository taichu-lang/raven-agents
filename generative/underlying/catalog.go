package underlying

import "slices"

// ModelKind is the main model the conversation used.
type ModelKind string

const (
	// ModelKindText represents the model output is only 'text'.
	ModelKindText ModelKind = "text"
	// ModelKindImage represents the model output contains 'image'.
	ModelKindImage ModelKind = "image"
)

// Lab is the publisher of a model. It decides the model api a provider speaks by default, see
// generative.NewProvider.
type Lab string

const (
	LabOpenAI    Lab = "openai"
	LabAnthropic Lab = "anthropic"
	LabGoogle    Lab = "google"
	LabDeepSeek  Lab = "deepseek"
	LabZai       Lab = "z-ai"
	LabMoonshot  Lab = "moonshotai"
	LabMiniMax   Lab = "minimax"
	LabXiaomi    Lab = "xiaomi"
	LabQwen      Lab = "qwen"
	LabTencent   Lab = "tencent"
)

type ReasoningOption struct {
	Type   string   `json:"type"   yaml:"type"`
	Values []string `json:"values" yaml:"values"`
}

type Modalities struct {
	Input  []string `json:"input"  yaml:"input"`
	Output []string `json:"output" yaml:"output"`
}

type Limit struct {
	Context uint64 `json:"context"        yaml:"context"`
	Input   uint64 `json:"input,omitzero" yaml:"input,omitempty"`
	Output  uint64 `json:"output"         yaml:"output"`
}

type Catalog struct {
	ID               string            `json:"id"                         yaml:"id"`
	Name             string            `json:"name"                       yaml:"name"`
	Description      string            `json:"description"                yaml:"description"`
	Family           string            `json:"family"                     yaml:"family"`
	Reasoning        bool              `json:"reasoning"                  yaml:"reasoning"`
	ReasoningOptions []ReasoningOption `json:"reasoning_options,omitzero" yaml:"reasoning_options,omitempty"`
	ToolCall         bool              `json:"tool_call,omitzero"         yaml:"tool_call,omitempty"`
	StructuredOutput bool              `json:"structured_output,omitzero" yaml:"structured_output,omitempty"`
	Modalities       Modalities        `json:"modalities"                 yaml:"modalities"`
	Limit            Limit             `json:"limit"                      yaml:"limit"`
	Protocols        []Protocol        `json:"protocols"                  yaml:"protocols"`
	Lab              Lab               `json:"lab,omitempty"              yaml:"lab,omitempty"`

	// Whether the model supports stream generation.
	Streaming bool `json:"streaming,omitzero" yaml:"streaming,omitempty"`
}

// AcceptsImage reports whether the model takes images as input.
func (c *Catalog) AcceptsImage() bool {
	return slices.Contains(c.Modalities.Input, "image")
}

// AcceptsPDF reports whether the model takes pdf documents as input.
func (c *Catalog) AcceptsPDF() bool {
	return slices.Contains(c.Modalities.Input, "pdf")
}

func (c *Catalog) Kind() ModelKind {
	if slices.Contains(c.Modalities.Output, "image") {
		return ModelKindImage
	}

	return ModelKindText
}
