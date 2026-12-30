package npm

import (
	"cmp"
	"slices"
	"strings"

	"golang.org/x/mod/semver"
)

func validVersionNumber(version string) bool {
	return semver.Canonical("v"+version)+semver.Build("v"+version) == "v"+version
}

// highestVersion is the highest release of versions, or the highest pre-release when they hold no release.
func highestVersion(versions []string) string {
	return slices.MaxFunc(versions, func(a, b string) int {
		return cmp.Or(
			cmp.Compare(versionRank(a), versionRank(b)),
			semver.Compare("v"+a, "v"+b),
			strings.Compare(a, b),
		)
	})
}

func versionRank(version string) int {
	switch {
	case !validVersionNumber(version):
		return 0
	case semver.Prerelease("v"+version) != "":
		return 1
	default:
		return 2
	}
}
