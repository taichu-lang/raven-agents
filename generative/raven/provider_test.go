package raven

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/taichu-lang/raven-agents/generative/underlying"
)

const (
	usageChunk = "event:chunk\ndata:{\"role\":\"assistant\",\"type\":\"usage\"," +
		"\"contents\":[{\"type\":\"usage\",\"total\":7}]}\n\n"
	finalChunk = "event:chunk\ndata:{\"id\":\"m1\",\"role\":\"assistant\",\"type\":\"final\"," +
		"\"contents\":[{\"type\":\"text\",\"text\":\"hi\"}],\"finish_reason\":\"done\"}\n\n"
	doneEvent = "event:done\ndata:{}\n\n"
)

// received is what the server got of a generation.
type received struct {
	path, query, authorization string
	request                    underlying.GenerateRequest
}

// newTestProvider returns a provider of a model of the kind, calling a server that answers with status and
// body.
func newTestProvider(t *testing.T, kind string, status int, body string) (*Provider, *received) {
	t.Helper()
	got := &received{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got.path, got.query, got.authorization = r.URL.Path, r.URL.RawQuery, r.Header.Get("Authorization")
		if err := json.NewDecoder(r.Body).Decode(&got.request); err != nil {
			t.Error(err)
		}

		w.WriteHeader(status)
		fmt.Fprint(w, body)
	}))
	t.Cleanup(server.Close)

	return NewProvider(&underlying.ProviderOptions{
		ApiKey:       "token",
		BaseURL:      server.URL + "/api?provider_id=12",
		Instructions: "be brief",
		Catalog: &underlying.Catalog{
			ID: "model-a", Modalities: underlying.Modalities{Output: []string{kind}},
		},
	}), got
}

func userRequest(stream bool, contents ...underlying.MessageContent) *underlying.GenerateRequest {
	return &underlying.GenerateRequest{
		Stream:   stream,
		Messages: []*underlying.Message{underlying.NewMessage(underlying.RoleUser, contents)},
	}
}

func drain(stream underlying.ResponseStream) ([]*underlying.ResponseChunk, error) {
	chunks := make([]*underlying.ResponseChunk, 0)
	for chunk, err := range stream {
		if err != nil {
			return chunks, err
		}
		chunks = append(chunks, chunk)
	}

	return chunks, nil
}

func assertUsageThenFinal(t *testing.T, chunks []*underlying.ResponseChunk) *underlying.ResponseChunk {
	t.Helper()
	if len(chunks) != 2 || chunks[0].Type != underlying.ResponseChunkTypeUsage ||
		chunks[1].Type != underlying.ResponseChunkTypeFinal {
		t.Fatalf("chunks = %+v, want the usage then the final one", chunks)
	}

	if usage, ok := chunks[0].Contents[0].(*underlying.UsageContent); !ok || usage.Total != 7 {
		t.Errorf("usage = %+v", chunks[0].Contents[0])
	}

	if chunks[1].ID != "m1" || chunks[1].FinishReason != underlying.FinishReasonDone {
		t.Errorf("final = %+v", chunks[1])
	}

	return chunks[1]
}

func TestGenerateStream(t *testing.T) {
	provider, got := newTestProvider(t, "text", http.StatusOK, ": ping\n\n"+usageChunk+finalChunk+doneEvent)
	input := userRequest(true, underlying.NewTextContent("hello"))
	chunks, err := drain(provider.Generate(t.Context(), input))
	if err != nil {
		t.Fatal(err)
	}

	if final := assertUsageThenFinal(t, chunks); final.Contents.CollectText() != "hi" {
		t.Errorf("text = %q", final.Contents.CollectText())
	}

	if got.path != "/api/v1/generations" || got.query != "provider_id=12" ||
		got.authorization != "Bearer token" {
		t.Errorf("received = %+v", got)
	}

	request := got.request
	if request.Model != "model-a" || request.Instructions != "be brief" || !request.Stream ||
		request.Messages[0].Contents.CollectText() != "hello" {
		t.Errorf("request = %+v", request)
	}

	if input.Model != "" || input.Instructions != "" {
		t.Errorf("the request of the caller was changed: %+v", input)
	}
}

func TestGenerateStreamFails(t *testing.T) {
	tests := []struct {
		name string
		body string
		want string
	}{
		{"error event", "event:error\ndata:{\"message\":\"quota\"}\n\n", "quota"},
		{"interrupted", usageChunk + finalChunk, "interrupted"},
		{"interrupted in an event", usageChunk + "event:done\n", "interrupted"},
		{"done without a message", usageChunk + doneEvent, ErrNoMessage.Error()},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			provider, _ := newTestProvider(t, "text", http.StatusOK, test.body)
			_, err := drain(provider.Generate(
				t.Context(), userRequest(true, underlying.NewTextContent("hello"))))
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Errorf("err = %v, want %q", err, test.want)
			}
		})
	}
}

// Leaving the stream early must not yield again, which would panic.
func TestGenerateStreamLeftEarly(t *testing.T) {
	provider, _ := newTestProvider(t, "text", http.StatusOK, usageChunk+finalChunk)
	for range provider.Generate(t.Context(), userRequest(true, underlying.NewTextContent("hello"))) {
		break
	}
}

// The references of an image request go as they are, and so do the ones of the images that come back.
func TestGenerateImage(t *testing.T) {
	provider, got := newTestProvider(t, "image", http.StatusOK, `{
		"message":{"id":"m1","role":"assistant","contents":[
			{"type":"media","media_type":"image/png","uri":"raven-file://out"}]},
		"usage":{"type":"usage","total":7},"finish_reason":"done"}`)

	mask := underlying.NewMediaReference("mask", underlying.MediaTypeImagePNG, "")
	mask.Metadata = &underlying.MediaMetadata{ReferenceType: underlying.MediaReferenceMask}
	chunks, err := drain(provider.Generate(t.Context(), userRequest(
		true,
		underlying.NewTextContent("a cat"),
		underlying.NewMediaReference("src", underlying.MediaTypeImagePNG, ""),
		mask,
	)))
	if err != nil {
		t.Fatal(err)
	}

	final := assertUsageThenFinal(t, chunks)
	if image, ok := final.Contents[0].(*underlying.MediaContent); !ok || image.URI != "raven-file://out" {
		t.Errorf("image = %+v", final.Contents[0])
	}

	sources, sent := got.request.Images()
	if got.request.Stream || len(sources) != 1 || sources[0].URI != "raven-file://src" ||
		sent == nil || sent.URI != "raven-file://mask" {
		t.Errorf("request = %+v", got.request)
	}
}

func TestGenerateRefused(t *testing.T) {
	bodies := map[string]string{
		"server": `{"code":1,"message":"model is required"}`,
		"proxy":  "model is required\n",
	}
	for name, body := range bodies {
		t.Run(name, func(t *testing.T) {
			provider, _ := newTestProvider(t, "text", http.StatusBadRequest, body)
			_, err := drain(provider.Generate(
				t.Context(), userRequest(true, underlying.NewTextContent("hello"))))
			if err == nil || err.Error() != "raven: status 400: model is required" {
				t.Errorf("err = %v", err)
			}
		})
	}
}
