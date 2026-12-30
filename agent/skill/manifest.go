package skill

import (
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/goccy/go-yaml"
)

// maxNameLength is the size of the name column of the skill tables.
const maxNameLength = 64

var namePattern = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

// Dependency is another skill a skill needs to work.
type Dependency struct {
	Name string `json:"name" yaml:"name"`

	// MinVersion is the oldest version that works, empty for any.
	MinVersion string `json:"min_version,omitzero" yaml:"min_version"`
}

// Requirements are what a skill needs from where it runs.
type Requirements struct {
	// Tools are the names of the agent tools the skill uses. A skill can only run where all of them are offered.
	Tools []string `json:"tools" yaml:"tools"`

	// Permissions and Runtimes are told to the user before an install; nothing enforces or installs them.
	Permissions []string `json:"permissions" yaml:"permissions"`
	Runtimes    []string `json:"runtimes" yaml:"runtimes"`

	Skills []Dependency `json:"skills" yaml:"skills"`
}

// Validate checks the dependencies of the skill called name.
func (r *Requirements) Validate(name string) error {
	seen := make(map[string]struct{}, len(r.Skills))
	for _, dependency := range r.Skills {
		if err := ValidateName(dependency.Name); err != nil {
			return fmt.Errorf("dependency: %w", err)
		}

		if dependency.Name == name {
			return errors.New("a skill cannot depend on itself")
		}

		if _, ok := seen[dependency.Name]; ok {
			return fmt.Errorf("dependency %q is declared twice", dependency.Name)
		}
		seen[dependency.Name] = struct{}{}

		if dependency.MinVersion != "" {
			if _, err := ParseVersion(dependency.MinVersion); err != nil {
				return fmt.Errorf("dependency %q: %w", dependency.Name, err)
			}
		}
	}

	return nil
}

// Manifest is a parsed SKILL.md.
type Manifest struct {
	Name        string
	Description string

	// Version is what the frontmatter declares, completed to major.minor.patch. It is empty when there is none,
	// as it is optional, or when it is not a version.
	Version string

	// HasHooks tells that the skill declares hooks: commands the agent should run at given moments, ex: before
	// it finishes. They are ignored for now, see the package hook.
	HasHooks bool

	// AllowedTools is the allowed-tools field of the common skill format, in the names the author used.
	AllowedTools []string
	Requires     Requirements

	// Instructions is the body, with the frontmatter stripped.
	Instructions string
}

// ParseManifest parses the SKILL.md of a skill to publish. Unlike a Loader, which makes do with what a local
// directory holds, it requires a valid name and a description.
func ParseManifest(data []byte) (*Manifest, error) {
	header, body, ok := splitFrontmatter(string(data))
	if !ok {
		return nil, fmt.Errorf("%s has no frontmatter", ManifestName)
	}

	var meta frontmatter
	if err := yaml.Unmarshal([]byte(header), &meta); err != nil {
		return nil, fmt.Errorf("invalid frontmatter in %s: %w", ManifestName, err)
	}

	if err := ValidateName(meta.Name); err != nil {
		return nil, err
	}

	if strings.TrimSpace(meta.Description) == "" {
		return nil, fmt.Errorf("%s declares no description", ManifestName)
	}

	tools, err := parseAllowedTools(meta.AllowedTools)
	if err != nil {
		return nil, err
	}

	if err := meta.Requires.Validate(meta.Name); err != nil {
		return nil, err
	}

	return &Manifest{
		Name:         meta.Name,
		Description:  strings.TrimSpace(meta.Description),
		Version:      declaredVersion(&meta),
		HasHooks:     meta.Hooks != nil,
		AllowedTools: tools,
		Requires:     meta.Requires,
		Instructions: strings.TrimSpace(body),
	}, nil
}

// declaredVersion reads the version field, or the one of the metadata, where the common skill format has it.
func declaredVersion(meta *frontmatter) string {
	declared := meta.Version
	if metadata, ok := meta.Metadata.(map[string]any); ok && declared == "" && metadata["version"] != nil {
		declared = fmt.Sprint(metadata["version"])
	}

	// "1.0" is common.
	declared = strings.TrimPrefix(strings.TrimSpace(declared), "v")
	for range 2 {
		if declared != "" && strings.Count(declared, ".") < 2 {
			declared += ".0"
		}
	}

	version, err := ParseVersion(declared)
	if err != nil {
		return ""
	}

	return version.String()
}

// ValidateName checks the name of a published skill, which is also the name of its directory.
func ValidateName(name string) error {
	if len(name) > maxNameLength || !namePattern.MatchString(name) {
		return fmt.Errorf(
			"invalid skill name %q: use lower case letters, digits and single hyphens, at most %d",
			name, maxNameLength,
		)
	}

	return nil
}

// parseAllowedTools reads the allowed-tools field: a yaml list, or a string of names separated by spaces or
// commas. A name may carry a pattern, ex: "Bash(git add:*)", which is dropped.
func parseAllowedTools(value any) ([]string, error) {
	var tools []string
	switch value := value.(type) {
	case nil:
		return nil, nil
	case string:
		// The separators inside of a pattern do not split it.
		depth := 0
		tools = strings.FieldsFunc(value, func(r rune) bool {
			switch r {
			case '(':
				depth++
			case ')':
				depth--
			}

			return depth == 0 && (r == ' ' || r == ',' || r == '\n' || r == '\t')
		})
	case []any:
		for _, item := range value {
			name, ok := item.(string)
			if !ok {
				return nil, errors.New("allowed-tools must hold tool names")
			}

			tools = append(tools, name)
		}
	default:
		return nil, errors.New("allowed-tools must be a string or a list")
	}

	names := make([]string, 0, len(tools))
	for _, tool := range tools {
		name, _, _ := strings.Cut(tool, "(")
		if name = strings.TrimSpace(name); name != "" {
			names = append(names, name)
		}
	}

	return names, nil
}
