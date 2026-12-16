package generative

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"github.com/taichu-lang/raven-agents/generative/underlying"
)

type Middleware interface {
	Run(
		next RunFunc,
		ctx context.Context,
		messages []*underlying.Message,
		options *underlying.GenOptions,
	) underlying.ResponseStream
}

// ImageRunFunc is the entrypoint of one image generation, from resolving the source images to saving the results.
type ImageRunFunc = func(ctx context.Context, request *underlying.ImageRequest) (*ImageOutput, error)

// ImageMiddleware is a Middleware that also wraps the image generations. The image runner skips the middlewares
// that do not implement it, as they only concern the text calls.
type ImageMiddleware interface {
	Middleware
	RunImage(next ImageRunFunc, ctx context.Context, request *underlying.ImageRequest) (*ImageOutput, error)
}

type middlewareRunner struct {
	Middleware
	next RunFunc
}

func (mr middlewareRunner) Run(
	ctx context.Context,
	messages []*underlying.Message,
	options *underlying.GenOptions,
) underlying.ResponseStream {
	next := func(ctx context.Context, messages []*underlying.Message, options *underlying.GenOptions) underlying.ResponseStream {
		return mr.next(ctx, messages, options)
	}

	return mr.Middleware.Run(next, ctx, messages, options)
}

// compileRunChain builds a chain of middlewares, where each middleware is applied in reverse order.
func compileRunChain(entry RunFunc, middlewares []Middleware) RunFunc {
	for _, m := range slices.Backward(middlewares) {
		if m == nil {
			continue
		}

		entry = middlewareRunner{Middleware: m, next: entry}.Run
	}

	return entry
}

// compileImageChain builds the chain of the middlewares that wrap image generations; the first one is the
// outermost, as in compileRunChain.
func compileImageChain(entry ImageRunFunc, middlewares []Middleware) ImageRunFunc {
	for _, m := range slices.Backward(middlewares) {
		wrapper, ok := m.(ImageMiddleware)
		if !ok {
			continue
		}

		next := entry
		entry = func(ctx context.Context, request *underlying.ImageRequest) (*ImageOutput, error) {
			return wrapper.RunImage(next, ctx, request)
		}
	}

	return entry
}

type LoggerMiddleware struct {
	logger *slog.Logger
}

func NewLoggerMiddleware(logger *slog.Logger) Middleware {
	return &LoggerMiddleware{
		logger: logger,
	}
}

func (lm *LoggerMiddleware) Run(
	next RunFunc,
	ctx context.Context,
	messages []*underlying.Message,
	options *underlying.GenOptions,
) underlying.ResponseStream {
	return func(yield func(*underlying.ResponseChunk, error) bool) {
		for chunk, err := range next(ctx, messages, options) {
			if err != nil {
				lm.logger.Error("error during generation", "err", err)
			} else {
				lm.logger.Debug("response chunk of generation", "chunk", chunk)
			}

			if !yield(chunk, err) {
				return
			}
		}
	}
}

// SummaryTagMiddleware re-tags the final chunk of a context compaction stream as ResponseChunkTypeSummary, so
// that the other middlewares on the shared chain (ex: metering) can attribute the call to compaction. It must
// run closest to the provider: the compactor appends it after the user middlewares, so the re-tagged chunks
// flow back through all of them.
type SummaryTagMiddleware struct {
}

func NewSummaryTagMiddleware() Middleware {
	return &SummaryTagMiddleware{}
}

func (s *SummaryTagMiddleware) Run(
	next RunFunc,
	ctx context.Context,
	messages []*underlying.Message,
	options *underlying.GenOptions,
) underlying.ResponseStream {
	return func(yield func(*underlying.ResponseChunk, error) bool) {
		for chunk, err := range next(ctx, messages, options) {
			if err == nil && chunk.Type == underlying.ResponseChunkTypeFinal {
				chunk = &underlying.ResponseChunk{
					Message:      chunk.Message,
					Type:         underlying.ResponseChunkTypeSummary,
					FinishReason: chunk.FinishReason,
				}
			}

			if !yield(chunk, err) {
				return
			}
		}
	}
}

type StructuredOutputMiddleware struct {
}

func NewStructuredOutputMiddleware() Middleware {
	return &StructuredOutputMiddleware{}
}

func (s *StructuredOutputMiddleware) Run(
	next RunFunc,
	ctx context.Context,
	messages []*underlying.Message,
	options *underlying.GenOptions,
) underlying.ResponseStream {
	return func(yield func(*underlying.ResponseChunk, error) bool) {
		for chunk, err := range next(ctx, messages, options) {
			// chunk might be nil if has error.
			if options != nil && options.OutputFormat != nil {
				if err == nil && chunk.Type == underlying.ResponseChunkTypeFinal {
					if formatErr := validateStructuredOutput(options.OutputFormat, chunk.Contents); formatErr != nil {
						err = fmt.Errorf("non structured output: %w", formatErr)
					}
				}
			}

			if !yield(chunk, err) {
				return
			}
		}
	}
}

func validateStructuredOutput(
	format *underlying.OutputFormatOption,
	contents underlying.MessageContents,
) error {
	var text strings.Builder
	for _, content := range contents {
		if tc, ok := content.(*underlying.TextContent); ok {
			text.WriteString(tc.Text)
		}
	}

	var instance any
	if err := json.Unmarshal([]byte(text.String()), &instance); err != nil {
		return fmt.Errorf("output is not valid json: %w", err)
	}

	resolved, err := format.Schema.Resolve(nil)
	if err != nil {
		return fmt.Errorf("resolve output schema: %w", err)
	}

	return resolved.Validate(instance)
}
