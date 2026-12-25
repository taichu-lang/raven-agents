package application

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/taichu-lang/raven-agents/agent"
	"github.com/taichu-lang/raven-agents/apiserver/domain"
	"github.com/taichu-lang/raven-agents/apiserver/infrastructure"
	"github.com/taichu-lang/raven-agents/generative"
	"github.com/taichu-lang/raven-agents/generative/raven"
	"github.com/taichu-lang/raven-agents/generative/underlying"
	"github.com/taichu-lang/raven-agents/pkg/blob"
	"github.com/taichu-lang/raven-agents/pkg/database"
)

// memoryObjects is an object store in memory.
type memoryObjects struct {
	mu      sync.Mutex
	objects map[string][]byte
}

func (m *memoryObjects) Put(_ context.Context, key string, body io.Reader, _ int64, _ string) error {
	data, err := io.ReadAll(body)
	if err != nil {
		return err
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	m.objects[key] = data
	return nil
}

func (m *memoryObjects) Get(_ context.Context, key string) (*blob.Object, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	data, ok := m.objects[key]
	if !ok {
		return nil, blob.ErrNotFound
	}

	return &blob.Object{Body: io.NopCloser(bytes.NewReader(data)), Size: int64(len(data))}, nil
}

func (m *memoryObjects) Delete(_ context.Context, key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.objects, key)
	return nil
}

func newTestMediaService(t *testing.T) *MediaService {
	t.Helper()
	store := infrastructure.NewStore(&database.StoreConfig{
		Sqlite: &database.SqliteConfig{Path: filepath.Join(t.TempDir(), "test.db")},
	})
	t.Cleanup(func() { _ = store.Close() })

	return &MediaService{
		store:      store.Media,
		objects:    &memoryObjects{objects: make(map[string][]byte)},
		signingKey: make([]byte, 32),
		maxUpload:  1 << 20,
		logger:     slog.Default(),
	}
}

// newTestGenerationService returns a service whose upstream speaks the generation api too, and the last request
// the upstream got. The upstream answers with an inline image for the image model.
func newTestGenerationService(t *testing.T) (*GenerationService, *MediaService, *underlying.GenerateRequest) {
	t.Helper()
	last := &underlying.GenerateRequest{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*last = underlying.GenerateRequest{}
		if err := json.NewDecoder(r.Body).Decode(last); err != nil {
			t.Error(err)
			return
		}

		contents := underlying.MessageContents{underlying.NewTextContent("done")}
		if last.Model == "image" {
			contents = underlying.MessageContents{
				underlying.NewMediaContentFromData(underlying.MediaTypeImagePNG, []byte("generated")),
			}
		}

		_ = json.NewEncoder(w).Encode(&raven.GenerateResponse{
			Message:      underlying.NewMessage(underlying.RoleAssistant, contents),
			Usage:        &underlying.UsageContent{Total: 7},
			FinishReason: underlying.FinishReasonDone,
		})
	}))
	t.Cleanup(server.Close)

	provider := func(kind string) *underlying.ProviderOptions {
		return &underlying.ProviderOptions{
			Instructions: "server instructions",
			BaseURL:      server.URL,
			Protocol:     underlying.ProtocolRaven,
			Catalog: &underlying.Catalog{
				ID:         kind,
				Modalities: underlying.Modalities{Input: []string{"text", "image"}, Output: []string{kind}},
			},
		}
	}

	media := newTestMediaService(t)
	router := mapRouter{"text": provider("text"), "image": provider("image")}
	return NewGenerationService(router, media), media, last
}

// seed saves an image of the user and returns its reference.
func seed(t *testing.T, media *MediaService, userID int64, data string) *underlying.MediaContent {
	t.Helper()
	image := underlying.NewMediaContentFromData(underlying.MediaTypeImagePNG, []byte(data))
	reference, err := media.ForUser(userID, "").Save(t.Context(), image, nil)
	if err != nil {
		t.Fatal(err)
	}

	return reference
}

