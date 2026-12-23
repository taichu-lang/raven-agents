package agent

import (
	"testing"

	"github.com/taichu-lang/raven-agents/generative/underlying"
)

func TestWithoutMask(t *testing.T) {
	source := underlying.NewMediaReference("med_a", underlying.MediaTypeImagePNG, "")
	mask := underlying.NewMediaReference("med_mask", underlying.MediaTypeImagePNG, "")
	mask.Metadata = &underlying.MediaMetadata{ReferenceType: underlying.MediaReferenceMask}
	message := underlying.NewMessage(underlying.RoleUser, underlying.MessageContents{
		underlying.NewTextContent("a cat"), source, mask,
	})

	recorded := withoutMask(message)
	if len(message.Contents) != 3 {
		t.Fatalf("the request must keep its mask, got %+v", message.Contents)
	}

	// The media middleware replaces the references of the request in place.
	for i := range message.Contents {
		message.Contents[i] = nil
	}

	if recorded.ID != message.ID || recorded.Role != message.Role {
		t.Errorf("unexpected message %+v", recorded)
	}

	if len(recorded.Contents) != 2 || recorded.Contents.CollectText() != "a cat" || recorded.Contents[1] != source {
		t.Errorf("unexpected contents %+v", recorded.Contents)
	}
}
