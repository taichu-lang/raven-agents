package application

import (
	"context"
	"testing"

	"github.com/taichu-lang/raven-agents/apiserver/configs"
	"github.com/taichu-lang/raven-agents/apiserver/domain"
	"github.com/taichu-lang/raven-agents/generative/underlying"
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
