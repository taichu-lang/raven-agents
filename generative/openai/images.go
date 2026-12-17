package openai

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/openai/openai-go/v3"
	"github.com/taichu-lang/raven-agents/generative/underlying"
)

// imageBaseRequest carries the parameters shared by the generations and edits endpoints. Optional fields are
// omitted so the api defaults apply.
type imageBaseRequest struct {
	Model         string `json:"model"`
	Prompt        string `json:"prompt"`
	N             int    `json:"n,omitzero"`
	Size          string `json:"size,omitzero"`
	Quality       string `json:"quality,omitzero"`
	Complexity    string `json:"complexity,omitzero"`
	Background    string `json:"background,omitzero"`
	OutputFormat  string `json:"output_format,omitzero"`
	Moderation    string `json:"moderation,omitzero"`
	Stream        bool   `json:"stream"`
	PartialImages int    `json:"partial_images,omitzero"`
}

type imageGenerateRequest struct {
	imageBaseRequest
}

// imageEditRequest is the JSON body of the edits endpoint: source images travel as data URLs (the multipart
// alternative is not implemented).
type imageEditRequest struct {
	imageBaseRequest
	Images []imageEditSource `json:"images"`
	Mask   imageEditSource   `json:"mask,omitzero"`

	// The model 'gpt-image-2.6-flare' does not support the 'input_fidelity' parameter.
	// InputFidelity string            `json:"input_fidelity,omitzero"`
}

// imageEditSource is one entry of the edits images array: a data URL nested under the image_url key, the shape
// the edits endpoint expects for JSON bodies.
type imageEditSource struct {
	ImageURL string `json:"image_url"`
}

// GenerateImageStream generates or edits images via the images api. The stream emits partial previews (when
// req.PartialImages > 0) followed by a terminal chunk carrying the final result. The request context is the
// only deadline: the call routinely takes 30-90s before the first response byte.
func (p *Provider) GenImageStream(
	ctx context.Context,
	req *underlying.ImageRequest,
) (underlying.ImageStream, error) {
	resp, edit, err := p.sendImageRequest(ctx, req, true)
	if err != nil {
		return nil, err
	}

	if edit {
		return p.streamEdits(resp, req.Format), nil
	}

	return p.streamGenerations(resp, req.Format), nil
}

// GenerateImage generates or edits images via the images api with a blocking (non-streaming) request: the
// response is a single JSON document holding every image. req.PartialImages is ignored because previews only
// exist in streaming mode.
func (p *Provider) GenImage(
	ctx context.Context,
	req *underlying.ImageRequest,
) (*underlying.ImageResult, error) {
	resp, _, err := p.sendImageRequest(ctx, req, false)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	t1 := time.Now()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read response body, %w", err)
	}
	d1 := time.Since(t1)
	p.logger.Debug("GenImage::read body", "duration", d1.Milliseconds())

	var response openai.ImagesResponse
	t2 := time.Now()
	if err := json.Unmarshal(body, &response); err != nil {
		return nil, fmt.Errorf("decode image generation response: %w", err)
	}
	d2 := time.Since(t2)
	p.logger.Debug("GenImage::unmarshal", "duration", d2.Milliseconds())

	result := &underlying.ImageResult{Images: make([]*underlying.MediaContent, 0, len(response.Data))}
	for _, item := range response.Data {
		if item.B64JSON == "" {
			if item.URL != "" {
				result.Images = append(result.Images, &underlying.MediaContent{
					MediaType: mediaTypeFromFormat(string(response.OutputFormat)),
					URI:       item.URL,
				})
			}

			continue
		}

		image, err := decodeImage(item.B64JSON, string(response.OutputFormat), req.Format)
		if err != nil {
			return nil, err
		}

		result.Images = append(result.Images, image)
	}

	if len(result.Images) == 0 {
		return nil, errors.New("image generation response contains no image")
	}

	result.Usage = imageUsageFrom(response.Usage)
	return result, nil
}

