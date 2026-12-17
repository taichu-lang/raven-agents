package underlying

import (
	"errors"
	"fmt"
	"log/slog"
	"strings"
)

// ImageFormat is the file format of generated images. The empty value means "provider default" and is omitted
// from the wire request.
type ImageFormat string

const (
	ImageFormatPNG  ImageFormat = "png"
	ImageFormatJPEG ImageFormat = "jpeg"
	ImageFormatWebP ImageFormat = "webp"
)

// MediaType maps the format to its media type, defaulting to png. It is used to type results decoded from a
// generation response.
func (f ImageFormat) MediaType() MediaType {
	switch f {
	case ImageFormatJPEG:
		return MediaTypeImageJPG
	case ImageFormatWebP:
		return MediaTypeImageWebP
	default:
		return MediaTypeImagePNG
	}
}

// ImageQuality is the provider-neutral tier that trades the quality of an image for the time (and the tokens)
// it takes. A tier stands for both a resolution and an effort; each adapter maps it onto the parameters of its
// models, and leaves out the ones a model lacks. The empty value and "auto" mean "provider default".
type ImageQuality string

const (
	ImageQualityAuto ImageQuality = "auto"

	// ImageQualityLow is the fastest tier, for drafts: about 1K (ex: 1024x1024) with the least effort.
	ImageQualityLow ImageQuality = "low"

	// ImageQualityMedium balances quality and time: about 2K with a moderate effort.
	ImageQualityMedium ImageQuality = "medium"

	// ImageQualityHigh is the slowest tier, for final images: about 2K with a high effort. It stops short of
	// 4K, which takes minutes and is too heavy to send back to the models; ask for it with ImageRequest.Size.
	ImageQualityHigh ImageQuality = "high"
)

// Valid reports whether the quality is empty or one of the known tiers.
func (q ImageQuality) Valid() bool {
	switch q {
	case "", ImageQualityAuto, ImageQualityLow, ImageQualityMedium, ImageQualityHigh:
		return true
	default:
		return false
	}
}

// ImageBackground controls the background of generated images. The empty value means "provider default" and is
// omitted from the wire request.
type ImageBackground string

const (
	ImageBackgroundAuto        ImageBackground = "auto"
	ImageBackgroundTransparent ImageBackground = "transparent"
	ImageBackgroundOpaque      ImageBackground = "opaque"
)

// Well-known image sizes. Size stays free-form because providers accept arbitrary dimensions (ex: gpt-image-2
// accepts any WxH) or provider-specific tokens (ex: Seedream "2K"), so an enum cannot cover the space.
const (
	ImageSizeAuto      = "auto"
	ImageSizeSquare    = "1024x1024"
	ImageSizeLandscape = "1536x1024"
	ImageSizePortrait  = "1024x1536"
)

// ImageRequest is the provider-neutral image generation request. An empty Images slice is a text-to-image
// generation; a non-empty slice is an edit of those images, so a single call covers both flows. Fields a
// provider does not support are rejected by its adapter with an error naming the field.
//
// TODO(Leo): for now, ImageRequest is only compatible with OpenAI, add provider-scoped options.
type ImageRequest struct {
	Prompt string

	// Images holds the source images of an edit request; empty means generate.
	Images []*MediaContent

	// Mask marks the area of the source image an edit may change (alpha 0 = editable). Only meaningful together
	// with Images.
	Mask *MediaContent

	// Size is a "WxH" dimension string, "auto", or a provider-specific token (ex: Seedream "2K"). Mutually
	// exclusive with AspectRatio. It overrides the resolution of Quality; prefer Quality, as the sizes are not
	// portable across providers.
	Size string

	// AspectRatio is a ratio string such as "1:1" or "3:2" for providers that reason in ratios rather than
	// pixels (ex: Stability, Gemini image).
	AspectRatio string

	// Count is the number of images to generate; 0 lets the provider default (1).
	Count int

	Format ImageFormat

	// Quality picks the resolution, unless Size is set, and the effort of the generation.
	Quality    ImageQuality
	Background ImageBackground

	// Moderation is the cross-provider content-policy level (ex: OpenAI "auto"/"low").
	Moderation string

	// PartialImages requests up to this many progressively-refined previews per image on streaming providers
	// (ex: OpenAI partial_images, 0-3). Providers without partial support simply never emit partial chunks.
	PartialImages int
}

// LogValue logs the request with the bytes of the source images and the mask replaced by tags.
func (r *ImageRequest) LogValue() slog.Value {
	return LogValue(r)
}

// Validate checks the request invariants that hold for every provider; adapters
// apply their own provider-specific rules on top.
func (r *ImageRequest) Validate() error {
	if strings.TrimSpace(r.Prompt) == "" {
		return errors.New("image request: prompt is required")
	}

	if !r.Quality.Valid() {
		return fmt.Errorf("image request: quality must be auto, low, medium or high, got %q", r.Quality)
	}

	if r.Background == ImageBackgroundTransparent &&
		r.Format != "" && r.Format != ImageFormatPNG && r.Format != ImageFormatWebP {
		return fmt.Errorf(
			"image request: transparent background requires png or webp format, got %q",
			r.Format,
		)
	}

	if r.Size != "" && r.AspectRatio != "" {
		return errors.New("image request: size and aspect ratio are mutually exclusive")
	}

	for i, image := range r.Images {
		if image == nil {
			return fmt.Errorf("image request: images[%d]: source is nil", i)
		}

		if err := image.Validate(); err != nil {
			return fmt.Errorf("image request: images[%d]: %w", i, err)
		}
	}

	if r.Mask != nil {
		if len(r.Images) == 0 {
			return errors.New("image request: mask requires at least one source image")
		}

		if err := r.Mask.Validate(); err != nil {
			return fmt.Errorf("image request: mask: %w", err)
		}
	}

	return nil
}

// ImageResult is what a successful generation or edit produced.
type ImageResult struct {
	// Images holds the generated images: Data sources for byte-oriented providers (ex: OpenAI b64_json), URI
	// sources for url-oriented ones. Never nil.
	Images []*MediaContent

	// Usage reports token consumption when the provider surfaces it.
	Usage *UsageContent
}

// LogValue logs the result with the bytes of the images replaced by tags.
func (r *ImageResult) LogValue() slog.Value {
	return LogValue(r)
}

// Contents renders the result as message content blocks, one media block per image, so it can be appended
// to conversation history and sent back to chat models as vision input. Feed the blocks back inside a user
// message: providers (ex: OpenAI) reject images in assistant messages. Callers add their own context text to
// the wrapping message.
func (r *ImageResult) Contents() MessageContents {
	contents := make(MessageContents, 0, len(r.Images))
	for _, image := range r.Images {
		if image.URI != "" {
			contents = append(contents, NewMediaContentFromURI(image.MediaType, image.URI))
			continue
		}

		contents = append(contents, NewMediaContentFromData(image.MediaType, image.Data))
	}

	return contents
}

// ImageChunk is one item of an image generation stream.
type ImageChunk struct {
	// Index is the 0-based index of the image this chunk belongs to.
	Index int

	// PartialImage is a progressively-refined preview available while the image is still being generated. It is
	// nil on the terminal chunk.
	PartialImage *MediaContent

	// Result carries the final images and usage. It is set only on the terminal chunk of the stream.
	Result *ImageResult
}

// LogValue logs the chunk with the bytes of the images replaced by tags.
func (c *ImageChunk) LogValue() slog.Value {
	return LogValue(c)
}
