package openai

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"

	"github.com/openai/openai-go/v3/packages/ssestream"
	"github.com/openai/openai-go/v3/responses"
	"github.com/taichu-lang/raven-agents/agent/util"
	"github.com/taichu-lang/raven-agents/generative/underlying"
)

// The resource paths used when the options do not set them.
const (
	defaultTextPath      = "/v1/responses"
	defaultImageGenPath  = "/v1/images/generations"
	defaultImageEditPath = "/v1/images/edits"
)

type Provider struct {
	client  *http.Client
	options *underlying.ProviderOptions
	logger  *slog.Logger
}

var _ underlying.Provider = (*Provider)(nil)

func NewProvider(options *underlying.ProviderOptions) *Provider {
	return &Provider{
		client:  util.StreamClient,
		options: options,
		logger:  slog.Default().With("llm", "openai"),
	}
}

func (p *Provider) modelID() string {
	if p.options.Alias != "" {
		return p.options.Alias
	}

	return p.options.Catalog.ID
}

// endpoint returns the url of the resource path under the base url. An empty path means the default one.
func (p *Provider) endpoint(path, defaultPath string) string {
	if path == "" {
		path = defaultPath
	}

	return strings.TrimRight(p.options.BaseURL, "/") + "/" + strings.TrimLeft(path, "/")
}

func (p *Provider) Generate(ctx context.Context, input *underlying.GenerateRequest) underlying.ResponseStream {
	if p.options.Catalog.Kind() == underlying.ModelKindImage {
		if input.GetTextResponseFormat() != nil {
			return errorStream(errors.New("openai: image model does not support text response format"))
		}

		return p.generateImage(ctx, input)
	}

	if input.GetImageResponseFormat() != nil {
		return errorStream(errors.New("openai: text model does not support image response format"))
	}

	return p.generateText(ctx, input)
}

func errorStream(err error) underlying.ResponseStream {
	return func(yield func(*underlying.ResponseChunk, error) bool) {
		yield(nil, err)
	}
}

func (p *Provider) generateText(
	ctx context.Context,
	input *underlying.GenerateRequest,
) underlying.ResponseStream {
	return func(yield func(*underlying.ResponseChunk, error) bool) {
		model := p.modelID()
		params := p.newResponsesParams(model, input)
		body, err := json.Marshal(params)
		if err != nil {
			p.logger.Error("invalid generation request", "err", err)
			yield(nil, err)
			return
		}

		p.logger.Debug("request body of generation", "model", model, "body", params)

		url := p.endpoint(p.options.TextPath, defaultTextPath)
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
		if err != nil {
			p.logger.Error("failed to create generation request", "err", err)
			yield(nil, err)
			return
		}

		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+p.options.ApiKey)
		if input.Stream {
			streaming := p.getStreaming(req)
			defer func() {
				streaming.Close()
			}()

			for streaming.Next() {
				event := streaming.Current()
				if failed, ok := event.AsAny().(responses.ResponseFailedEvent); ok {
					err := failureOf(&failed.Response)
					p.logger.Error("generation failed", "err", err)
					yield(nil, err)
					return
				}

				usage, chunk := streamEventToResponse(event)

				// Ensure that `usage` event comes before `final` event.
				if usage != nil && !yield(usage, nil) {
					return
				}

				// Discard some stream events.
				if chunk == nil {
					continue
				}

				if !yield(chunk, nil) {
					return
				}
			}

			if err := streaming.Err(); err != nil {
				yield(nil, err)
			}
		} else {
			response, err := p.get(req)
			if err != nil {
				p.logger.Error("failed to get generation response in non-stream mode", "err", err)
				yield(nil, err)
				return
			}

			// Ensure that `usage` event comes before `final` event, matching the streaming order.
			usage, final := responseToChunks(response)
			if usage != nil && !yield(usage, nil) {
				return
			}

			yield(final, nil)
		}
	}
}

func (p *Provider) get(req *http.Request) (*responses.Response, error) {
	resp, err := p.client.Do(req)
	if err != nil {
		return nil, err
	}

	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		p.logger.Error(
			"response of generation request is not ok",
			"status",
			resp.StatusCode,
			"err",
			string(body),
		)
		return nil, errors.New("unexpected status code")
	}

	var response responses.Response
	if err := json.NewDecoder(resp.Body).Decode(&response); err != nil {
		return nil, err
	}

	if response.Status == responses.ResponseStatusFailed {
		return nil, failureOf(&response)
	}

	return &response, nil
}

