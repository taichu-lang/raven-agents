package agent

import (
	"embed"
	"fmt"

	"github.com/taichu-lang/raven-agents/generative/underlying"
)

//go:embed prompts
var promptDir embed.FS

var prompts map[string]string

func init() {
	prompts = make(map[string]string)
	keys := []string{
		ToolNameSkill,
		ToolNameExec,
		ToolNameQuestion,
		ToolNameWebFetch,
		ToolNameWebSearch,
		ToolNameImageGeneration,
		underlying.ToolSearchToolName,
	}
	for _, key := range keys {
		md, err := promptDir.ReadFile(fmt.Sprintf("prompts/%s.md", key))
		if err != nil {
			panic(err)
		}

		prompts[key] = string(md)
	}
}
