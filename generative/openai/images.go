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

// GenerateImage generates or edits images via the images api with a blocking request: the response is a
// single JSON document holding every image.
func (p *Provider) generateImage(
	ctx context.Context,
	req *underlying.GenerateRequest,
) underlying.ResponseStream {
	return func(yield func(*underlying.ResponseChunk, error) bool) {
		resp, _, err := p.sendImageRequest(ctx, req)
		if err != nil {
			yield(nil, err)
			return
		}
		defer resp.Body.Close()

		t1 := time.Now()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			yield(nil, fmt.Errorf("failed to read response body, %w", err))
			return
		}
		d1 := time.Since(t1)
		p.logger.Debug("generateImage::read body", "duration", d1.Milliseconds())

		var response openai.ImagesResponse
		t2 := time.Now()
		if err := json.Unmarshal(body, &response); err != nil {
			yield(nil, fmt.Errorf("decode image generation response: %w", err))
			return
		}
		d2 := time.Since(t2)
		p.logger.Debug("generateImage::unmarshal", "duration", d2.Milliseconds())

		fallback := underlying.ImageFormat("")
		if format := req.GetImageResponseFormat(); format != nil {
			fallback = format.Format
		}

		contents := make(underlying.MessageContents, 0, len(response.Data))
		for _, item := range response.Data {
			if item.B64JSON == "" {
				if item.URL != "" {
					contents = append(contents, &underlying.MediaContent{
						MediaType: mediaTypeFromFormat(string(response.OutputFormat)),
						URI:       item.URL,
					})
				}

				continue
			}

			image, err := decodeImage(item.B64JSON, string(response.OutputFormat), fallback)
			if err != nil {
				yield(nil, err)
				return
			}

			contents = append(contents, image)
		}

		if len(contents) == 0 {
			yield(nil, errors.New("image generation response contains no image"))
			return
		}

		if usage := imageUsageFrom(response.Usage); usage != nil {
			if !yield(&underlying.ResponseChunk{
				Type:     underlying.ResponseChunkTypeUsage,
				Role:     underlying.RoleAssistant,
				Contents: underlying.MessageContents{usage},
			}, nil) {
				return
			}
		}

		message := underlying.NewMessage(underlying.RoleAssistant, contents)
		yield(&underlying.ResponseChunk{
			Message:      *message,
			Type:         underlying.ResponseChunkTypeFinal,
			FinishReason: underlying.FinishReasonDone,
		}, nil)
	}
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

// sendImageRequest validates the request, posts it to the generations or edits endpoint, and returns the
// response with a 200 status; the caller owns closing the body. The bool reports whether the edits endpoint
// was used.
func (p *Provider) sendImageRequest(
	ctx context.Context,
	req *underlying.GenerateRequest,
) (*http.Response, bool, error) {
	size, err := resolveImageRequest(req, p.options.Catalog.ID)
	if err != nil {
		return nil, false, err
	}

	req, err = prepareMaskedEdit(req)
	if err != nil {
		return nil, false, err
	}

	body, edit, err := p.buildImageRequestBody(req, size)
	if err != nil {
		return nil, false, err
	}

	url := p.endpoint(p.options.ImageGenPath, defaultImageGenPath)
	if edit {
		url = p.endpoint(p.options.ImageEditPath, defaultImageEditPath)
	}

	request, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return nil, false, err
	}

	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+p.options.ApiKey)
	request.Header.Set("Accept", "application/json")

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

// buildImageRequestBody assembles the wire body and reports whether the edits endpoint is required.
func (p *Provider) buildImageRequestBody(
	req *underlying.GenerateRequest,
	size string,
) ([]byte, bool, error) {
	format := req.GetImageResponseFormat()
	var quality underlying.ImageQuality
	var outputFormat underlying.ImageFormat
	if format != nil {
		quality = format.Quality
		outputFormat = format.Format
	}

	base := imageBaseRequest{
		Model:        p.modelID(),
		Prompt:       req.ImagePrompt(),
		Size:         size,
		Quality:      string(quality),
		Complexity:   imageComplexity(p.options.Catalog.ID, quality),
		OutputFormat: string(outputFormat),
	}

	sources, mask := req.Images()
	edit := len(sources) > 0
	var body []byte
	var err error
	if edit {
		editReq := imageEditRequest{
			imageBaseRequest: base,
			Images:           make([]imageEditSource, 0, len(sources)),
		}

		for _, src := range sources {
			imageURI := src.ImageURI()
			editReq.Images = append(editReq.Images, imageEditSource{ImageURL: imageURI})
		}

		if mask != nil {
			maskURL := mask.ImageURI()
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
func resolveImageRequest(req *underlying.GenerateRequest, model string) (string, error) {
	if err := req.ValidateImage(); err != nil {
		return "", err
	}

	var size, ratio string
	var quality underlying.ImageQuality
	if format := req.GetImageResponseFormat(); format != nil {
		size, ratio, quality = format.Size, format.AspectRatio, format.Quality
	}

	switch {
	case size == "" && ratio == "":
	case size != "":
		if size != underlying.ImageSizeAuto && !imageSizePattern.MatchString(size) {
			return "", fmt.Errorf("image request: size must be \"auto\" or \"WxH\", got %q", size)
		}
	default:
		var ok bool
		size, ok = imageSizesFor(model, quality)[ratio]
		if !ok {
			return "", fmt.Errorf(
				"image request: unsupported aspect ratio %q; set size explicitly",
				ratio,
			)
		}
	}

	sources, mask := req.Images()
	if len(sources) > 16 {
		return "", fmt.Errorf("image request: at most 16 source images, got %d", len(sources))
	}

	if mask != nil && mask.MediaType != underlying.MediaTypeImagePNG {
		return "", fmt.Errorf("image request: mask must be a png image, got %q", mask.MediaType)
	}

	return size, nil
}
