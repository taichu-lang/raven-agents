package domain

import (
	"testing"

	"github.com/taichu-lang/raven-agents/generative/underlying"
)

func TestToImageRequest(t *testing.T) {
	primary := underlying.NewMediaReference("med_primary", underlying.MediaTypeImagePNG, "")
	attachment := underlying.NewMediaReference("med_attachment", underlying.MediaTypeImagePNG, "")
	mask := underlying.NewMediaReference("med_mask", underlying.MediaTypeImagePNG, "")
	chat := &ChatRequest{
		Prompt:      " a cat\n",
		ImageParams: ImageParams{AspectRatio: "3:2", Quality: "high"},
	}

	request, err := chat.ToImageRequest(primary, []*underlying.MediaContent{attachment}, mask)
	if err != nil {
		t.Fatal(err)
	}

	if err := request.ValidateImage(); err != nil {
		t.Fatal(err)
	}

	if got := request.ImagePrompt(); got != "a cat" {
		t.Errorf("prompt = %q", got)
	}

	// The mask applies to the first image, which must be the primary one.
	sources, gotMask := request.Images()
	if len(sources) != 2 || sources[0].URI != primary.URI || sources[1].URI != attachment.URI {
		t.Errorf("unexpected sources %+v", sources)
	}

	if gotMask == nil || gotMask.URI != mask.URI {
		t.Errorf("unexpected mask %+v", gotMask)
	}

	format := request.GetImageResponseFormat()
	if format == nil || format.AspectRatio != "3:2" || format.Quality != "high" {
		t.Errorf("unexpected format %+v", format)
	}
}

func TestToImageRequestAspectRatio(t *testing.T) {
	image := underlying.NewMediaReference("med_image", underlying.MediaTypeImagePNG, "")
	tests := map[string]struct {
		picked      string
		primary     *underlying.MediaContent
		attachments []*underlying.MediaContent
		want        string
	}{
		"new image is a square":            {want: "1:1"},
		"picked ratio is kept":             {picked: "3:2", want: "3:2"},
		"edit leaves it to the model":      {primary: image},
		"references leave it to the model": {attachments: []*underlying.MediaContent{image}},
	}

	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			chat := &ChatRequest{Prompt: "a cat", ImageParams: ImageParams{AspectRatio: test.picked}}
			request, err := chat.ToImageRequest(test.primary, test.attachments, nil)
			if err != nil {
				t.Fatal(err)
			}

			if got := request.GetImageResponseFormat().AspectRatio; got != test.want {
				t.Errorf("aspect ratio = %q, want %q", got, test.want)
			}
		})
	}
}

func TestToImageRequestRefusesInvalidMedia(t *testing.T) {
	image := underlying.NewMediaReference("med_image", underlying.MediaTypeImagePNG, "")
	pdf := underlying.NewMediaReference("med_pdf", underlying.MediaType("application/pdf"), "")
	jpeg := underlying.NewMediaReference("med_jpeg", underlying.MediaType("image/jpeg"), "")

	tests := map[string]struct {
		primary     *underlying.MediaContent
		attachments []*underlying.MediaContent
		mask        *underlying.MediaContent
	}{
		"primary is not an image":    {primary: pdf},
		"attachment is not an image": {attachments: []*underlying.MediaContent{pdf}},
		"mask without primary":       {attachments: []*underlying.MediaContent{image}, mask: image},
		"mask is not a png":          {primary: image, mask: jpeg},
	}

	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			chat := &ChatRequest{Prompt: "a cat"}
			if _, err := chat.ToImageRequest(test.primary, test.attachments, test.mask); err == nil {
				t.Fatal("expected an error")
			}
		})
	}
}
