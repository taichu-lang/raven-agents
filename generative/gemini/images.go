package gemini

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"

	"github.com/taichu-lang/raven-agents/generative/underlying"
	"google.golang.org/genai/interactions/models/interactions"
	"google.golang.org/genai/interactions/models/operations"
)

// maxSourceImages is the most reference images the image models take.
const maxSourceImages = 14

// GenImageStream generates or edits images. The api has no progressive previews, so the stream only emits the
// terminal chunk; req.PartialImages is ignored.
func (p *Provider) GenImageStream(
	ctx context.Context,
	req *underlying.ImageRequest,
) (underlying.ImageStream, error) {
	params, err := p.newImageInteraction(req)
	if err != nil {
		return nil, err
	}

	return func(yield func(*underlying.ImageChunk, error) bool) {
		result, err := p.createImage(ctx, params)
		if err != nil {
			yield(nil, err)
			return
		}

		yield(&underlying.ImageChunk{Result: result}, nil)
	}, nil
}

// GenImage generates or edits images with a blocking request. The request context is the only deadline: a large
// image may take several minutes.
func (p *Provider) GenImage(
	ctx context.Context,
	req *underlying.ImageRequest,
) (*underlying.ImageResult, error) {
	params, err := p.newImageInteraction(req)
	if err != nil {
		return nil, err
	}

	return p.createImage(ctx, params)
}

func (p *Provider) createImage(
	ctx context.Context,
	params *interactions.CreateModelInteraction,
) (*underlying.ImageResult, error) {
	if p.imageErr != nil {
		p.logger.Error("invalid provider options", "err", p.imageErr)
		return nil, p.imageErr
	}

	p.logger.Debug("request of image generation", "model", params.Model)

	response, err := p.imageClient.Create(ctx, operations.CreateInteractionRequest{
		Body: operations.NewCreateInteractionRequestBody(*params),
	})
	if err != nil {
		p.logger.Error("failed to create image interaction", "err", err)
		return nil, err
	}

	if response.Interaction == nil {
		return nil, errors.New("gemini: empty response")
	}

	result, err := imageResultFrom(response.Interaction)
	if err != nil {
		p.logger.Error("image generation failed", "err", err)
		return nil, err
	}

	return result, nil
}

// newImageInteraction converts the request. The instructions of the provider are left out: they are written for
// a conversation, not for an image.
func (p *Provider) newImageInteraction(
	req *underlying.ImageRequest,
) (*interactions.CreateModelInteraction, error) {
	format, err := imageFormatFrom(req)
	if err != nil {
		return nil, err
	}

	parts, err := imageInputFrom(req)
	if err != nil {
		return nil, err
	}

	params := &interactions.CreateModelInteraction{
		Model: interactions.Model(p.modelID()),
		Input: new(interactions.NewInteractionsInput([]interactions.Step{
			interactions.NewStep(interactions.UserInputStep{Content: parts}),
		})),
		// Without an image format the model may answer with text only.
		ResponseFormat: new(interactions.NewCreateModelInteractionResponseFormat(
			interactions.NewResponseFormat(*format),
		)),
		Stream: new(false),
		Store:  new(false),
	}

	if level := p.imageThinkingLevel(req.Quality); level != "" {
		params.GenerationConfig = &interactions.GenerationConfig{ThinkingLevel: &level}
	}

	return params, nil
}

// imageThinkingLevel returns the effort of a quality tier, empty to keep the default of the model: it is the
// moderate effort of the medium tier, and the only choice when the catalog does not list the level.
func (p *Provider) imageThinkingLevel(quality underlying.ImageQuality) interactions.ThinkingLevel {
	var level interactions.ThinkingLevel
	switch quality {
	case underlying.ImageQualityLow:
		level = interactions.ThinkingLevelMinimal
	case underlying.ImageQualityHigh:
		level = interactions.ThinkingLevelHigh
	default:
		return ""
	}

	for _, option := range p.options.Catalog.ReasoningOptions {
		if option.Type == "effort" && slices.Contains(option.Values, string(level)) {
			return level
		}
	}

	return ""
}

