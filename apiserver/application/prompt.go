package application

import (
	"bytes"
	"html/template"
)

const selectionPrompt = `{{range .Selections}}<selection>{{.}}</selection>{{end}}
{{.UserInput}}
`

type PromptTemplate struct {
	title     *template.Template
	selection *template.Template
}

func NewPromptTemplate(titlePrompt string) *PromptTemplate {
	title, err := template.New("title").Parse(titlePrompt)
	if err != nil {
		panic(err)
	}

	selection, err := template.New("selection").Parse(selectionPrompt)
	if err != nil {
		panic(err)
	}

	return &PromptTemplate{
		title:     title,
		selection: selection,
	}
}

func (t *PromptTemplate) RenderTitle(user string) (string, error) {
	var prompt bytes.Buffer
	if err := t.title.Execute(&prompt, map[string]interface{}{
		"UserInput": user,
	}); err != nil {
		return "", err
	}

	return prompt.String(), nil
}

func (t *PromptTemplate) RenderSelection(user string, selections []string) (string, error) {
	var prompt bytes.Buffer
	if err := t.selection.Execute(&prompt, map[string]interface{}{
		"UserInput":  user,
		"Selections": selections,
	}); err != nil {
		return "", err
	}

	return prompt.String(), nil
}
