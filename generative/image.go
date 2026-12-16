package generative

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/taichu-lang/raven-agents/generative/underlying"
)

// MaxSourceImages bounds the source images of one image request.
const MaxSourceImages = 6

// ImageRunner calls an image model: unlike the text runner, it takes the image request itself rather than a
// conversation, as an image generation is a single call without tools.
type ImageRunner struct {
	logger     *slog.Logger
	underlying underlying.Provider
	media      underlying.MediaStore

	// entrypoint combines all the middlewares.
	entrypoint ImageRunFunc
}

// ImageOutput is the outcome of one image generation: the assistant message carrying the references of the
// saved images, and the usage when the provider reports it.
type ImageOutput struct {
	Message *underlying.Message
	Usage   *underlying.UsageContent
}

// NewImageRunner builds the runner of the image model; the generated images are saved into the media store. Only
// the middlewares that implement ImageMiddleware wrap the generations.
func NewImageRunner(
	options *underlying.ProviderOptions,
	store underlying.MediaStore,
	middlewares ...Middleware,
) *ImageRunner {
	a := &ImageRunner{
		logger:     slog.Default().With("runner", "image"),
		underlying: NewProvider(options),
		media:      store,
	}
	a.entrypoint = compileImageChain(a.generate, middlewares)

	return a
}

// Generate resolves the media library references of the request, calls the image model and saves the images
// it returns. The mask, if any, applies to the first image. The middlewares wrap all of it, so they see a
// success only when the images are saved.
func (a *ImageRunner) Generate(ctx context.Context, request *underlying.ImageRequest) (*ImageOutput, error) {
	return a.entrypoint(ctx, request)
}

func (a *ImageRunner) generate(ctx context.Context, request *underlying.ImageRequest) (*ImageOutput, error) {
	if len(request.Images) > MaxSourceImages {
		return nil, fmt.Errorf("at most %d source images, got %d", MaxSourceImages, len(request.Images))
	}

	if request.Mask != nil && len(request.Images) == 0 {
		return nil, errors.New("a mask needs a source image")
	}

	resolved := *request
	resolved.Images = make([]*underlying.MediaContent, 0, len(request.Images))
	for _, source := range request.Images {
		image, err := a.resolveMedia(ctx, source)
		if err != nil {
			return nil, fmt.Errorf("source image: %w", err)
		}

		resolved.Images = append(resolved.Images, image)
	}

	if request.Mask != nil {
		mask, err := a.resolveMedia(ctx, request.Mask)
		if err != nil {
			return nil, fmt.Errorf("mask: %w", err)
		}

		resolved.Mask = mask
	}

	result, err := a.underlying.GenImage(ctx, &resolved)
	if err != nil {
		return nil, err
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
			return nil, fmt.Errorf("save generated image: %w", err)
		}

		message.Contents = append(message.Contents, reference)
	}

	if len(message.Contents) == 0 {
		return nil, errors.New("the image model returned no image")
	}

	return &ImageOutput{Message: message, Usage: result.Usage}, nil
}

// resolveMedia loads a media library reference into bytes; inline media are returned as is.
func (a *ImageRunner) resolveMedia(
	ctx context.Context,
	media *underlying.MediaContent,
) (*underlying.MediaContent, error) {
	id, ok := media.MediaID()
	if !ok {
		return media, nil
	}

	image, err := a.media.Load(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", id, err)
	}

	if image == nil {
		return nil, fmt.Errorf("%s not found", id)
	}

	return image, nil
}