// imageSizeFrom returns the size to ask for, empty to let the model decide. An explicit size overrides the
// resolution of the quality tier.
func imageSizeFrom(req *underlying.ImageRequest) interactions.ImageResponseFormatImageSize {
	if req.Size == underlying.ImageSizeAuto {
		return ""
	}

	if req.Size != "" {
		return interactions.ImageResponseFormatImageSize(req.Size)
	}

	switch req.Quality {
	case underlying.ImageQualityLow:
		return interactions.ImageResponseFormatImageSizeOneK
	case underlying.ImageQualityMedium, underlying.ImageQualityHigh:
		return interactions.ImageResponseFormatImageSizeTwoK
	default:
		return ""
	}
}

// imageFormatFrom validates the request and converts its output options; the ones the api lacks are refused.
// Which sizes and ratios are available depends on the model, so that is left to the api.
func imageFormatFrom(req *underlying.ImageRequest) (*interactions.ImageResponseFormat, error) {
	if err := req.Validate(); err != nil {
		return nil, err
	}

	// The api has no such parameter: the model only follows a number of images asked for in the prompt.
	if req.Count < 0 || req.Count > 1 {
		return nil, fmt.Errorf("image request: gemini generates one image per request, got count %d", req.Count)
	}

	if req.Moderation != "" && req.Moderation != "auto" {
		return nil, fmt.Errorf("image request: gemini does not support moderation %q", req.Moderation)
	}

	format := &interactions.ImageResponseFormat{}
	if size := imageSizeFrom(req); size != "" {
		if !size.IsExact() {
			return nil, fmt.Errorf(
				"image request: size must be \"auto\" or one of %v, got %q",
				interactions.ImageResponseFormatImageSizeValues(), req.Size,
			)
		}

		format.ImageSize = &size
	}

	if req.AspectRatio != "" {
		ratio := interactions.ImageResponseFormatAspectRatio(req.AspectRatio)
		if !ratio.IsExact() {
			return nil, fmt.Errorf(
				"image request: aspect ratio must be one of %v, got %q",
				interactions.ImageResponseFormatAspectRatioValues(), req.AspectRatio,
			)
		}

		format.AspectRatio = &ratio
	}

	switch req.Format {
	case "":
	case underlying.ImageFormatPNG, underlying.ImageFormatJPEG:
		format.MimeType = new(interactions.ImageResponseFormatMimeType(req.Format.MediaType()))
	default:
		return nil, fmt.Errorf("image request: gemini generates png or jpeg images, got format %q", req.Format)
	}

	if req.Background != "" {
		background := interactions.ImageBackground(req.Background)
		if !background.IsExact() {
			return nil, fmt.Errorf("image request: gemini does not support background %q", req.Background)
		}

		format.Background = &background
	}

	return format, nil
}

// imageInputFrom renders the source images followed by the prompt. The mask comes right after the first image,
// which is the one it applies to.
func imageInputFrom(req *underlying.ImageRequest) ([]interactions.Content, error) {
	if len(req.Images) > maxSourceImages {
		return nil, fmt.Errorf(
			"image request: at most %d source images, got %d", maxSourceImages, len(req.Images))
	}

	parts := make([]interactions.Content, 0, len(req.Images)+2)
	for i, source := range req.Images {
		// A media library reference has no bytes until the image runner resolves it.
		part, ok := imagePart(source)
		if !ok {
			return nil, fmt.Errorf("image request: images[%d]: neither bytes nor an http(s) url", i)
		}

		if i > 0 || req.Mask == nil {
			parts = append(parts, part)
			continue
		}

		mask, err := maskFrom(req.Mask, source)
		if err != nil {
			return nil, err
		}

		part.ImageContent.Annotations = referenceAs(interactions.ImageReferenceTypeBaseImage)
		parts = append(parts, part, interactions.NewContent(interactions.ImageContent{
			Data:        new(base64.StdEncoding.EncodeToString(mask)),
			MimeType:    new(interactions.ImageContentMimeTypeImagePng),
			Annotations: referenceAs(interactions.ImageReferenceTypeMask),
		}))
	}

	return append(parts, textPart(req.Prompt)), nil
}

// referenceAs tells the model what an image of a masked edit is for.
func referenceAs(reference interactions.ImageReferenceType) []interactions.ImageAnnotation {
	return []interactions.ImageAnnotation{
		interactions.NewImageAnnotation(interactions.ImageMetadata{ReferenceType: &reference}),
	}
}

