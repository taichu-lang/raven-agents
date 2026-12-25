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
		underlying.ProtocolRaven:        "*raven.Provider",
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

func TestDefaultMiddlewares(t *testing.T) {
	metering := &middlewareRecorder{name: "metering"}
	catalog := func(input, output string) *underlying.Catalog {
		return &underlying.Catalog{Modalities: underlying.Modalities{
			Input: []string{"text", input}, Output: []string{output},
		}}
	}

	tests := []struct {
		name              string
		catalog           *underlying.Catalog
		media             underlying.MediaStore
		useMediaReference bool
		want              []Middleware
	}{
		{"text", catalog("image", "text"), memoryMedia{}, false, []Middleware{
			&StructuredOutputMiddleware{}, &MediaMiddleware{}, metering,
		}},
		{"text without media", catalog("image", "text"), nil, false, []Middleware{
			&StructuredOutputMiddleware{}, metering,
		}},
		{"text by reference", catalog("image", "text"), memoryMedia{}, true, []Middleware{
			&StructuredOutputMiddleware{}, metering,
		}},
		{"image", catalog("image", "image"), memoryMedia{}, false, []Middleware{
			metering, &ImageMediaMiddleware{},
		}},
		{"image without media", catalog("image", "image"), nil, false, []Middleware{metering}},
		{"image by reference", catalog("image", "image"), memoryMedia{}, true, []Middleware{
			metering,
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			options := &underlying.ProviderOptions{
				Catalog:           test.catalog,
				UseMediaReference: test.useMediaReference,
			}
			got := defaultMiddlewares(options, test.media, []Middleware{metering})
			if len(got) != len(test.want) {
				t.Fatalf("middlewares = %+v, want %+v", got, test.want)
			}

			for i := range got {
				if fmt.Sprintf("%T", got[i]) != fmt.Sprintf("%T", test.want[i]) {
					t.Errorf("middlewares[%d] = %T, want %T", i, got[i], test.want[i])
				}

				if media, ok := got[i].(*MediaMiddleware); ok &&
					media.budget != (MediaBudget{Images: DefaultMediaBudget}) {
					t.Errorf("budget = %+v", media.budget)
				}
			}
		})
	}
}
