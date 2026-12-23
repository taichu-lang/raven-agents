package application

import (
	"encoding/json"
	"net/url"
	"strings"
	"testing"

	"github.com/taichu-lang/raven-agents/generative/underlying"
)

func TestDetectMediaType(t *testing.T) {
	png := []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\x0dIHDR")
	cases := []struct {
		name string
		data []byte
		file string
		want underlying.MediaType
		ok   bool
	}{
		{"png", png, "a.png", underlying.MediaTypeImagePNG, true},
		{"pdf", []byte("%PDF-1.7\n"), "a.pdf", underlying.MediaTypePDF, true},
		{"markdown", []byte("# Title\n\ntext"), "Notes.MD", underlying.MediaTypeMarkdown, true},
		{"markdown long extension", []byte("text"), "a.markdown", underlying.MediaTypeMarkdown, true},
		{"plain text", []byte("text"), "a.txt", "", false},
		{"binary named markdown", []byte{0x00, 0x01, 0xff, 0xfe}, "a.md", "", false},
	}

	for _, c := range cases {
		got, ok := detectMediaType(c.data, c.file)
		if got != c.want || ok != c.ok {
			t.Errorf("%s: got (%q, %v), want (%q, %v)", c.name, got, ok, c.want, c.ok)
		}
	}
}

func TestSanitizeMediaName(t *testing.T) {
	if got := sanitizeMediaName(`C:\docs\report.pdf`); got != "report.pdf" {
		t.Errorf("got %q, want the base name", got)
	}

	long := sanitizeMediaName(string(make([]rune, 300)) + "文.md")
	if len(long) > maxMediaNameLength {
		t.Errorf("the name is %d bytes, longer than the column", len(long))
	}
}

func TestMediaTypesOfKinds(t *testing.T) {
	got, err := mediaTypesOfKinds("image, text")
	want := []string{"image/png", "image/jpeg", "image/webp", "text/markdown"}
	if err != nil || strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("got (%v, %v), want %v", got, err, want)
	}

	if got, err := mediaTypesOfKinds(""); err != nil || len(got) != 0 {
		t.Fatalf("an empty filter got (%v, %v), want no media type", got, err)
	}

	if _, err := mediaTypesOfKinds("pdf,video"); err == nil {
		t.Fatal("an unknown kind was accepted")
	}
}

// marshalContents returns the contents of the message as a client receives them.
func marshalContents(t *testing.T, message *underlying.Message) []map[string]any {
	t.Helper()

	body, err := json.Marshal(message)
	if err != nil {
		t.Fatalf("marshal message: %v", err)
	}

	var decoded struct {
		Contents []map[string]any `json:"contents"`
	}
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatalf("unmarshal message: %v", err)
	}

	return decoded.Contents
}

// checkSignedMedia checks a presented reference: the uri is kept, and the url carries a valid signature.
func checkSignedMedia(t *testing.T, service *MediaService, media map[string]any, id string) {
	t.Helper()

	if media["type"] != "media" || media["uri"] != underlying.MediaURIScheme+id {
		t.Errorf("media %s: got type %v, uri %v", id, media["type"], media["uri"])
	}

	raw, _ := media["url"].(string)
	signed, err := url.Parse(raw)
	if err != nil || signed.Path != "/api/v1/media/"+id+"/content" {
		t.Fatalf("media %s: unexpected url %q", id, raw)
	}

	var expires int64
	if err := json.Unmarshal([]byte(signed.Query().Get("exp")), &expires); err != nil {
		t.Fatalf("media %s: invalid expiration in %q", id, raw)
	}

	if signed.Query().Get("sig") != service.sign(id, expires) {
		t.Errorf("media %s: invalid signature in %q", id, raw)
	}
}

func TestPresentMessage(t *testing.T) {
	service := &MediaService{signingKey: []byte("key")}
	const external = "https://example.com/a.png"

	result := underlying.NewToolResultContent("call_1", "generate_image", "done", true)
	result.Media = []*underlying.MediaContent{
		underlying.NewMediaReference("med_tool", underlying.MediaTypeImagePNG, "a dog"),
	}
	message := &underlying.Message{
		ID:   "msg_1",
		Role: underlying.RoleUser,
		Contents: underlying.MessageContents{
			underlying.NewTextContent("hello"),
			underlying.NewMediaReference("med_top", underlying.MediaTypeImagePNG, "a cat").WithName("cat.png"),
			underlying.NewMediaContentFromURI(underlying.MediaTypeImagePNG, external),
			result,
			underlying.NewToolResultContent("call_2", "echo", "text only", false),
		},
	}
	before, err := json.Marshal(message)
	if err != nil {
		t.Fatal(err)
	}

	presented := service.PresentMessage(message)
	if presented.ID != message.ID || presented.Role != message.Role {
		t.Errorf("got message (%q, %q)", presented.ID, presented.Role)
	}

	contents := marshalContents(t, presented)
	if len(contents) != len(message.Contents) {
		t.Fatalf("got %d contents, want %d", len(contents), len(message.Contents))
	}

	if contents[0]["type"] != "text" || contents[0]["text"] != "hello" {
		t.Errorf("unexpected text content %v", contents[0])
	}

	checkSignedMedia(t, service, contents[1], "med_top")
	if contents[1]["media_type"] != "image/png" || contents[1]["alt"] != "a cat" ||
		contents[1]["name"] != "cat.png" {
		t.Errorf("media fields are lost: %v", contents[1])
	}

	if _, ok := contents[2]["url"]; ok || contents[2]["uri"] != external {
		t.Errorf("external media must keep its uri and get no url: %v", contents[2])
	}

	tool := contents[3]
	if tool["type"] != "tool_result" || tool["tool_call_id"] != "call_1" || tool["name"] != "generate_image" ||
		tool["result"] != "done" || tool["is_error"] != true {
		t.Errorf("tool result fields are lost: %v", tool)
	}

	media, _ := tool["media"].([]any)
	if len(media) != 1 {
		t.Fatalf("got tool media %v, want one", tool["media"])
	}
	nested, _ := media[0].(map[string]any)
	checkSignedMedia(t, service, nested, "med_tool")

	if _, ok := contents[4]["media"]; ok {
		t.Errorf("a tool result without media must get none: %v", contents[4])
	}

	// The message belongs to the agent and the stored history: the url must not reach it.
	after, err := json.Marshal(message)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Errorf("the message was modified:\n got %s\nwant %s", after, before)
	}
}

func TestPresentMessageUnchanged(t *testing.T) {
	service := &MediaService{signingKey: []byte("key")}
	text := &underlying.Message{Contents: underlying.MessageContents{underlying.NewTextContent("hello")}}
	reference := &underlying.Message{Contents: underlying.MessageContents{
		underlying.NewMediaReference("med_1", underlying.MediaTypeImagePNG, ""),
	}}

	if got := service.PresentMessage(text); got != text {
		t.Error("a message without references must be returned as is")
	}

	if got := service.PresentMessage(nil); got != nil {
		t.Errorf("got %v for a nil message", got)
	}

	// The media library is not configured.
	var unavailable *MediaService
	if got := unavailable.PresentMessage(reference); got != reference {
		t.Error("a nil service must return the message as is")
	}
}
