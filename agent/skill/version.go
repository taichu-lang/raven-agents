package skill

import (
	"cmp"
	"fmt"
	"regexp"
	"strconv"
)

// versionPattern takes a release only: a pre-release (ex: 1.2.0-rc.1) is not a version a skill is published as.
var versionPattern = regexp.MustCompile(`^(0|[1-9]\d{0,8})\.(0|[1-9]\d{0,8})\.(0|[1-9]\d{0,8})$`)

// Version is the semantic version of a published skill: major, minor and patch.
type Version [3]int

// ParseVersion parses a version such as "1.2.0".
func ParseVersion(value string) (Version, error) {
	match := versionPattern.FindStringSubmatch(value)
	if match == nil {
		return Version{}, fmt.Errorf("invalid version %q: use major.minor.patch, ex: 1.2.0", value)
	}

	var version Version
	for i := range version {
		// The pattern bounds the digits, so the number always fits.
		version[i], _ = strconv.Atoi(match[i+1])
	}

	return version, nil
}

// Compare returns a negative number when v is older than other, 0 when both are the same, positive otherwise.
func (v Version) Compare(other Version) int {
	return cmp.Or(cmp.Compare(v[0], other[0]), cmp.Compare(v[1], other[1]), cmp.Compare(v[2], other[2]))
}

func (v Version) String() string {
	return fmt.Sprintf("%d.%d.%d", v[0], v[1], v[2])
}
