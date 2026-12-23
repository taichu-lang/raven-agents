package openai

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"

	"github.com/taichu-lang/raven-agents/generative/underlying"
)

// prepareMaskedEdit applies the mask rules of the edits api: the mask applies to the first image, which must be
// of the same size and format as the mask (a png). A jpeg first image is re-encoded as png. The request is
// returned as is without a mask, or when the bytes are not at hand (a url the api reads itself); otherwise a
// copy is returned, so the caller's request is never modified.
//
// TODO(Leo): a webp first image is refused, although the media library accepts webp uploads. Re-encode it as
// png too, once the differences between the image providers are sorted out.
func prepareMaskedEdit(
	req *underlying.GenerateRequest,
) (*underlying.GenerateRequest, error) {
	sources, mask := req.Images()
	if mask == nil || len(sources) == 0 {
		return req, nil
	}

	primary := sources[0]
	if len(primary.Data) == 0 || len(mask.Data) == 0 {
		return req, nil
	}

	maskConfig, err := png.DecodeConfig(bytes.NewReader(mask.Data))
	if err != nil {
		return nil, fmt.Errorf("image request: decode mask: %w", err)
	}

	if !hasAlpha(maskConfig.ColorModel) {
		return nil, errors.New("image request: the mask must be a png with an alpha channel")
	}

	config, format, err := image.DecodeConfig(bytes.NewReader(primary.Data))
	if errors.Is(err, image.ErrFormat) {
		return nil, fmt.Errorf(
			"image request: a masked edit needs a png or jpeg image, got %s",
			primary.MediaType,
		)
	}

	if err != nil {
		return nil, fmt.Errorf("image request: decode the image to edit: %w", err)
	}

	if config.Width != maskConfig.Width || config.Height != maskConfig.Height {
		return nil, fmt.Errorf(
			"image request: the mask is %dx%d but the image to edit is %dx%d",
			maskConfig.Width, maskConfig.Height, config.Width, config.Height,
		)
	}

	if format == "png" {
		return req, nil
	}

	if format != "jpeg" {
		return nil, fmt.Errorf("image request: a masked edit needs a png or jpeg image, got %s", format)
	}

	decoded, err := jpeg.Decode(bytes.NewReader(primary.Data))
	if err != nil {
		return nil, fmt.Errorf("image request: decode the image to edit: %w", err)
	}

	var encoded bytes.Buffer
	if err := png.Encode(&encoded, decoded); err != nil {
		return nil, fmt.Errorf("image request: re-encode the image to edit as png: %w", err)
	}

	prepared := underlying.NewMediaContentFromData(underlying.MediaTypeImagePNG, encoded.Bytes())
	prepared.Alt = primary.Alt
	prepared.Name = primary.Name
	prepared.Metadata = primary.Metadata
	return replaceSource(req, primary, prepared), nil
}

// replaceSource returns a copy of the request with the first source image replaced by its prepared form.
func replaceSource(
	req *underlying.GenerateRequest,
	old, replacement *underlying.MediaContent,
) *underlying.GenerateRequest {
	prepared := *req
	prepared.Messages = make([]*underlying.Message, len(req.Messages))
	for i, message := range req.Messages {
		if message == nil {
			continue
		}

		copied := *message
		copied.Contents = append(underlying.MessageContents(nil), message.Contents...)
		for j, content := range copied.Contents {
			if media, ok := content.(*underlying.MediaContent); ok && media == old {
				copied.Contents[j] = replacement
			}
		}

		prepared.Messages[i] = &copied
	}

	return &prepared
}

// hasAlpha reports whether a png color model carries transparency: a true color with alpha, or a palette (whose
// transparency, if any, cannot be told from the config).
func hasAlpha(model color.Model) bool {
	if _, ok := model.(color.Palette); ok {
		return true
	}

	switch model {
	case color.NRGBAModel, color.NRGBA64Model, color.RGBAModel, color.RGBA64Model:
		return true
	default:
		return false
	}
}
