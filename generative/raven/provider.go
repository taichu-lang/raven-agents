package raven

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"

	"github.com/taichu-lang/raven-agents/agent/util"
	"github.com/taichu-lang/raven-agents/generative/underlying"
)

// generationsPath is the resource path of the generation api under the base url, for all the modalities.
const generationsPath = "/v1/generations"

// maxErrorBody bounds what is read of the body of an error response.
const maxErrorBody = 4096

// Provider implements underlying.Provider with the generation api of a server. ApiKey is the token of the user
// on that server. The media library references are sent as they are, for the server to resolve.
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
		logger:  slog.With("provider", "raven"),
	}
}

func (p *Provider) modelID() string {
	if p.options.Alias != "" {
		return p.options.Alias
	}

	return p.options.Catalog.ID
}

// endpoint returns the url of the api. The query of the base url is kept, ex: the provider_id of a custom
// provider of the user in https://server.example/api?provider_id=12.
func (p *Provider) endpoint() (string, error) {
	base, err := url.Parse(p.options.BaseURL)
	if err != nil {
		return "", fmt.Errorf("raven: base url: %w", err)
	}

	return base.JoinPath(generationsPath).String(), nil
}

func (p *Provider) Generate(ctx context.Context, input *underlying.GenerateRequest) underlying.ResponseStream {
	return func(yield func(*underlying.ResponseChunk, error) bool) {
		// A copy, as the request belongs to the caller.
		request := *input
		request.Model = p.modelID()
		if request.Instructions == "" {
			request.Instructions = p.options.Instructions
		}

		// The image models do not stream.
		if p.options.Catalog.Kind() == underlying.ModelKindImage {
			request.Stream = false
		}

		if err := p.generate(ctx, &request, yield); err != nil {
			p.logger.Error("generation failed", "model", request.Model, "err", err)
			yield(nil, err)
		}
	}
}

// generate yields the chunks of the generation and returns the error it failed with. After yield returned false
// it returns nil, as nothing may be yielded anymore.
func (p *Provider) generate(
	ctx context.Context,
	request *underlying.GenerateRequest,
	yield func(*underlying.ResponseChunk, error) bool,
) error {
	response, err := p.post(ctx, request)
	if err != nil {
		return err
	}
	defer response.Body.Close()

	if request.Stream {
		return readStream(response.Body, yield)
	}

	var decoded GenerateResponse
	if err := json.NewDecoder(response.Body).Decode(&decoded); err != nil {
		return fmt.Errorf("raven: decode response: %w", err)
	}

	chunks, err := decoded.chunks()
	if err != nil {
		return fmt.Errorf("raven: %w", err)
	}

	for _, chunk := range chunks {
		if !yield(chunk, nil) {
			return nil
		}
	}

	return nil
}

// post sends the request and returns the response, whose status is ok; the caller closes its body.
func (p *Provider) post(ctx context.Context, input *underlying.GenerateRequest) (*http.Response, error) {
	endpoint, err := p.endpoint()
	if err != nil {
		return nil, err
	}

	body, err := json.Marshal(input)
	if err != nil {
		return nil, fmt.Errorf("raven: encode request: %w", err)
	}

	p.logger.Debug("request of generation", "input", input)

	request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}

	accept := "application/json"
	if input.Stream {
		accept = "text/event-stream"
	}

	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+p.options.ApiKey)
	request.Header.Set("Accept", accept)

	response, err := p.client.Do(request)
	if err != nil {
		return nil, fmt.Errorf("raven: %w", err)
	}

	if response.StatusCode != http.StatusOK {
		defer response.Body.Close()
		detail, _ := io.ReadAll(io.LimitReader(response.Body, maxErrorBody))
		return nil, fmt.Errorf("raven: status %d: %s", response.StatusCode, errorMessage(detail))
	}

	return response, nil
}

// errorMessage returns the message of an error response of the server, the body itself when it has none, ex: it
// comes from a proxy in between.
func errorMessage(body []byte) string {
	var decoded struct {
		Message string `json:"message"`
	}
	if err := json.Unmarshal(body, &decoded); err == nil && decoded.Message != "" {
		return decoded.Message
	}

	return string(bytes.TrimSpace(body))
}

// readStream yields the chunks of the server-sent events of a generation until it is done, and returns the
// error
// it failed with, or nil once yield returned false.
func readStream(body io.Reader, yield func(*underlying.ResponseChunk, error) bool) error {
	// Not a bufio.Scanner, which bounds the lines: a final chunk carries the whole message in one.
	reader := bufio.NewReader(body)
	finished := false
	for {
		name, data, err := readEvent(reader)
		if errors.Is(err, io.EOF) {
			return errors.New("raven: the stream was interrupted")
		}

		if err != nil {
			return fmt.Errorf("raven: read stream: %w", err)
		}

		switch name {
		case EventDone:
			if !finished {
				return fmt.Errorf("raven: %w", ErrNoMessage)
			}

			return nil

		case EventError:
			return fmt.Errorf("raven: %s", errorMessage(data))

		case EventChunk:
			chunk := &underlying.ResponseChunk{}
			if err := json.Unmarshal(data, chunk); err != nil {
				return fmt.Errorf("raven: decode chunk: %w", err)
			}

			finished = finished || chunk.Type == underlying.ResponseChunkTypeFinal
			if !yield(chunk, nil) {
				return nil
			}
		}
	}
}

// readEvent reads the next server-sent event. An event cut by the end of the stream is dropped, as io.EOF.
func readEvent(reader *bufio.Reader) (string, []byte, error) {
	var name string
	var data []byte
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return "", nil, err
		}

		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			// Blank lines without an event before are left out, ex: after a comment.
			if name == "" && data == nil {
				continue
			}

			return name, data, nil
		}

		field, value, _ := strings.Cut(line, ":")
		value = strings.TrimPrefix(value, " ")
		switch field {
		case "event":
			name = value
		case "data":
			if data != nil {
				data = append(data, '\n')
			}
			data = append(data, value...)
		}
	}
}