// imageResultFrom collects the images of the model output. The images of the thoughts are drafts.
func imageResultFrom(interaction *interactions.Interaction) (*underlying.ImageResult, error) {
	output := newAccumulator()
	output.onInteraction(interaction)
	if err := output.failure(); err != nil {
		return nil, err
	}

	result := &underlying.ImageResult{Images: make([]*underlying.MediaContent, 0)}
	for _, received := range interaction.Steps {
		if received.ModelOutputStep == nil {
			continue
		}

		for _, content := range received.ModelOutputStep.Content {
			if content.ImageContent == nil {
				continue
			}

			image, err := mediaFrom(content.ImageContent)
			if err != nil {
				return nil, err
			}

			if image != nil {
				result.Images = append(result.Images, image)
			}
		}
	}

	if len(result.Images) == 0 {
		// The model explains in text why it made no image, ex: a refusal.
		if text := output.finalChunk().Contents.CollectText(); text != "" {
			return nil, fmt.Errorf("gemini: no image generated (%s): %s", output.status, text)
		}

		return nil, fmt.Errorf("gemini: no image generated (%s)", output.status)
	}

	result.Usage = imageUsageFrom(interaction.Usage)
	return result, nil
}

// imageUsageFrom splits the usage into text and image, nil when none is reported. The thoughts count as text
// output. Only the breakdown by modality is read: tokens it leaves out, or of another modality, are in Total
// only.
func imageUsageFrom(usage *interactions.Usage) *underlying.UsageContent {
	if usage == nil || count(usage.TotalTokens) == 0 {
		return nil
	}

	// total_input_tokens = image_input + text_input
	result := &underlying.UsageContent{
		Image: &underlying.ModalityUsage{},
	}

	for _, input := range usage.InputTokensByModality {
		if input.Modality == nil {
			continue
		}

		switch *input.Modality {
		case interactions.ResponseModalityText:
			result.Input = count(input.Tokens)

		case interactions.ResponseModalityImage:
			result.Image.Input = count(input.Tokens)
		}
	}

	for _, output := range usage.OutputTokensByModality {
		if output.Modality == nil {
			continue
		}

		switch *output.Modality {
		case interactions.ResponseModalityText:
			result.Output = count(output.Tokens)

		case interactions.ResponseModalityImage:
			result.Image.Output = count(output.Tokens)
		}
	}

	for _, cached := range usage.CachedTokensByModality {
		if cached.Modality == nil {
			continue
		}

		switch *cached.Modality {
		case interactions.ResponseModalityText:
			result.CacheRead = count(cached.Tokens)

		case interactions.ResponseModalityImage:
			result.Image.CacheRead = count(cached.Tokens)
		}
	}

	// The api counts the cached tokens in the input, while they are priced apart.
	result.Input = max(result.Input-result.CacheRead, 0)
	result.Image.Input = max(result.Image.Input-result.Image.CacheRead, 0)

	// The api counts the thoughts apart from the output, while they are billed as output.
	result.Reasoning = count(usage.TotalThoughtTokens)
	result.Output += result.Reasoning
	result.Total = count(usage.TotalTokens)

	cached := result.CacheRead + result.Image.CacheRead
	split := result.Input + result.Output + result.Image.Input + result.Image.Output + cached
	if split != result.Total || cached != count(usage.TotalCachedTokens) {
		slog.Warn("gemini: the image usage is not fully split by modality", "split", split, "usage", usage)
	}

	return result
}

// mediaFrom converts a generated image, nil when it is empty.
func mediaFrom(content *interactions.ImageContent) (*underlying.MediaContent, error) {
	image := &underlying.MediaContent{}
	if content.MimeType != nil {
		image.MediaType = underlying.MediaType(*content.MimeType)
	}

	switch {
	case content.Data != nil && *content.Data != "":
		data, err := base64.StdEncoding.DecodeString(*content.Data)
		if err != nil {
			return nil, fmt.Errorf("gemini: decode generated image: %w", err)
		}

		image.Data = data
		if image.MediaType == "" {
			image.MediaType = underlying.MediaType(http.DetectContentType(data))
		}

	case content.URI != nil && *content.URI != "":
		image.URI = *content.URI
		if image.MediaType == "" {
			image.MediaType = underlying.MediaTypeImageJPG
		}

	default:
		return nil, nil
	}

	return image, nil
}
