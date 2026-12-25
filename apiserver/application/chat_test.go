package application

import (
	"context"
	"log/slog"
	"testing"

	"github.com/taichu-lang/raven-agents/agent"
	"github.com/taichu-lang/raven-agents/apiserver/configs"
	"github.com/taichu-lang/raven-agents/apiserver/domain"
	"github.com/taichu-lang/raven-agents/generative/underlying"
	"github.com/taichu-lang/raven-agents/sandbox"
	"github.com/taichu-lang/raven-agents/sandbox/local"
	"github.com/taichu-lang/raven-agents/tool"
)

type echoRouter struct{}

func (echoRouter) Pick(_ context.Context, model string) *underlying.ProviderOptions {
	return &underlying.ProviderOptions{Catalog: &underlying.Catalog{ID: model}}
}

// The middlewares, ex: metering, are built for MainModel, so it must name the model that runs even when the
// request leaves it out.
func TestMainModelIsTheModelThatRuns(t *testing.T) {
	service := &ChatService{
		cfg:    &configs.Config{DefaultTextModel: "default-text", DefaultImageModel: "default-image"},
		router: echoRouter{},
	}

	tests := []struct {
		kind  underlying.ModelKind
		model string
		want  string
	}{
		{underlying.ModelKindText, "", "default-text"},
		{underlying.ModelKindText, "picked", "picked"},
		{underlying.ModelKindImage, "", "default-image"},
		{underlying.ModelKindImage, "picked", "picked"},
	}

	for _, test := range tests {
		provider := service.prepareProviderContext(
			t.Context(),
			&domain.ChatRequest{Kind: test.kind, Model: test.model},
		)
		if got := provider.MainModel(); got != test.want || provider.MainProvider().Catalog.ID != got {
			t.Errorf(
				"%s %q: main model = %q, provider serves %q, want %q",
				test.kind, test.model, got, provider.MainProvider().Catalog.ID, test.want,
			)
		}
	}
}

// mapRouter serves the listed models only.
type mapRouter map[string]*underlying.ProviderOptions

func (r mapRouter) Pick(_ context.Context, model string) *underlying.ProviderOptions {
	return r[model]
}

// The service has no store, so the test also proves that a refused request stores nothing.
func TestChatRefusesUnavailableModels(t *testing.T) {
	imageModel := &underlying.Catalog{ID: "image", Modalities: underlying.Modalities{Output: []string{"image"}}}
	router := mapRouter{
		"text":  {Catalog: &underlying.Catalog{ID: "text"}},
		"image": {Catalog: imageModel},
	}

	tests := map[string]struct {
		defaultText string
		kind        underlying.ModelKind
		model       string
	}{
		"unknown text model":     {"text", underlying.ModelKindText, "unknown"},
		"unserved default text":  {"unserved", underlying.ModelKindText, ""},
		"unserved default image": {"text", underlying.ModelKindImage, ""},
		"image without text":     {"unserved", underlying.ModelKindImage, "image"},
		"image model in a text":  {"text", underlying.ModelKindText, "image"},
		"text model in an image": {"text", underlying.ModelKindImage, "text"},
		"missing kind":           {"text", "", "text"},
	}

	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			service := &ChatService{
				cfg:    &configs.Config{DefaultTextModel: test.defaultText, DefaultImageModel: "unserved"},
				logger: slog.Default(),
				media:  &MediaService{},
				router: router,
			}

			request := &domain.ChatRequest{Kind: test.kind, Model: test.model}
			if _, code := service.Chat(t.Context(), request); code != domain.ApiCodeResourceUnavailable {
				t.Fatalf("got code %d, want %d", code, domain.ApiCodeResourceUnavailable)
			}
		})
	}
}

// A server has no sandbox of its own: the execution tools exist only when the request picks one.
func TestChatToolsSandboxFromContext(t *testing.T) {
	service := &ChatService{cfg: &configs.Config{}}
	picked := local.NewProvider()
	for want, ctx := range map[sandbox.Provider]context.Context{
		nil:    t.Context(),
		picked: sandbox.ContextWithProvider(t.Context(), picked),
	} {
		options := &agent.AgentOptions{}
		service.addChatTools(ctx, 1, options, tool.NewToolRegistry(nil))
		if options.SandboxProvider != want {
			t.Errorf("sandbox = %v, want %v", options.SandboxProvider, want)
		}
	}
}
