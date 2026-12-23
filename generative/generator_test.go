package generative

import (
	"fmt"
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

// The protocol of the provider wins over the lab of the model.
func TestNewProviderByProtocol(t *testing.T) {
	for protocol, want := range map[underlying.Protocol]string{
		underlying.ProtocolResponses:    "*openai.Provider",
		underlying.ProtocolImages:       "*openai.Provider",
		underlying.ProtocolMessages:     "*claude.Provider",
		underlying.ProtocolInteractions: "*gemini.Provider",
	} {
		for _, lab := range []underlying.Lab{underlying.LabGoogle, underlying.LabAnthropic} {
			provider := NewProvider(&underlying.ProviderOptions{
				Protocol: protocol,
				Catalog:  &underlying.Catalog{Lab: lab},
			})
			if got := fmt.Sprintf("%T", provider); got != want {
				t.Errorf("protocol %q with a model of %q is served by %s, want %s", protocol, lab, got, want)
			}
		}
	}
}
