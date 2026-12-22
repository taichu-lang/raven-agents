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

// ImageMediaMiddleware wraps one image generation or edit: it validates the image request, resolves the
// source images and the mask through the media library, and saves the generated images back into the media
// library as references. It runs closest to the provider, so the outer middlewares (ex: metering) see a
// success only when the images are saved.
type ImageMediaMiddleware struct {
	media    underlying.MediaStore
	resolver *MediaResolver
	logger   *slog.Logger
}

// NewImageMediaMiddleware builds the image media middleware backed by store.
func NewImageMediaMiddleware(store underlying.MediaStore) *ImageMediaMiddleware {
	return &ImageMediaMiddleware{
		media:    store,
		resolver: NewMediaResolver(store),
		logger:   slog.With("middleware", "image_media"),
	}
}

func (m *ImageMediaMiddleware) Run(
	next RunFunc,
	ctx context.Context,
	input *underlying.GenerateRequest,
) underlying.ResponseStream {
	return func(yield func(*underlying.ResponseChunk, error) bool) {
		if err := m.prepare(ctx, input); err != nil {
			yield(nil, err)
			return
		}

		prompt := input.ImagePrompt()
		usages := make([]*underlying.ResponseChunk, 0, 1)
		for chunk, err := range next(ctx, input) {
			if err != nil {
				yield(nil, err)
				return
			}

			if chunk == nil {
				continue
			}

			switch chunk.Type {
			case underlying.ResponseChunkTypeUsage:
				// Hold the usage until the images are saved, so a failed save is not billed.
				usages = append(usages, chunk)

			case underlying.ResponseChunkTypeFinal:
				saved, err := m.save(ctx, prompt, chunk)
				if err != nil {
					yield(nil, err)
					return
				}

				for _, usage := range usages {
					if !yield(usage, nil) {
						return
					}
				}
				usages = usages[:0]

				if !yield(saved, nil) {
					return
				}

			default:
				if !yield(chunk, nil) {
					return
				}
			}
		}
	}
}

// prepare validates the request and replaces the media library references of the source images and the mask
// with their bytes.
func (m *ImageMediaMiddleware) prepare(ctx context.Context, input *underlying.GenerateRequest) error {
	if err := input.ValidateImage(); err != nil {
		return err
	}

	sources, _ := input.Images()
	if len(sources) > MaxSourceImages {
		return fmt.Errorf("at most %d source images, got %d", MaxSourceImages, len(sources))
	}

	for _, message := range input.Messages {
		if message == nil || message.Role != underlying.RoleUser {
			continue
		}

		for i, content := range message.Contents {
			media, ok := content.(*underlying.MediaContent)
			if !ok || media == nil {
				continue
			}

			resolved, err := m.resolver.Resolve(ctx, media)
			if err != nil {
				if media.IsMask() {
					return fmt.Errorf("mask: %w", err)
				}

				return fmt.Errorf("source image: %w", err)
			}

			message.Contents[i] = resolved
		}
	}

	return nil
}

// save stores the generated images into the media library and replaces their bytes with references. A result
// returned by url is skipped until it can be downloaded.
func (m *ImageMediaMiddleware) save(
	ctx context.Context,
	prompt string,
	chunk *underlying.ResponseChunk,
) (*underlying.ResponseChunk, error) {
	if m.media == nil {
		return nil, errors.New("media store is not configured")
	}

	contents := make(underlying.MessageContents, 0, len(chunk.Contents))
	for _, content := range chunk.Contents {
		image, ok := content.(*underlying.MediaContent)
		if !ok || image == nil {
			continue
		}

		if len(image.Data) == 0 {
			m.logger.Warn("skip an image returned by url", "uri", image.URI)
			continue
		}

		reference, err := m.media.Save(ctx, image, &underlying.MediaMeta{
			Prompt:    prompt,
			MessageID: chunk.ID,
		})
		if err != nil {
			return nil, fmt.Errorf("save generated image: %w", err)
		}

		contents = append(contents, reference)
	}

	if len(contents) == 0 {
		return nil, errors.New("the image model returned no image")
	}

	saved := *chunk
	saved.Contents = contents
	return &saved, nil
}