func userMessage(contents ...underlying.MessageContent) []*underlying.Message {
	return []*underlying.Message{underlying.NewMessage(underlying.RoleUser, contents)}
}

// The references of the user are resolved, the ones of another user are only named as unavailable, and the
// instructions of the server are never sent.
func TestGenerateText(t *testing.T) {
	service, media, upstream := newTestGenerationService(t)
	own, foreign := seed(t, media, 1, "mine"), seed(t, media, 2, "theirs")

	for _, instructions := range []string{"be brief", ""} {
		stream, code, err := service.Generate(t.Context(), 1, &underlying.GenerateRequest{
			Model:        "text",
			Instructions: instructions,
			Messages:     userMessage(underlying.NewTextContent("look"), own, foreign),
		})
		if code != domain.ApiCodeSuccess {
			t.Fatalf("code = %d, err = %v", code, err)
		}

		response, err := raven.Collect(stream)
		if err != nil {
			t.Fatal(err)
		}

		if response.Message.Contents.CollectText() != "done" || response.Usage.Total != 7 {
			t.Errorf("response = %+v", response)
		}

		if upstream.Instructions != instructions {
			t.Errorf("instructions = %q, want %q", upstream.Instructions, instructions)
		}

		images, _ := upstream.Images()
		if len(images) != 1 || string(images[0].Data) != "mine" {
			t.Errorf("images sent upstream = %+v", images)
		}

		if text := upstream.Messages[0].Contents.CollectText(); !strings.Contains(text, "no longer available") {
			t.Errorf("text sent upstream = %q", text)
		}
	}
}

// The source image and the mask are resolved, and the generated image is saved for the message that is
// returned.
func TestGenerateImage(t *testing.T) {
	service, media, upstream := newTestGenerationService(t)
	mask := seed(t, media, 1, "mask")
	mask.Metadata = &underlying.MediaMetadata{ReferenceType: underlying.MediaReferenceMask}

	stream, code, err := service.Generate(t.Context(), 1, &underlying.GenerateRequest{
		Model:    "image",
		Messages: userMessage(underlying.NewTextContent("a cat"), seed(t, media, 1, "source"), mask),
	})
	if code != domain.ApiCodeSuccess {
		t.Fatalf("code = %d, err = %v", code, err)
	}

	response, err := raven.Collect(stream)
	if err != nil {
		t.Fatal(err)
	}

	sources, sent := upstream.Images()
	if len(sources) != 1 || string(sources[0].Data) != "source" || sent == nil || string(sent.Data) != "mask" {
		t.Errorf("sources = %+v, mask = %+v", sources, sent)
	}

	id, ok := response.Message.Contents[0].(*underlying.MediaContent).MediaID()
	if !ok || len(response.Message.Contents) != 1 {
		t.Fatalf("contents = %+v, want one reference", response.Message.Contents)
	}

	saved, err := media.store.Get(t.Context(), 1, id)
	if err != nil || saved == nil || saved.Prompt != "a cat" || saved.OriginMessageID != response.Message.ID {
		t.Errorf("saved = %+v, %v", saved, err)
	}
}

// meteringSource records the model of the calls it meters, and the usages it sees.
type meteringSource struct {
	contexts []*agent.MiddlewareContext
	usages   int
}

func (m *meteringSource) WithMiddlewares(
	_ context.Context,
	mc *agent.MiddlewareContext,
) []generative.Middleware {
	m.contexts = append(m.contexts, mc)
	return []generative.Middleware{m}
}

func (m *meteringSource) Run(
	next generative.RunFunc,
	ctx context.Context,
	input *underlying.GenerateRequest,
) underlying.ResponseStream {
	return func(yield func(*underlying.ResponseChunk, error) bool) {
		for chunk, err := range next(ctx, input) {
			if err == nil && chunk.Type == underlying.ResponseChunkTypeUsage {
				m.usages++
			}

			if !yield(chunk, err) {
				return
			}
		}
	}
}

// failingObjects is an object store that cannot be written.
type failingObjects struct {
	blob.ObjectStore
}

