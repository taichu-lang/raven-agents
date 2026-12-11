package openai

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"testing"

	"github.com/taichu-lang/raven-agents/generative/underlying"
)

func encodeTestImage(t *testing.T, width, height int, format string) []byte {
	t.Helper()

	canvas := image.NewNRGBA(image.Rect(0, 0, width, height))
	canvas.Set(0, 0, color.NRGBA{A: 255})

	var buffer bytes.Buffer
	var err error
	switch format {
	case "jpeg":
		err = jpeg.Encode(&buffer, canvas, nil)
	case "gray":
		err = png.Encode(&buffer, image.NewGray(image.Rect(0, 0, width, height)))
	default:
		err = png.Encode(&buffer, canvas)
	}

	if err != nil {
		t.Fatal(err)
	}

	return buffer.Bytes()
}

func TestPrepareMaskedEdit(t *testing.T) {
	mask := underlying.NewMediaContentFromData(underlying.MediaTypeImagePNG, encodeTestImage(t, 32, 16, "png"))
	reference := underlying.NewMediaContentFromData(underlying.MediaTypeImagePNG, []byte("reference"))

	t.Run("a png of the mask size is sent as is", func(t *testing.T) {
		primary := underlying.NewMediaContentFromData(
			underlying.MediaTypeImagePNG,
			encodeTestImage(t, 32, 16, "png"),
		)
		req := &underlying.ImageRequest{Prompt: "p", Images: []*underlying.MediaContent{primary}, Mask: mask}
		prepared, err := prepareMaskedEdit(req)
		if err != nil {
			t.Fatal(err)
		}

		if prepared != req {
			t.Fatal("the request was copied")
		}
	})

	t.Run("a jpeg is re-encoded as png, the references are kept", func(t *testing.T) {
		primary := underlying.NewMediaContentFromData(
			underlying.MediaTypeImageJPG,
			encodeTestImage(t, 32, 16, "jpeg"),
		)
		req := &underlying.ImageRequest{
			Prompt: "p",
			Images: []*underlying.MediaContent{primary, reference},
			Mask:   mask,
		}
		prepared, err := prepareMaskedEdit(req)
		if err != nil {
			t.Fatal(err)
		}

		if prepared.Images[0].MediaType != underlying.MediaTypeImagePNG || req.Images[0] != primary {
			t.Fatalf(
				"unexpected first image %s, or the caller's request was modified",
				prepared.Images[0].MediaType,
			)
		}

		if _, err := png.DecodeConfig(bytes.NewReader(prepared.Images[0].Data)); err != nil {
			t.Fatalf("the first image is not a png: %v", err)
		}

		if len(prepared.Images) != 2 || prepared.Images[1] != reference {
			t.Fatal("the references were not kept")
		}
	})

	t.Run("a size mismatch fails", func(t *testing.T) {
		primary := underlying.NewMediaContentFromData(
			underlying.MediaTypeImagePNG,
			encodeTestImage(t, 16, 16, "png"),
		)
		req := &underlying.ImageRequest{Prompt: "p", Images: []*underlying.MediaContent{primary}, Mask: mask}
		if _, err := prepareMaskedEdit(req); err == nil {
			t.Fatal("expected an error for a mask of another size")
		}
	})

	t.Run("a mask without alpha fails", func(t *testing.T) {
		primary := underlying.NewMediaContentFromData(
			underlying.MediaTypeImagePNG,
			encodeTestImage(t, 32, 16, "png"),
		)
		gray := underlying.NewMediaContentFromData(
			underlying.MediaTypeImagePNG,
			encodeTestImage(t, 32, 16, "gray"),
		)
		req := &underlying.ImageRequest{Prompt: "p", Images: []*underlying.MediaContent{primary}, Mask: gray}
		if _, err := prepareMaskedEdit(req); err == nil {
			t.Fatal("expected an error for a mask without an alpha channel")
		}
	})
}
