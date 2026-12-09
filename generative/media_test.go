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
		return nil, underlying.ErrMediaNotFound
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

func TestImageRunnerBuildRequest(t *testing.T) {
	store := memoryMedia{"med_old": []byte("old"), "med_new": []byte("new"), "med_up": []byte("up")}
	runner := &Runner{media: store}

	tests := []struct {
		name     string
		messages []*underlying.Message
		want     []string
	}{
		{
			name:     "generate",
			messages: []*underlying.Message{text(underlying.RoleUser, " a cat ")},
		},
		{
			name: "follow-up edits the latest generated image",
			messages: []*underlying.Message{
				text(underlying.RoleUser, "a cat"),
				assistant("med_old"),
				assistant("med_new"),
				text(underlying.RoleUser, "a cat"),
			},
			want: []string{"new"},
		},
		{
			name: "attachments win over the history",
			messages: []*underlying.Message{
				assistant("med_new"),
				text(underlying.RoleUser, "a cat", reference("med_up")),
			},
			want: []string{"up"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			request, err := runner.buildImageRequest(context.Background(), tt.messages)
			if err != nil {
				t.Fatal(err)
			}

			if request.Prompt != "a cat" {
				t.Fatalf("unexpected request %+v", request)
			}

			if len(request.Images) != len(tt.want) {
				t.Fatalf("got %d images, want %d", len(request.Images), len(tt.want))
			}

			for i, image := range request.Images {
				if string(image.Data) != tt.want[i] {
					t.Fatalf("image %d is %q, want %q", i, image.Data, tt.want[i])
				}
			}
		})
	}

	if _, err := runner.buildImageRequest(context.Background(), []*underlying.Message{
		text(underlying.RoleUser, "edit", reference("med_gone")),
	}); err == nil {
		t.Fatal("expected an error for a missing source image")
	}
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
