package gemini

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/color"
	_ "image/jpeg" // decodes the size of the image to edit
	"image/png"

	"github.com/taichu-lang/raven-agents/generative/underlying"
)

// maxMaskPixels bounds the mask to decode, as a small png may expand to gigabytes. The api edits images of up
// to about 2K, far below.
const maxMaskPixels = 4096 * 4096

// maskFrom converts the mask of a request, whose fully transparent pixels mark the region to edit, into the one
// the api takes: an opaque png where that region is white and the rest black. The mask must be of the size of
// the source image; that is left to the api when the size cannot be read here, ex: a url or a webp.
func maskFrom(mask, source *underlying.MediaContent) ([]byte, error) {
	if len(mask.Data) == 0 {
		return nil, errors.New("image request: the mask must be given as bytes")
	}

	size, err := png.DecodeConfig(bytes.NewReader(mask.Data))
	if err != nil {
		return nil, fmt.Errorf("image request: decode mask: %w", err)
	}

	if size.Width > maxMaskPixels/size.Height {
		return nil, fmt.Errorf("image request: the mask is too large: %dx%d", size.Width, size.Height)
	}

	config, _, err := image.DecodeConfig(bytes.NewReader(source.Data))
	if err == nil && (config.Width != size.Width || config.Height != size.Height) {
		return nil, fmt.Errorf(
			"image request: the mask is %dx%d but the image to edit is %dx%d",
			size.Width, size.Height, config.Width, config.Height,
		)
	}

	decoded, err := png.Decode(bytes.NewReader(mask.Data))
	if err != nil {
		return nil, fmt.Errorf("image request: decode mask: %w", err)
	}

	bounds := decoded.Bounds()
	converted := image.NewGray(bounds)
	editable := false
	for y := bounds.Min.Y; y < bounds.Max.Y; y++ {
		for x := bounds.Min.X; x < bounds.Max.X; x++ {
			if _, _, _, alpha := decoded.At(x, y).RGBA(); alpha == 0 {
				converted.SetGray(x, y, color.Gray{Y: 255})
				editable = true
			}
		}
	}

	if !editable {
		return nil, errors.New("image request: the mask has no transparent pixel, so there is nothing to edit")
	}

	var encoded bytes.Buffer
	if err := png.Encode(&encoded, converted); err != nil {
		return nil, fmt.Errorf("image request: encode mask: %w", err)
	}

	return encoded.Bytes(), nil
}
