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

// reasoningOptionEffort is the effort value in ReasoningOptions.
const reasoningOptionEffort = "effort"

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

// ReasoningLevel is the effort of a reasoning model, the same for all the providers: each adapter maps it onto
// the effort its model takes, see Catalog.ReasoningEffort.
type ReasoningLevel string

const (
	ReasoningLevelNone   ReasoningLevel = "none"
	ReasoningLevelLow    ReasoningLevel = "low"
	ReasoningLevelMedium ReasoningLevel = "medium"
	ReasoningLevelHigh   ReasoningLevel = "high"
)

// Valid reports whether the level is one of the levels; empty is valid and means the default of the model.
func (l ReasoningLevel) Valid() bool {
	switch l {
	case "", ReasoningLevelNone, ReasoningLevelLow, ReasoningLevelMedium, ReasoningLevelHigh:
		return true
	default:
		return false
	}
}

// reasoningEffortScale orders the effort values the providers take, from the least to the most effort.
var reasoningEffortScale = []string{"none", "minimal", "low", "medium", "high", "xhigh", "max"}

// ReasoningEffort returns the effort value of the model closest to the level, preferring the lesser effort
// between two equally close ones. It is empty for an empty level, a model that is not a reasoning one, or a
// model listing no effort value, which the adapters leave to the default of the model. The values outside
// reasoningEffortScale are skipped.
//
// TODO(Leo): only the "effort" option is read: "toggle" (turning the thinking off) and "budget_tokens" are left
// out, as each upstream takes them by a field of its own, see the reasoning of the openai adapter.
func (c *Catalog) ReasoningEffort(level ReasoningLevel) string {
	target := slices.Index(reasoningEffortScale, string(level))
	if target < 0 || !c.Reasoning {
		return ""
	}

	best, bestDistance := "", len(reasoningEffortScale)
	for _, option := range c.ReasoningOptions {
		if option.Type != reasoningOptionEffort {
			continue
		}

		for _, value := range option.Values {
			index := slices.Index(reasoningEffortScale, value)
			if index < 0 {
				continue
			}

			distance := index - target
			if distance < 0 {
				distance = -distance
			}

			if distance < bestDistance || (distance == bestDistance && index < target) {
				best, bestDistance = value, distance
			}
		}
	}

	return best
}