// failureOf returns the error of a response the model failed to generate.
func failureOf(response *responses.Response) error {
	return fmt.Errorf("openai: generation failed: %s: %s", response.Error.Code, response.Error.Message)
}

func (p *Provider) getStreaming(
	req *http.Request,
) *ssestream.Stream[responses.ResponseStreamEventUnion] {
	req.Header.Set("Accept", "text/event-stream")
	resp, err := p.client.Do(req)
	if err != nil {
		p.logger.Error("failed to send generation request", "err", err)
		return ssestream.NewStream[responses.ResponseStreamEventUnion](nil, err)
	}

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		p.logger.Error(
			"response of generation request is not ok",
			"status",
			resp.StatusCode,
			"err",
			string(body),
		)
		return ssestream.NewStream[responses.ResponseStreamEventUnion](nil, errors.New(string(body)))
	}

	return ssestream.NewStream[responses.ResponseStreamEventUnion](ssestream.NewDecoder(resp), err)
}

func (p *Provider) newResponsesParams(model string, input *underlying.GenerateRequest) *ResponsesParams {
	params := &ResponsesParams{
		Model:        model,
		Stream:       input.Stream,
		Instructions: p.options.Instructions,
		Input:        make(ResponsesInput, 0, len(input.Messages)),
	}

	for _, msg := range input.Messages {
		params.Input = append(params.Input, inputItemsFromMessage(msg)...)
	}

	if config := input.GenerationConfig; config != nil {
		params.MaxOutputTokens = config.MaxOutputTokens

		// TODO(Leo): ReasoningLevelNone maps onto the least effort the model lists, so a model that only turns
		// its thinking off by a toggle still thinks: each upstream of this api has a field of its own for it.
		if effort := p.options.Catalog.ReasoningEffort(config.ReasoningLevel); effort != "" {
			params.Reasoning = &ReasoningConfig{Effort: effort}
		}
	}

	format := input.GetTextResponseFormat()
	if format != nil {
		params.Text = &InputTextConfig{
			Format: &InputFormatJSONSchema{
				Type:   "json_schema",
				Schema: format.Schema,
				Name:   format.Name,
			},
		}
	}

	params.Tools = toolDefinitionsFromOptions(input.Tools)

	return params
}

// logMarshalers replace the bulky payloads of the request (base64 images and files, encrypted reasoning) with
// tags when logging it. A new input type carrying such a payload adds its marshaler here. Each marshaler
// encodes a local alias type: encoding the type itself would invoke the same marshaler again and recurse.
var logMarshalers = jsonv2.JoinMarshalers(
	// InputImage and InputFile are embedded in InputMessageContent, whose fields are inlined, so a marshaler
	// registered for them would never run: the redaction happens on the enclosing content instead.
	jsonv2.MarshalToFunc(func(enc *jsontext.Encoder, content *InputMessageContent) error {
		type alias InputMessageContent
		redacted := alias(*content)
		if content.InputImage != nil {
			redacted.InputImage = &InputImage{ImageURL: underlying.RedactDataURL(content.ImageURL)}
		}
		if content.InputFile != nil {
			redacted.InputFile = &InputFile{
				FileURL:  underlying.RedactDataURL(content.FileURL),
				FileData: underlying.RedactDataURL(content.FileData),
				Filename: content.Filename,
			}
		}
		return jsonv2.MarshalEncode(enc, redacted)
	}),
	jsonv2.MarshalToFunc(func(enc *jsontext.Encoder, reasoning *ReasoningItem) error {
		type alias ReasoningItem
		redacted := alias(*reasoning)
		if redacted.EncryptedContent != "" {
			redacted.EncryptedContent = underlying.LogTagEncryptedThinking
		}
		return jsonv2.MarshalEncode(enc, redacted)
	}),
)

// LogValue logs the request with bulky payloads replaced by tags.
func (p *ResponsesParams) LogValue() slog.Value {
	return underlying.LogValue(p, logMarshalers)
}
