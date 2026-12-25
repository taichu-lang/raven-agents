package generative

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/taichu-lang/raven-agents/generative/underlying"
)

type fakeImageProvider struct {
	underlying.Provider

	calls   int
	request *underlying.GenerateRequest
	err     error
	usage   *underlying.UsageContent
}

func (f *fakeImageProvider) Generate(
	_ context.Context,
	input *underlying.GenerateRequest,
) underlying.ResponseStream {
	f.calls++
	f.request = input
	return func(yield func(*underlying.ResponseChunk, error) bool) {
		if f.err != nil {
			yield(nil, f.err)
			return
		}

		usage := f.usage
		if usage == nil {
			usage = &underlying.UsageContent{Total: 3}
		}
		if usage.Total > 0 && !yield(&underlying.ResponseChunk{
			Type:     underlying.ResponseChunkTypeUsage,
			Role:     underlying.RoleAssistant,
			Contents: underlying.MessageContents{usage},
		}, nil) {
			return
		}

		message := underlying.NewMessage(
			underlying.RoleAssistant,
			underlying.MessageContents{
				underlying.NewMediaContentFromData(underlying.MediaTypeImagePNG, []byte("image")),
			},
		)
		yield(&underlying.ResponseChunk{
			Message:      *message,
			Type:         underlying.ResponseChunkTypeFinal,
			FinishReason: underlying.FinishReasonDone,
		}, nil)
	}
}

type fakeMediaStore struct {
	underlying.MediaStore

	media   map[string]*underlying.MediaContent
	saveErr error
	saved   []*underlying.MediaContent
	metas   []*underlying.MediaMeta
}

func (f *fakeMediaStore) Load(_ context.Context, id string) (*underlying.MediaContent, error) {
	return f.media[id], nil
}

func (f *fakeMediaStore) Save(
	_ context.Context,
	media *underlying.MediaContent,
	meta *underlying.MediaMeta,
) (*underlying.MediaContent, error) {
	if f.saveErr != nil {
		return nil, f.saveErr
	}

	f.saved = append(f.saved, media)
	f.metas = append(f.metas, meta)
	return underlying.NewMediaReference("med_out", media.MediaType, ""), nil
}

type middlewareRecorder struct {
	name   string
	err    error
	events *[]string
}

func (r *middlewareRecorder) Run(
	next RunFunc,
	ctx context.Context,
	input *underlying.GenerateRequest,
) underlying.ResponseStream {
	return func(yield func(*underlying.ResponseChunk, error) bool) {
		if r.err != nil {
			yield(nil, r.err)
			return
		}

		*r.events = append(*r.events, r.name+" before")
		for chunk, err := range next(ctx, input) {
			if err != nil {
				*r.events = append(*r.events, r.name+" failed")
				yield(nil, err)
				return
			}

			if !yield(chunk, nil) {
				return
			}
		}

		*r.events = append(*r.events, r.name+" after")
	}
}

func newImageRequest(
	prompt string,
	sources []*underlying.MediaContent,
	mask *underlying.MediaContent,
) *underlying.GenerateRequest {
	contents := underlying.MessageContents{underlying.NewTextContent(prompt)}
	for _, source := range sources {
		contents = append(contents, source)
	}
	if mask != nil {
		contents = append(contents, mask)
	}

	return &underlying.GenerateRequest{
		Messages: []*underlying.Message{
			underlying.NewMessage(underlying.RoleUser, contents),
		},
		ResponseFormat: []*underlying.ResponseFormat{{Type: underlying.ResponseFormatImage}},
	}
}

func maskReference(id string) *underlying.MediaContent {
	mask := reference(id)
	mask.Metadata = &underlying.MediaMetadata{ReferenceType: underlying.MediaReferenceMask}
	return mask
}

func collectImageChunks(t *testing.T, stream underlying.ResponseStream) []*underlying.ResponseChunk {
	t.Helper()

	chunks := make([]*underlying.ResponseChunk, 0)
	for chunk, err := range stream {
		if err != nil {
			t.Fatal(err)
		}

		chunks = append(chunks, chunk)
	}

	return chunks
}

func newTestImageRunner(store *fakeMediaStore, middlewares ...Middleware) (*Runner, *fakeImageProvider) {
	provider := &fakeImageProvider{}
	runner := &Runner{logger: slog.Default(), underlying: provider}
	image := &underlying.Catalog{Modalities: underlying.Modalities{Output: []string{"image"}}}
	runner.entrypoint = compileRunChain(
		runner.invoke,
		defaultMiddlewares(&underlying.ProviderOptions{Catalog: image}, store, middlewares),
	)
	return runner, provider
}

