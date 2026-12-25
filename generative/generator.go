package generative

import (
	"context"
	"log/slog"

	"github.com/taichu-lang/raven-agents/generative/claude"
	"github.com/taichu-lang/raven-agents/generative/gemini"
	"github.com/taichu-lang/raven-agents/generative/openai"
	"github.com/taichu-lang/raven-agents/generative/raven"
	"github.com/taichu-lang/raven-agents/generative/underlying"
)

// RunFunc declares the abstract entrypoint for nodes (ex: llm, middleware) in the agent.
type RunFunc = func(ctx context.Context, input *underlying.GenerateRequest) underlying.ResponseStream

type Runner struct {
	logger     *slog.Logger
	underlying underlying.Provider
	kind       underlying.ModelKind

	// entrypoint for the agent, which combines all the middlewares.
	entrypoint RunFunc
}

// NewRunner builds the runner of the model with the default middlewares of its kind, see defaultMiddlewares.
//
// The media is the library the references of the requests are resolved from, and the generated images are saved
// into. Without one, or with UseMediaReference, they go through as they are.
//
// The extra middlewares wrap the call of the provider and observe its response stream, which makes them the
// injection point for per-call concerns like metering.
func NewRunner(
	options *underlying.ProviderOptions,
	media underlying.MediaStore,
	extra ...Middleware,
) *Runner {
	a := &Runner{
		logger: slog.Default().With("runner", "generator"),
		// TODO(Leo): maybe the provider can be constructed outside of agent, then it can use reused.
		underlying: NewProvider(options),
		kind:       options.Catalog.Kind(),
	}

	middlewares := append(
		[]Middleware{NewLoggerMiddleware(a.logger)},
		defaultMiddlewares(options, media, extra)...,
	)

	// -> logger::run
	//    -> middleware::run
	//       -> generator::gen
	//       <- generator::chunk
	//    <- middleware::next
	// <- logger::next
	a.entrypoint = compileRunChain(a.invoke, middlewares)
	return a
}

// defaultMiddlewares places extra among the default middlewares of the kind of the model, from the outermost to
// the innermost:
//
//   - Text: the validation of the structured output, the media, then extra, which sees the request the provider
//     gets.
//   - Image: extra, then the media, so that extra sees a success, and its usage, only when the generated images
//     are saved.
func defaultMiddlewares(
	options *underlying.ProviderOptions,
	media underlying.MediaStore,
	extra []Middleware,
) []Middleware {
	catalog := options.Catalog
	needsMedia := media != nil && !options.UseMediaReference

	middlewares := make([]Middleware, 0, len(extra)+2)
	if catalog.Kind() == underlying.ModelKindImage {
		middlewares = append(middlewares, extra...)
		if needsMedia {
			middlewares = append(middlewares, NewImageMediaMiddleware(media))
		}

		return middlewares
	}

	middlewares = append(middlewares, NewStructuredOutputMiddleware())
	if needsMedia {
		budget := MediaBudget{}
		if catalog.AcceptsImage() {
			budget.Images = DefaultMediaBudget
		}

		if catalog.AcceptsPDF() {
			budget.PDFs = DefaultDocumentBudget
		}

		middlewares = append(middlewares, NewMediaMiddleware(media, budget))
	}

	return append(middlewares, extra...)
}

func (a *Runner) TaskKind() underlying.ModelKind {
	return a.kind
}

func (a *Runner) RunText(ctx context.Context, text string) underlying.ResponseStream {
	return a.entrypoint(ctx, &underlying.GenerateRequest{Messages: []*underlying.Message{
		underlying.NewMessage(underlying.RoleUser, underlying.MessageContents{
			underlying.NewTextContent(text),
		}),
	}, Stream: true})
}

func (a *Runner) Run(ctx context.Context, input *underlying.GenerateRequest) underlying.ResponseStream {
	return a.entrypoint(ctx, input)
}

func (a *Runner) invoke(ctx context.Context, input *underlying.GenerateRequest) underlying.ResponseStream {
	return a.underlying.Generate(ctx, input)
}

// NewProvider builds the provider of the options, ex: for direct image generation that bypasses the runner
// middlewares.
func NewProvider(options *underlying.ProviderOptions) underlying.Provider {
	if err := options.Validate(); err != nil {
		panic(err)
	}

	switch options.Protocol {
	case underlying.ProtocolMessages:
		return claude.NewProvider(options)
	case underlying.ProtocolInteractions:
		return gemini.NewProvider(options)
	case underlying.ProtocolResponses, underlying.ProtocolImages:
		return openai.NewProvider(options)
	case underlying.ProtocolRaven:
		return raven.NewProvider(options)
	case "":
	default:
		slog.Warn("unsupported protocol, using the default one of the lab", "protocol", options.Protocol)
	}

	// Without a protocol the lab of the model decides: Google models speak the Gemini api, all the others the
	// OpenAI ones.
	if options.Catalog.Lab == underlying.LabGoogle {
		return gemini.NewProvider(options)
	}

	return openai.NewProvider(options)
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