func (failingObjects) Put(context.Context, string, io.Reader, int64, string) error {
	return errors.New("no space")
}

func TestGenerateIsMetered(t *testing.T) {
	service, media, _ := newTestGenerationService(t)
	source := &meteringSource{}
	ctx := agent.ContextWithMiddlewareSource(t.Context(), source)
	generate := func(model string) error {
		stream, _, err := service.Generate(ctx, 1, &underlying.GenerateRequest{
			Model: model, Messages: userMessage(underlying.NewTextContent("a cat")),
		})
		if err != nil {
			t.Fatal(err)
		}

		_, err = raven.Collect(stream)
		return err
	}

	if err := generate("image"); err != nil || source.usages != 1 {
		t.Fatalf("usages = %d, err = %v", source.usages, err)
	}

	if mc := source.contexts[0]; mc.UserID != 1 || mc.Model != "image" || mc.Kind != underlying.ModelKindImage {
		t.Errorf("middleware context = %+v", mc)
	}

	// An image that could not be saved is not billed.
	media.objects = failingObjects{media.objects}
	if err := generate("image"); err == nil || source.usages != 1 {
		t.Errorf("usages = %d, err = %v", source.usages, err)
	}
}

func TestGenerateRefused(t *testing.T) {
	service, media, _ := newTestGenerationService(t)
	source := &meteringSource{}
	ctx := agent.ContextWithMiddlewareSource(t.Context(), source)
	prompt := underlying.NewTextContent("a cat")

	tooMany := []underlying.MessageContent{prompt}
	for range generative.MaxSourceImages + 1 {
		tooMany = append(tooMany, seed(t, media, 1, "source"))
	}

	schema, format := underlying.WithTextOutputFormat[struct{}]()
	tests := []struct {
		name    string
		request *underlying.GenerateRequest
		want    domain.ApiCode
	}{
		{
			"unknown model",
			&underlying.GenerateRequest{Model: "other", Messages: userMessage(prompt)},
			domain.ApiCodeResourceUnavailable,
		},
		{"no message", &underlying.GenerateRequest{Model: "text"}, domain.ApiCodeInput},
		{
			"image format of a text model",
			&underlying.GenerateRequest{
				Model: "text", Messages: userMessage(prompt),
				ResponseFormat: []*underlying.ResponseFormat{{Type: underlying.ResponseFormatImage}},
			},
			domain.ApiCodeInput,
		},
		{
			"text format of an image model",
			&underlying.GenerateRequest{
				Model: "image", Messages: userMessage(prompt),
				ResponseFormat: []*underlying.ResponseFormat{
					{Type: underlying.ResponseFormatText, Name: schema, Schema: format},
				},
			},
			domain.ApiCodeInput,
		},
		{
			"streamed image",
			&underlying.GenerateRequest{Model: "image", Stream: true, Messages: userMessage(prompt)},
			domain.ApiCodeInput,
		},
		{
			"image without prompt",
			&underlying.GenerateRequest{Model: "image", Messages: userMessage(tooMany[1])},
			domain.ApiCodeInput,
		},
		{
			"too many source images",
			&underlying.GenerateRequest{Model: "image", Messages: userMessage(tooMany...)},
			domain.ApiCodeInput,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if _, code, err := service.Generate(ctx, 1, test.request); code != test.want || err == nil {
				t.Errorf("code = %d, err = %v, want %d", code, err, test.want)
			}
		})
	}

	if len(source.contexts) != 0 {
		t.Errorf("%d refused requests reached the metering", len(source.contexts))
	}
}

func TestGenerateImageFromTheMediaOfAnotherUser(t *testing.T) {
	service, media, _ := newTestGenerationService(t)
	stream, _, err := service.Generate(t.Context(), 1, &underlying.GenerateRequest{
		Model:    "image",
		Messages: userMessage(underlying.NewTextContent("a cat"), seed(t, media, 2, "theirs")),
	})
	if err != nil {
		t.Fatal(err)
	}

	if _, err := raven.Collect(stream); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Errorf("err = %v, want the source image not found", err)
	}
}