func TestImageMediaMiddlewareResolvesAndSaves(t *testing.T) {
	store := &fakeMediaStore{media: map[string]*underlying.MediaContent{
		"med_src":  underlying.NewMediaContentFromData(underlying.MediaTypeImagePNG, []byte("src")),
		"med_mask": underlying.NewMediaContentFromData(underlying.MediaTypeImagePNG, []byte("mask")),
	}}
	runner, provider := newTestImageRunner(store)
	request := newImageRequest(
		"a cat",
		[]*underlying.MediaContent{reference("med_src")},
		maskReference("med_mask"),
	)

	chunks := collectImageChunks(t, runner.Run(t.Context(), request))
	if len(chunks) != 2 {
		t.Fatalf("got %d chunks, want usage and final", len(chunks))
	}

	if chunks[0].Type != underlying.ResponseChunkTypeUsage ||
		chunks[1].Type != underlying.ResponseChunkTypeFinal {
		t.Fatalf("unexpected chunk order: %q, %q", chunks[0].Type, chunks[1].Type)
	}

	sources, mask := provider.request.Images()
	if len(sources) != 1 || string(sources[0].Data) != "src" {
		t.Fatalf("source was not resolved: %+v", sources)
	}

	if mask == nil || string(mask.Data) != "mask" || !mask.IsMask() {
		t.Fatalf("mask was not resolved with its metadata: %+v", mask)
	}

	if len(store.saved) != 1 || string(store.saved[0].Data) != "image" {
		t.Fatalf("unexpected saved media %+v", store.saved)
	}

	if store.metas[0].Prompt != "a cat" || store.metas[0].MessageID == "" {
		t.Fatalf("unexpected media meta %+v", store.metas[0])
	}

	result, ok := chunks[1].Contents[0].(*underlying.MediaContent)
	if !ok || result.URI != "raven-file://med_out" {
		t.Fatalf("final content was not replaced by a reference: %+v", chunks[1].Contents)
	}
}

func TestImageMediaMiddlewareWrapsInOrder(t *testing.T) {
	events := make([]string, 0)
	provider := &fakeImageProvider{}
	runner := &Runner{logger: slog.Default(), underlying: provider}
	runner.entrypoint = compileRunChain(runner.invoke, []Middleware{
		&middlewareRecorder{name: "outer", events: &events},
		NewImageMediaMiddleware(&fakeMediaStore{}),
		&middlewareRecorder{name: "inner", events: &events},
	})

	if _, err := drainImage(runner.Run(t.Context(), newImageRequest("a cat", nil, nil))); err != nil {
		t.Fatal(err)
	}

	if want := []string{"outer before", "inner before", "inner after", "outer after"}; !slices.Equal(
		events,
		want,
	) {
		t.Fatalf("events = %v, want %v", events, want)
	}
}

func TestImageMediaMiddlewareRejects(t *testing.T) {
	store := &fakeMediaStore{media: map[string]*underlying.MediaContent{
		"med_a": underlying.NewMediaContentFromData(underlying.MediaTypeImagePNG, []byte("a")),
	}}
	runner, provider := newTestImageRunner(store)
	tooMany := make([]*underlying.MediaContent, 0, MaxSourceImages+1)
	for range MaxSourceImages + 1 {
		tooMany = append(tooMany, reference("med_a"))
	}

	tests := []struct {
		name    string
		request *underlying.GenerateRequest
		// want is nil for any error.
		want error
	}{
		{"too many sources", newImageRequest("edit", tooMany, nil), nil},
		{
			"mask without source",
			newImageRequest("edit", nil, maskReference("med_a")),
			nil,
		},
		{"empty prompt", newImageRequest(" ", nil, nil), nil},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := drainImage(runner.Run(t.Context(), test.request))
			if err == nil || (test.want != nil && !errors.Is(err, test.want)) {
				t.Fatalf("err = %v, want %v", err, test.want)
			}
		})
	}

	if provider.calls != 0 {
		t.Fatalf("the provider was called %d times", provider.calls)
	}
}

func TestImageMediaMiddlewareSaveFailureDoesNotYieldUsage(t *testing.T) {
	events := make([]string, 0)
	store := &fakeMediaStore{saveErr: errors.New("no space")}
	provider := &fakeImageProvider{}
	runner := &Runner{logger: slog.Default(), underlying: provider}
	runner.entrypoint = compileRunChain(runner.invoke, []Middleware{
		&middlewareRecorder{name: "metering", events: &events},
		NewImageMediaMiddleware(store),
	})

	var usageSeen bool
	for chunk, err := range runner.Run(t.Context(), newImageRequest("a cat", nil, nil)) {
		if err != nil {
			if !strings.Contains(err.Error(), "save generated image") {
				t.Fatalf("unexpected error: %v", err)
			}
			continue
		}
		if chunk.Type == underlying.ResponseChunkTypeUsage {
			usageSeen = true
		}
	}

	if usageSeen {
		t.Fatal("usage was delivered despite the failed save")
	}

	if want := []string{"metering before", "metering failed"}; !slices.Equal(events, want) {
		t.Fatalf("events = %v, want %v", events, want)
	}
}

func TestImageMediaMiddlewarePropagatesProviderError(t *testing.T) {
	providerErr := errors.New("upstream")
	provider := &fakeImageProvider{err: providerErr}
	events := make([]string, 0)
	runner := &Runner{logger: slog.Default(), underlying: provider}
	runner.entrypoint = compileRunChain(runner.invoke, []Middleware{
		&middlewareRecorder{name: "metering", events: &events},
		NewImageMediaMiddleware(&fakeMediaStore{}),
	})

	if _, err := drainImage(runner.Run(t.Context(), newImageRequest("a cat", nil, nil))); !errors.Is(
		err,
		providerErr,
	) {
		t.Fatalf("err = %v, want %v", err, providerErr)
	}

	if want := []string{"metering before", "metering failed"}; !slices.Equal(events, want) {
		t.Fatalf("events = %v, want %v", events, want)
	}
}

func drainImage(stream underlying.ResponseStream) ([]*underlying.ResponseChunk, error) {
	chunks := make([]*underlying.ResponseChunk, 0)
	for chunk, err := range stream {
		if err != nil {
			return chunks, err
		}
		chunks = append(chunks, chunk)
	}

	return chunks, nil
}
