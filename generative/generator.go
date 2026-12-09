package generative

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/taichu-lang/raven-agents/generative/openai"
	"github.com/taichu-lang/raven-agents/generative/underlying"
)

const maxSourceImages = 6

// RunFunc declares the abstract entrypoint for nodes (ex: llm, middleware) in the agent.
type RunFunc = func(ctx context.Context, messages []*underlying.Message, options *underlying.GenOptions) underlying.ResponseStream

type Runner struct {
	logger     *slog.Logger
	underlying underlying.Provider

	// entrypoint for the agent, which combines all the middlewares.
	entrypoint RunFunc

	media underlying.MediaStore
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

// TODO(Leo): add middlewares.
func NewImageRunner(
	options *underlying.ProviderOptions,
	store underlying.MediaStore,
	extra ...Middleware,
) *Runner {
	a := &Runner{
		logger:     slog.Default().With("runner", "generator"),
		underlying: NewProvider(options),
		media:      store,
	}

	a.entrypoint = func(ctx context.Context, messages []*underlying.Message, options *underlying.GenOptions) underlying.ResponseStream {
		return a.InvokeImage(ctx, messages)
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

func (a *Runner) InvokeImage(ctx context.Context, messages []*underlying.Message) underlying.ResponseStream {
	return func(yield func(*underlying.ResponseChunk, error) bool) {
		request, err := a.buildImageRequest(ctx, messages)
		if err != nil {
			yield(nil, err)
			return
		}

		result, err := a.underlying.GenImage(ctx, request)
		if err != nil {
			yield(nil, err)
			return
		}

		message := underlying.NewMessage(underlying.RoleAssistant, make(underlying.MessageContents, 0))
		for _, image := range result.Images {
			if len(image.Data) == 0 {
				// TODO(Leo): download url-oriented results into the media library.
				a.logger.Warn("skip an image returned by url", "uri", image.URI)
				continue
			}

			reference, err := a.media.Save(ctx, image, &underlying.MediaMeta{
				Prompt:    request.Prompt,
				MessageID: message.ID,
			})
			if err != nil {
				yield(nil, fmt.Errorf("save generated image: %w", err))
				return
			}

			message.Contents = append(message.Contents, reference)
		}

		if len(message.Contents) == 0 {
			yield(nil, errors.New("the image model returned no image"))
			return
		}

		// Like the text providers, the usage chunk comes before the final one.
		if result.Usage != nil {
			usage := &underlying.ResponseChunk{
				ID:       message.ID,
				Role:     underlying.RoleAssistant,
				Contents: underlying.MessageContents{result.Usage},
				Type:     underlying.ResponseChunkTypeUsage,
			}
			if !yield(usage, nil) {
				return
			}
		}

		yield(&underlying.ResponseChunk{
			Message:      *message,
			Type:         underlying.ResponseChunkTypeFinal,
			FinishReason: underlying.FinishReasonDone,
		}, nil)
	}
}

func (a *Runner) buildImageRequest(
	ctx context.Context,
	messages []*underlying.Message,
) (*underlying.ImageRequest, error) {
	latest := -1
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].Role == underlying.RoleUser {
			latest = i
			break
		}
	}

	if latest < 0 {
		return nil, errors.New("image generation requires a user message")
	}

	request := &underlying.ImageRequest{
		Prompt: strings.TrimSpace(messages[latest].Contents.CollectText()),
	}

	sources := mediaOf(messages[latest])
	if len(sources) == 0 {
		sources = latestGeneratedImage(messages[:latest])
	}

	if len(sources) > maxSourceImages {
		sources = sources[len(sources)-maxSourceImages:]
	}

	for _, source := range sources {
		image, err := a.resolveMedia(ctx, source)
		if err != nil {
			return nil, err
		}

		request.Images = append(request.Images, image)
	}

	return request, nil
}

func (a *Runner) resolveMedia(
	ctx context.Context,
	media *underlying.MediaContent,
) (*underlying.MediaContent, error) {
	id, ok := media.MediaID()
	if !ok {
		return media, nil
	}

	image, err := a.media.Load(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("source image %s: %w", id, err)
	}

	return image, nil
}

// NewProvider builds the provider of the options, ex: for direct image generation that bypasses the runner
// middlewares.
func NewProvider(options *underlying.ProviderOptions) underlying.Provider {
	if err := options.Validate(); err != nil {
		panic(err)
	}

	// TODO(Leo): create provider based on protocol.
	return openai.NewProvider(options)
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

// latestGeneratedImage returns the last image produced in the messages, by the image model (an assistant
// message) or by the image tool (a tool result).
func latestGeneratedImage(messages []*underlying.Message) []*underlying.MediaContent {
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
