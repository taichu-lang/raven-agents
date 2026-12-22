package gemini

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strings"

	"github.com/taichu-lang/raven-agents/agent/util"
	"github.com/taichu-lang/raven-agents/generative/underlying"
	"google.golang.org/genai/interactions"
	"google.golang.org/genai/interactions/models/components"
	"google.golang.org/genai/interactions/models/operations"
)

// defaultChatURL is the endpoint used when the options do not set one.
const defaultChatURL = "https://generativelanguage.googleapis.com/v1beta/interactions"

// interactionsPath is the endpoint the SDK appends to the server url and the api version on its own.
const interactionsPath = "/interactions"

// Provider implements underlying.Provider with the Gemini Interactions api, which serves both text and images.
type Provider struct {
	client      *interactions.Interactions
	imageClient *interactions.Interactions
	options     *underlying.ProviderOptions
	logger      *slog.Logger

	// err and imageErr are the configuration errors reported by every text and image generation.
	err      error
	imageErr error
}

var _ underlying.Provider = (*Provider)(nil)

func NewProvider(options *underlying.ProviderOptions) *Provider {
	p := &Provider{
		options: options,
		logger:  slog.With("provider", "gemini"),
	}

	p.client, p.err = newClient(options.ChatURL, &options.ApiKey)

	// Generating and editing images share one endpoint, the same as text unless set apart, so ImageEditURL is
	// not used.
	imageURL := options.ImageGenURL
	if imageURL == "" {
		imageURL = options.ChatURL
	}

	p.imageClient, p.imageErr = newClient(imageURL, &options.ApiKey)
	return p
}

func newClient(endpoint string, apiKey *string) (*interactions.Interactions, error) {
	serverURL, apiVersion, err := splitChatURL(endpoint)
	if err != nil {
		return nil, err
	}

	// The service client is built directly rather than with genai.NewClient, which would let the GOOGLE_* and
	// GEMINI_* environment variables override the options.
	return interactions.New(
		interactions.WithServerURL(serverURL),
		interactions.WithAPIVersion(apiVersion),
		interactions.WithClient(util.StreamClient),
		interactions.WithSecurity(components.Security{AccessToken: apiKey}),
	).Interactions, nil
}

// splitChatURL splits the full endpoint (ex: https://generativelanguage.googleapis.com/v1beta/interactions)
// into the server url and the api version the SDK builds it from. Any other endpoint is refused, ex: the
// /v1/responses of a relay, as it does not speak this api.
func splitChatURL(chatURL string) (serverURL, apiVersion string, err error) {
	if chatURL == "" {
		chatURL = defaultChatURL
	}

	invalid := fmt.Errorf("gemini: url %q must look like %s", chatURL, defaultChatURL)

	base, ok := strings.CutSuffix(strings.TrimRight(chatURL, "/"), interactionsPath)
	if !ok {
		return "", "", invalid
	}

	parsed, err := url.Parse(base)
	if err != nil || parsed.Host == "" {
		return "", "", invalid
	}

	index := strings.LastIndex(parsed.Path, "/")
	if index < 0 || index == len(parsed.Path)-1 {
		return "", "", invalid
	}

	apiVersion = parsed.Path[index+1:]
	return strings.TrimSuffix(base, "/"+apiVersion), apiVersion, nil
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
		if p.err != nil {
			p.logger.Error("invalid provider options", "err", p.err)
			yield(nil, p.err)
			return
		}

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
