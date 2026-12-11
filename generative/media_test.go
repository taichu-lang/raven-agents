package generative

import (
	"context"
	"strings"
	"testing"

	"github.com/taichu-lang/raven-agents/generative/underlying"
)

// memoryMedia is a media store holding the bytes of every media by id.
type memoryMedia map[string][]byte

func (m memoryMedia) Load(_ context.Context, id string) (*underlying.MediaContent, error) {
	data, ok := m[id]
	if !ok {
		return nil, nil
	}

	return underlying.NewMediaContentFromData(underlying.MediaTypeImagePNG, data), nil
}

func (m memoryMedia) Save(
	_ context.Context,
	media *underlying.MediaContent,
	_ *underlying.MediaMeta,
) (*underlying.MediaContent, error) {
	id := "med_" + string(rune('a'+len(m)))
	m[id] = media.Data
	return underlying.NewMediaReference(id, media.MediaType, ""), nil
}

func reference(id string) *underlying.MediaContent {
	return underlying.NewMediaReference(id, underlying.MediaTypeImagePNG, "")
}

func text(role underlying.Role, value string, media ...underlying.MessageContent) *underlying.Message {
	contents := append(underlying.MessageContents{underlying.NewTextContent(value)}, media...)
	return underlying.NewMessage(role, contents)
}

func assistant(id string) *underlying.Message {
	return underlying.NewMessage(underlying.RoleAssistant, underlying.MessageContents{reference(id)})
}

// The assistant's images are lifted into a user message the text models accept; the images beyond the budget
// and the missing ones become placeholders.
func TestMediaMiddlewareLiftsAssistantImages(t *testing.T) {
	store := memoryMedia{"med_a": []byte("a"), "med_b": []byte("b")}
	messages := []*underlying.Message{
		text(underlying.RoleUser, "draw", reference("med_gone")),
		assistant("med_a"),
		assistant("med_b"),
		text(underlying.RoleUser, "what is in the image?"),
	}

	rewritten := NewMediaMiddleware(store, 1).rewrite(context.Background(), messages)
	if len(rewritten) != 5 {
		t.Fatalf("got %d messages, want 5", len(rewritten))
	}

	for _, message := range rewritten {
		if message.Role != underlying.RoleAssistant {
			continue
		}

		for _, content := range message.Contents {
			if _, ok := content.(*underlying.MediaContent); ok {
				t.Fatal("an assistant message still holds media")
			}
		}
	}

	if got := rewritten[0].Contents.CollectText(); !strings.Contains(got, "med_gone") {
		t.Fatalf("missing placeholder for the unavailable image: %q", got)
	}

	if got := rewritten[1].Contents.CollectText(); !strings.Contains(got, "med_a") {
		t.Fatalf("missing placeholder for the image beyond the budget: %q", got)
	}

	lifted := rewritten[3]
	if lifted.Role != underlying.RoleUser || !strings.Contains(lifted.Contents.CollectText(), "med_b") {
		t.Fatalf("unexpected lifted message %+v", lifted)
	}

	var pixels int
	for _, content := range lifted.Contents {
		if media, ok := content.(*underlying.MediaContent); ok && string(media.Data) == "b" {
			pixels++
		}
	}

	if pixels != 1 {
		t.Fatalf("the lifted message holds %d resolved images, want 1", pixels)
	}

	// Messages without media are passed through untouched.
	plain := []*underlying.Message{text(underlying.RoleUser, "hi")}
	if got := NewMediaMiddleware(store, 4).rewrite(context.Background(), plain); got[0] != plain[0] {
		t.Fatal("a message without media was rewritten")
	}
}

// A follow-up refines the image the model produced last; the user's own images are not generated ones.
func TestLatestGeneratedImage(t *testing.T) {
	messages := []*underlying.Message{
		text(underlying.RoleUser, "a cat"),
		assistant("med_old"),
		assistant("med_new"),
		text(underlying.RoleUser, "a dog", reference("med_up")),
	}

	images := LatestGeneratedImage(messages)
	if len(images) != 1 || images[0].URI != reference("med_new").URI {
		t.Fatalf("unexpected images %+v", images)
	}

	if images := LatestGeneratedImage(messages[:1]); len(images) != 0 {
		t.Fatalf("expected no image, got %+v", images)
	}
}

// The request is checked and its references resolved before the image model is called.
func TestImageRunnerGenerateRejects(t *testing.T) {
	runner := &ImageRunner{media: memoryMedia{"med_a": []byte("a")}}
	tooMany := make([]*underlying.MediaContent, 0, MaxSourceImages+1)
	for range MaxSourceImages + 1 {
		tooMany = append(tooMany, reference("med_a"))
	}

	tests := map[string]*underlying.ImageRequest{
		"too many sources":    {Prompt: "edit", Images: tooMany},
		"mask without source": {Prompt: "edit", Mask: reference("med_a")},
		"missing source":      {Prompt: "edit", Images: []*underlying.MediaContent{reference("med_gone")}},
		"missing mask": {
			Prompt: "edit",
			Images: []*underlying.MediaContent{reference("med_a")},
			Mask:   reference("med_gone"),
		},
	}
	for name, request := range tests {
		t.Run(name, func(t *testing.T) {
			if _, err := runner.Generate(context.Background(), request); err == nil {
				t.Fatal("expected an error")
			}
		})
	}
}
