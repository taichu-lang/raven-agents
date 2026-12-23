package gemini

import (
	"context"
	"errors"
	"log/slog"

	"github.com/taichu-lang/raven-agents/agent/util"
	"github.com/taichu-lang/raven-agents/generative/underlying"
	"google.golang.org/genai/interactions"
	"google.golang.org/genai/interactions/models/components"
	"google.golang.org/genai/interactions/models/operations"
)

const (
	// defaultBaseURL is used when the options do not set one.
	defaultBaseURL = "https://generativelanguage.googleapis.com"

	// apiVersion is the version of the Interactions api, which the SDK puts between the base url and the path.
	apiVersion = "v1beta"
)

// Provider implements underlying.Provider with the Gemini Interactions api, which serves both text and images.
type Provider struct {
	client  *interactions.Interactions
	options *underlying.ProviderOptions
	logger  *slog.Logger
}

var _ underlying.Provider = (*Provider)(nil)

func NewProvider(options *underlying.ProviderOptions) *Provider {
	baseURL := options.BaseURL
	if baseURL == "" {
		baseURL = defaultBaseURL
	}

	// The service client is built directly rather than with genai.NewClient, which would let the GOOGLE_* and
	// GEMINI_* environment variables override the options.
	client := interactions.New(
		interactions.WithServerURL(baseURL),
		interactions.WithAPIVersion(apiVersion),
		interactions.WithClient(util.StreamClient),
		interactions.WithSecurity(components.Security{AccessToken: &options.ApiKey}),
	).Interactions

	return &Provider{
		client:  client,
		options: options,
		logger:  slog.With("provider", "gemini"),
	}
}

func (p *Provider) modelID() string {
	if p.options.Alias != "" {
		return p.options.Alias
	}

	return p.options.Catalog.ID
}

func (p *Provider) Generate(ctx context.Context, input *underlying.GenerateRequest) underlying.ResponseStream {
	if p.options.Catalog.Kind() == underlying.ModelKindImage {
		if input.GetTextResponseFormat() != nil {
			return errorStream(errors.New("gemini: image model does not support text response format"))
		}

		return p.generateImage(ctx, input)
	}

	if input.GetImageResponseFormat() != nil {
		return errorStream(errors.New("gemini: text model does not support image response format"))
	}

	return p.generateText(ctx, input)
}

func errorStream(err error) underlying.ResponseStream {
	return func(yield func(*underlying.ResponseChunk, error) bool) {
		yield(nil, err)
	}
}

func (p *Provider) generateText(
	ctx context.Context,
	input *underlying.GenerateRequest,
) underlying.ResponseStream {
	return func(yield func(*underlying.ResponseChunk, error) bool) {
		params, err := p.newInteraction(input)
		if err != nil {
			p.logger.Error("invalid generation request", "err", err)
			yield(nil, err)
			return
		}

		p.logger.Debug("request of generation", "input", input)

		response, err := p.client.Create(ctx, operations.CreateInteractionRequest{
			Body: operations.NewCreateInteractionRequestBody(*params),
		})
		if err != nil {
			p.logger.Error("failed to create interaction", "err", err)
			yield(nil, err)
			return
		}

		result := newAccumulator()
		switch {
		case response.InteractionSSEStreamEvent != nil:
			stream := response.InteractionSSEStreamEvent
			defer stream.Close()

			for stream.Next() {
				if chunk := result.onEvent(&stream.Value().Data); chunk != nil && !yield(chunk, nil) {
					return
				}
			}

			if err := stream.Err(); err != nil {
				p.logger.Error("generation stream failed", "err", err)
				yield(nil, err)
				return
			}

		case response.Interaction != nil:
			result.onInteraction(response.Interaction)

		default:
			yield(nil, errors.New("gemini: empty response"))
			return
		}

		if err := result.failure(); err != nil {
			p.logger.Error("generation failed", "err", err)
			yield(nil, err)
			return
		}

		// Ensure that `usage` event comes before `final` event, as the other providers do.
		if usage := result.usageChunk(); usage != nil && !yield(usage, nil) {
			return
		}

		yield(result.finalChunk(), nil)
	}
}