// imageUsageFrom splits the usage into text and image, nil when none is reported. Only the details are read:
// tokens they leave out are in Total only.
func imageUsageFrom(usage openai.ImagesResponseUsage) *underlying.UsageContent {
	if usage.TotalTokens == 0 {
		return nil
	}

	slog.Debug("openai usage of image generation", "usage", usage)

	input, output := usage.InputTokensDetails, usage.OutputTokensDetails
	result := &underlying.UsageContent{
		Input:  input.TextTokens,
		Output: output.TextTokens,
		Image:  &underlying.ModalityUsage{Input: input.ImageTokens, Output: output.ImageTokens},
		Total:  usage.TotalTokens,
	}

	split := result.Input + result.Output + result.Image.Input + result.Image.Output
	if split != result.Total {
		slog.Warn("openai: the image usage is not fully split by modality", "split", split, "usage", usage)
	}

	return result
}

// streamImageUsageFrom converts the usage of a completed event from its raw JSON: the event types of the SDK
// lack the output details that the blocking response has.
func streamImageUsageFrom(raw string) (*underlying.UsageContent, error) {
	if raw == "" {
		return nil, nil
	}

	var usage openai.ImagesResponseUsage
	if err := json.Unmarshal([]byte(raw), &usage); err != nil {
		return nil, fmt.Errorf("decode image usage: %w", err)
	}

	return imageUsageFrom(usage), nil
}

// sendImageRequest validates the request, posts it to the generations or edits endpoint, and returns the
// response with a 200 status; the caller owns closing the body. The bool reports whether the edits endpoint
// was used.
func (p *Provider) sendImageRequest(
	ctx context.Context,
	req *underlying.ImageRequest,
	stream bool,
) (*http.Response, bool, error) {
	size, err := resolveImageRequest(req, p.options.Catalog.ID)
	if err != nil {
		return nil, false, err
	}

	req, err = prepareMaskedEdit(req)
	if err != nil {
		return nil, false, err
	}

	body, edit, err := p.buildImageRequestBody(req, size, stream)
	if err != nil {
		return nil, false, err
	}

	url := p.options.ImageGenURL
	if edit {
		url = p.options.ImageEditURL
	}

	request, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return nil, false, err
	}

	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+p.options.ApiKey)
	if stream {
		request.Header.Set("Accept", "text/event-stream")
	} else {
		request.Header.Set("Accept", "application/json")
	}

	p.logger.Debug(
		"request body of image generation",
		"model",
		p.options.Catalog.ID,
		"body",
		req,
	)

	resp, err := p.client.Do(request)
	if err != nil {
		p.logger.Error("failed to send image generation request", "err", err)
		return nil, false, err
	}

	if resp.StatusCode != http.StatusOK {
		defer resp.Body.Close()
		text, _ := io.ReadAll(resp.Body)
		p.logger.Error(
			"response of image generation request is not ok",
			"status",
			resp.StatusCode,
			"err",
			string(text),
		)
		return nil, false, errors.New(string(text))
	}

	return resp, edit, nil
}

// buildImageRequestBody assembles the wire body and reports whether the edits
// endpoint is required.
func (p *Provider) buildImageRequestBody(
	req *underlying.ImageRequest,
	size string,
	stream bool,
) ([]byte, bool, error) {
	partialImages := 0
	if stream {
		partialImages = req.PartialImages
	}

	base := imageBaseRequest{
		Model:         p.modelID(),
		Prompt:        req.Prompt,
		N:             req.Count,
		Size:          size,
		Quality:       string(req.Quality),
		Complexity:    imageComplexity(p.options.Catalog.ID, req.Quality),
		Background:    string(req.Background),
		OutputFormat:  string(req.Format),
		Moderation:    req.Moderation,
		Stream:        stream,
		PartialImages: partialImages,
	}

	edit := len(req.Images) > 0
	var body []byte
	var err error
	if edit {
		editReq := imageEditRequest{
			imageBaseRequest: base,
			Images:           make([]imageEditSource, 0, len(req.Images)),
		}

		for _, src := range req.Images {
			imageURI := src.ImageURI()
			editReq.Images = append(editReq.Images, imageEditSource{ImageURL: imageURI})
		}

		if req.Mask != nil {
			maskURL := req.Mask.ImageURI()
			editReq.Mask = imageEditSource{ImageURL: maskURL}
		}

		body, err = json.Marshal(editReq)
	} else {
		body, err = json.Marshal(imageGenerateRequest{imageBaseRequest: base})
	}

	if err != nil {
		return nil, false, err
	}

	return body, edit, nil
}

