package generative

import (
	"testing"

	"github.com/taichu-lang/raven-agents/generative/gemini"
	"github.com/taichu-lang/raven-agents/generative/openai"
	"github.com/taichu-lang/raven-agents/generative/underlying"
)

func TestNewProviderByLab(t *testing.T) {
	newProvider := func(lab underlying.Lab) underlying.Provider {
		return NewProvider(&underlying.ProviderOptions{Catalog: &underlying.Catalog{Lab: lab}})
	}

	if provider, ok := newProvider(underlying.LabGoogle).(*gemini.Provider); !ok {
		t.Errorf("google models are served by %T", provider)
	}

	for _, lab := range []underlying.Lab{underlying.LabOpenAI, underlying.LabDeepSeek, ""} {
		if provider, ok := newProvider(lab).(*openai.Provider); !ok {
			t.Errorf("%q models are served by %T", lab, provider)
		}
	}
}
