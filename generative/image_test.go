package generative

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"testing"

	"github.com/taichu-lang/raven-agents/generative/underlying"
)

type fakeImageProvider struct {
	underlying.Provider
	calls int
}

func (f *fakeImageProvider) GenImage(
	context.Context,
	*underlying.ImageRequest,
) (*underlying.ImageResult, error) {
	f.calls++
	return &underlying.ImageResult{
		Images: []*underlying.MediaContent{
			underlying.NewMediaContentFromData(underlying.MediaTypeImagePNG, []byte("image")),
		},
		Usage: &underlying.UsageContent{Total: 3},
	}, nil
}

type fakeMediaStore struct {
	underlying.MediaStore
	err error
}

func (f *fakeMediaStore) Save(
	_ context.Context,
	media *underlying.MediaContent,
	_ *underlying.MediaMeta,
) (*underlying.MediaContent, error) {
	return media, f.err
}

// imageRecorder records the calls it wraps and refuses them when err is set.
type imageRecorder struct {
	SummaryTagMiddleware
	name   string
	err    error
	events *[]string
}

func (r *imageRecorder) RunImage(
	next ImageRunFunc,
	ctx context.Context,
	request *underlying.ImageRequest,
) (*ImageOutput, error) {
	if r.err != nil {
		return nil, r.err
	}

	*r.events = append(*r.events, r.name+" before")
	output, err := next(ctx, request)
	if err != nil {
		*r.events = append(*r.events, r.name+" failed")
		return nil, err
	}

	*r.events = append(*r.events, r.name+" after")
	return output, nil
}

func newTestImageRunner(store *fakeMediaStore, middlewares ...Middleware) (*ImageRunner, *fakeImageProvider) {
	provider := &fakeImageProvider{}
	runner := &ImageRunner{logger: slog.Default(), underlying: provider, media: store}
	runner.entrypoint = compileImageChain(runner.generate, middlewares)
	return runner, provider
}

func TestImageMiddlewares(t *testing.T) {
	refused := errors.New("refused")
	request := &underlying.ImageRequest{Prompt: "a cat"}

	t.Run("wrap in order and skip the text ones", func(t *testing.T) {
		events := make([]string, 0)
		runner, _ := newTestImageRunner(
			&fakeMediaStore{},
			&imageRecorder{name: "outer", events: &events},
			NewSummaryTagMiddleware(),
			nil,
			&imageRecorder{name: "inner", events: &events},
		)

		output, err := runner.Generate(t.Context(), request)
		if err != nil || output.Usage.Total != 3 {
			t.Fatalf("unexpected output %+v, %v", output, err)
		}

		if want := []string{"outer before", "inner before", "inner after", "outer after"}; !slices.Equal(events, want) {
			t.Fatalf("events = %v, want %v", events, want)
		}
	})

	t.Run("refuse before the model is called", func(t *testing.T) {
		runner, provider := newTestImageRunner(&fakeMediaStore{}, &imageRecorder{err: refused})
		if _, err := runner.Generate(t.Context(), request); !errors.Is(err, refused) {
			t.Fatalf("err = %v, want %v", err, refused)
		}

		if provider.calls != 0 {
			t.Fatal("the model was called despite the refusal")
		}
	})

	t.Run("an image that is not saved is a failure", func(t *testing.T) {
		events := make([]string, 0)
		runner, _ := newTestImageRunner(
			&fakeMediaStore{err: errors.New("no space")},
			&imageRecorder{name: "metering", events: &events},
		)
		if _, err := runner.Generate(t.Context(), request); err == nil {
			t.Fatal("expected the save error")
		}

		if want := []string{"metering before", "metering failed"}; !slices.Equal(events, want) {
			t.Fatalf("events = %v, want %v", events, want)
		}
	})
}