// streamGenerations converts the generations SSE events into image chunks. The terminal chunk carries the
// aggregated result; usage comes from the last completed event.
func (p *Provider) streamGenerations(
	resp *http.Response,
	fallback underlying.ImageFormat,
) underlying.ImageStream {
	return func(yield func(*underlying.ImageChunk, error) bool) {
		defer resp.Body.Close()

		result := &underlying.ImageResult{Images: make([]*underlying.MediaContent, 0)}
		for frame, err := range sseFrames(resp.Body) {
			if err != nil {
				yield(nil, err)
				return
			}

			var event openai.ImageGenStreamEventUnion
			if err := json.Unmarshal(frame.Data, &event); err != nil {
				yield(nil, fmt.Errorf("decode image generation event: %w", err))
				return
			}

			switch variant := event.AsAny().(type) {
			case openai.ImageGenPartialImageEvent:
				chunk, err := partialImageChunk(variant.B64JSON, variant.PartialImageIndex, string(variant.OutputFormat), fallback)
				if err != nil {
					yield(nil, err)
					return
				}

				if !yield(chunk, nil) {
					return
				}

			case openai.ImageGenCompletedEvent:
				image, err := decodeImage(variant.B64JSON, string(variant.OutputFormat), fallback)
				if err != nil {
					yield(nil, err)
					return
				}

				result.Images = append(result.Images, image)
				result.Usage, err = streamImageUsageFrom(variant.Usage.RawJSON())
				if err != nil {
					yield(nil, err)
					return
				}
			}
		}

		if len(result.Images) == 0 {
			yield(nil, errors.New("image generation stream completed without any image"))
			return
		}

		yield(&underlying.ImageChunk{Result: result}, nil)
	}
}

// streamEdits mirrors streamGenerations for the edits event union.
func (p *Provider) streamEdits(
	resp *http.Response,
	fallback underlying.ImageFormat,
) underlying.ImageStream {
	return func(yield func(*underlying.ImageChunk, error) bool) {
		defer resp.Body.Close()

		result := &underlying.ImageResult{Images: make([]*underlying.MediaContent, 0)}
		for frame, err := range sseFrames(resp.Body) {
			if err != nil {
				yield(nil, err)
				return
			}

			var event openai.ImageEditStreamEventUnion
			if err := json.Unmarshal(frame.Data, &event); err != nil {
				yield(nil, fmt.Errorf("decode image edit event: %w", err))
				return
			}

			switch variant := event.AsAny().(type) {
			case openai.ImageEditPartialImageEvent:
				chunk, err := partialImageChunk(variant.B64JSON, variant.PartialImageIndex, string(variant.OutputFormat), fallback)
				if err != nil {
					yield(nil, err)
					return
				}

				if !yield(chunk, nil) {
					return
				}

			case openai.ImageEditCompletedEvent:
				image, err := decodeImage(variant.B64JSON, string(variant.OutputFormat), fallback)
				if err != nil {
					yield(nil, err)
					return
				}

				result.Images = append(result.Images, image)
				result.Usage, err = streamImageUsageFrom(variant.Usage.RawJSON())
				if err != nil {
					yield(nil, err)
					return
				}
			}
		}

		if len(result.Images) == 0 {
			yield(nil, errors.New("image edit stream completed without any image"))
			return
		}

		yield(&underlying.ImageChunk{Result: result}, nil)
	}
}

func partialImageChunk(
	b64 string,
	index int64,
	format string,
	fallback underlying.ImageFormat,
) (*underlying.ImageChunk, error) {
	image, err := decodeImage(b64, format, fallback)
	if err != nil {
		return nil, err
	}

	return &underlying.ImageChunk{Index: int(index), PartialImage: image}, nil
}

