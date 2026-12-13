package claude

import (
	"testing"

	"github.com/taichu-lang/raven-agents/generative/underlying"
)

func TestPDFContentBecomesDocumentBlock(t *testing.T) {
	pdf := underlying.NewMediaContentFromData(underlying.MediaTypePDF, []byte("%PDF")).WithName("report.pdf")
	block, ok, err := blockFrom(underlying.RoleUser, pdf)
	if err != nil || !ok || block.OfDocument == nil {
		t.Fatalf("the pdf did not become a document block: %+v, %v, %v", block, ok, err)
	}

	document := block.OfDocument
	if document.Source.OfBase64 == nil || document.Source.OfBase64.Data != "JVBERg==" {
		t.Fatalf("unexpected document source %+v", document.Source)
	}

	if document.Title.Value != "report.pdf" {
		t.Fatalf("the title is %q, want the file name", document.Title.Value)
	}

	// An unresolved markdown reference renders to nothing; the media middleware inlines it as text.
	markdown := underlying.NewMediaReference("med_md", underlying.MediaTypeMarkdown, "")
	if _, ok, err := blockFrom(underlying.RoleUser, markdown); ok || err != nil {
		t.Fatalf("a markdown reference rendered a block: %v, %v", ok, err)
	}
}
