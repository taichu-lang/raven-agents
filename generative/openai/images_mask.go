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
func prepareMaskedEdit(req *underlying.ImageRequest) (*underlying.ImageRequest, error) {
	if req.Mask == nil || len(req.Images) == 0 {
		return req, nil
	}

	primary := req.Images[0]
	if len(primary.Data) == 0 || len(req.Mask.Data) == 0 {
		return req, nil
	}

	mask, err := png.DecodeConfig(bytes.NewReader(req.Mask.Data))
	if err != nil {
		return nil, fmt.Errorf("image request: decode mask: %w", err)
	}

	if !hasAlpha(mask.ColorModel) {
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

	if config.Width != mask.Width || config.Height != mask.Height {
		return nil, fmt.Errorf(
			"image request: the mask is %dx%d but the image to edit is %dx%d",
			mask.Width, mask.Height, config.Width, config.Height,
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

	prepared := *req
	prepared.Images = append([]*underlying.MediaContent{
		underlying.NewMediaContentFromData(underlying.MediaTypeImagePNG, encoded.Bytes()),
	}, req.Images[1:]...)

	return &prepared, nil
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
