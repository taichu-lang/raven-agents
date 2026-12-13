package application

import (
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
