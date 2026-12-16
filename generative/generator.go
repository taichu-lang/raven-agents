package generative

import (
	"context"
	"log/slog"

	"github.com/taichu-lang/raven-agents/generative/gemini"
	"github.com/taichu-lang/raven-agents/generative/openai"
	"github.com/taichu-lang/raven-agents/generative/underlying"
)

// RunFunc declares the abstract entrypoint for nodes (ex: llm, middleware) in the agent.
type RunFunc = func(ctx context.Context, messages []*underlying.Message, options *underlying.GenOptions) underlying.ResponseStream

type Runner struct {
	logger     *slog.Logger
	underlying underlying.Provider

	// entrypoint for the agent, which combines all the middlewares.
	entrypoint RunFunc
}

// NewRunner builds a Runner with the default middleware chain followed by the given extra middlewares. An extra
// middleware therefore runs closest to the provider and observes the raw response stream, which makes it the
// injection point for per-call concerns like metering.
func NewRunner(options *underlying.ProviderOptions, extra ...Middleware) *Runner {
	a := &Runner{
		logger:     slog.Default().With("runner", "generator"),
		underlying: NewProvider(options),
	}

	middlewares := append(
		[]Middleware{NewStructuredOutputMiddleware(), NewLoggerMiddleware(a.logger)},
		extra...,
	)

	// -> structured_output::run
	//   -> logger::run
	//      -> generator::gen
	//      <- generator::chunk
	//   <- logger::next
	// <- structured_output::next
	chain := compileRunChain(a.invoke, middlewares)
	a.entrypoint = func(ctx context.Context, messages []*underlying.Message, options *underlying.GenOptions) underlying.ResponseStream {
		ctx, messages, options = a.beforeRun(ctx, messages, options)
		return chain(ctx, messages, options)
	}

	return a
}

func (a *Runner) RunText(ctx context.Context, text string) underlying.ResponseStream {
	return a.entrypoint(ctx, []*underlying.Message{
		underlying.NewMessage(underlying.RoleUser, underlying.MessageContents{
			underlying.NewTextContent(text),
		}),
	}, nil)
}

func (a *Runner) Run(
	ctx context.Context,
	messages []*underlying.Message,
	options ...underlying.WithGenOption,
) underlying.ResponseStream {
	opts := underlying.ApplyGenOptions(options)
	return a.entrypoint(ctx, messages, opts)
}

func (a *Runner) invoke(
	ctx context.Context,
	messages []*underlying.Message,
	options *underlying.GenOptions,
) underlying.ResponseStream {
	return a.underlying.GenText(ctx, messages, options)
}

func (a *Runner) beforeRun(
	ctx context.Context,
	messages []*underlying.Message,
	options *underlying.GenOptions,
) (context.Context, []*underlying.Message, *underlying.GenOptions) {
	options = options.WithDefaults()
	return ctx, messages, options
}

// NewProvider builds the provider of the options, ex: for direct image generation that bypasses the runner
// middlewares.
func NewProvider(options *underlying.ProviderOptions) underlying.Provider {
	if err := options.Validate(); err != nil {
		panic(err)
	}

	// TODO(Leo): create provider based on protocol. Until then the lab of the model decides: Google models
	// speak the Gemini api, all the others the OpenAI Responses api.
	switch options.Catalog.Lab {
	case underlying.LabGoogle:
		return gemini.NewProvider(options)
	default:
		return openai.NewProvider(options)
	}
}

// documentsOf returns the documents attached to a user message; only users attach documents.
func documentsOf(message *underlying.Message) []*underlying.MediaContent {
	documents := make([]*underlying.MediaContent, 0)
	if message.Role != underlying.RoleUser {
		return documents
	}

	for _, content := range message.Contents {
		if media, ok := content.(*underlying.MediaContent); ok && media.MediaType.Document() {
			documents = append(documents, media)
		}
	}

	return documents
}

// mediaOf returns the images of the message, including those of its tool results.
func mediaOf(message *underlying.Message) []*underlying.MediaContent {
	images := make([]*underlying.MediaContent, 0)
	for _, content := range message.Contents {
		switch c := content.(type) {
		case *underlying.MediaContent:
			if c.MediaType.Image() {
				images = append(images, c)
			}
		case *underlying.ToolResultContent:
			for _, media := range c.Media {
				if media.MediaType.Image() {
					images = append(images, media)
				}
			}
		}
	}

	return images
}

// LatestGeneratedImage returns the last image produced in the messages, by the image model (an assistant
// message) or by the image tool (a tool result).
func LatestGeneratedImage(messages []*underlying.Message) []*underlying.MediaContent {
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].Role == underlying.RoleUser {
			continue
		}

		if images := mediaOf(messages[i]); len(images) > 0 {
			return images[len(images)-1:]
		}
	}

	return nil
}
