package skill

import (
	"strings"
	"testing"
)

func TestVersion(t *testing.T) {
	for _, value := range []string{"", "1", "1.2", "v1.2.0", "1.2.0-rc.1", "01.2.0", "1.2.0/..", "9999999999.0.0"} {
		if _, err := ParseVersion(value); err == nil {
			t.Errorf("%q is accepted", value)
		}
	}

	older, _ := ParseVersion("1.9.0")
	newer, _ := ParseVersion("1.10.0")
	if older.Compare(newer) >= 0 || newer.Compare(older) <= 0 || older.Compare(older) != 0 {
		t.Fatal("the versions are not compared by number")
	}
}

func TestDeclaredVersion(t *testing.T) {
	for header, want := range map[string]string{
		"version: 1.2.3":                         "1.2.3",
		"metadata:\n  version: \"1.0\"":          "1.0.0",
		"metadata:\n  version: 2":                "2.0.0",
		"metadata:\n  version: v1.2.3":           "1.2.3",
		"metadata: {author: x}":                  "",
		"metadata: text":                         "",
		"version: latest":                        "",
		"version: 1.2.3-beta":                    "",
		"hooks:\n  Stop: [{type: command}]":      "",
		"version: 3.0.0\nmetadata: {version: 1}": "3.0.0",
	} {
		manifest, err := ParseManifest([]byte("---\nname: x\ndescription: x\n" + header + "\n---\n"))
		if err != nil {
			t.Errorf("%q: %v", header, err)
			continue
		}

		if manifest.Version != want || manifest.HasHooks != strings.HasPrefix(header, "hooks") {
			t.Errorf("%q: version %q, hooks %t", header, manifest.Version, manifest.HasHooks)
		}
	}
}