func decodeImage(b64 string, format string, fallback underlying.ImageFormat) (*underlying.MediaContent, error) {
	data, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		return nil, fmt.Errorf("decode generated image: %w", err)
	}

	if format == "" {
		format = string(fallback)
	}

	return &underlying.MediaContent{MediaType: mediaTypeFromFormat(format), Data: data}, nil
}

func mediaTypeFromFormat(format string) underlying.MediaType {
	switch format {
	case string(underlying.ImageFormatJPEG):
		return underlying.MediaTypeImageJPG
	case string(underlying.ImageFormatWebP):
		return underlying.MediaTypeImageWebP
	default:
		return underlying.MediaTypeImagePNG
	}
}

var imageSizePattern = regexp.MustCompile(`^\d+x\d+$`)

// standardImageSizes are the sizes by aspect ratio that every gpt-image model supports.
var standardImageSizes = map[string]string{
	"1:1": underlying.ImageSizeSquare,
	"3:2": underlying.ImageSizeLandscape,
	"2:3": underlying.ImageSizePortrait,
}

// smallImageSizes are the 1K sizes by aspect ratio. The edges of a custom size must be multiples of 16, and it
// must have at least 655,360 pixels.
var smallImageSizes = map[string]string{
	"1:1":  underlying.ImageSizeSquare,
	"3:2":  underlying.ImageSizeLandscape,
	"2:3":  underlying.ImageSizePortrait,
	"4:3":  "1152x864",
	"3:4":  "864x1152",
	"16:9": "1280x720",
	"9:16": "720x1280",
}

// largeImageSizes are the 2K sizes by aspect ratio. More pixels than 2560x1440 are experimental on some models.
var largeImageSizes = map[string]string{
	"1:1":  "1920x1920",
	"3:2":  "2304x1536",
	"2:3":  "1536x2304",
	"4:3":  "2048x1536",
	"3:4":  "1536x2048",
	"16:9": "2560x1440",
	"9:16": "1440x2560",
}

// imageSizesFor returns the sizes of a quality tier by aspect ratio. The models before gpt-image-2 only support
// the standard sizes.
func imageSizesFor(model string, quality underlying.ImageQuality) map[string]string {
	if !strings.HasPrefix(model, "gpt-image-2") {
		return standardImageSizes
	}

	if quality == underlying.ImageQualityMedium || quality == underlying.ImageQualityHigh {
		return largeImageSizes
	}

	return smallImageSizes
}

// imageComplexity returns how much the model plans before rendering, empty for the models without the
// parameter. It defaults to high whatever the quality, so the faster tiers must lower it.
func imageComplexity(model string, quality underlying.ImageQuality) string {
	if quality == underlying.ImageQualityAuto || !strings.HasPrefix(model, "gpt-image-2.6") {
		return ""
	}

	return string(quality)
}

// resolveImageRequest applies the OpenAI-specific rules on top of the generic invariants and returns the size
// to send. Aspect ratios are mapped onto the sizes of the quality tier because the images api reasons in
// pixels. With neither a size nor an aspect ratio, the model picks the size.
func resolveImageRequest(req *underlying.ImageRequest, model string) (string, error) {
	if err := req.Validate(); err != nil {
		return "", err
	}

	if req.Count < 0 || req.Count > 10 {
		return "", fmt.Errorf("image request: count must be between 0 and 10, got %d", req.Count)
	}

	size := req.Size
	switch {
	case size == "" && req.AspectRatio == "":
	case size != "":
		if size != underlying.ImageSizeAuto && !imageSizePattern.MatchString(size) {
			return "", fmt.Errorf("image request: size must be \"auto\" or \"WxH\", got %q", size)
		}
	default:
		var ok bool
		size, ok = imageSizesFor(model, req.Quality)[req.AspectRatio]
		if !ok {
			return "", fmt.Errorf(
				"image request: unsupported aspect ratio %q; set size explicitly",
				req.AspectRatio,
			)
		}
	}

	if len(req.Images) > 16 {
		return "", fmt.Errorf("image request: at most 16 source images, got %d", len(req.Images))
	}

	if req.Mask != nil && req.Mask.MediaType != underlying.MediaTypeImagePNG {
		return "", fmt.Errorf("image request: mask must be a png image, got %q", req.Mask.MediaType)
	}

	return size, nil
}
