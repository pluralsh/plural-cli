package utils

import (
	"context"
	"sort"

	semverlib "github.com/Masterminds/semver/v3"
	"github.com/pluralsh/plural-cli/pkg/githubapi"
)

type Versions []*semverlib.Version

func (s Versions) Len() int {
	return len(s)
}

func (s Versions) Swap(i, j int) {
	s[i], s[j] = s[j], s[i]
}

func (s Versions) Less(i, j int) bool {
	return s[i].LessThan(s[j])
}

func CheckLatestVersion(currentVersion string) {
	client := &githubapi.Client{}
	releases, err := client.Releases(context.Background(), "pluralsh", "plural-cli")
	if err != nil {
		return
	}
	versions := make(Versions, 0, len(releases))
	for _, r := range releases {
		v, err := semverlib.NewVersion(r.TagName)
		if err != nil {
			return
		}
		versions = append(versions, v)
	}
	sort.Sort(sort.Reverse(versions))
	if len(versions) > 0 {
		lv := versions[0]
		cv, err := semverlib.NewVersion(currentVersion)
		if err != nil {
			return
		}

		if cv.Major() == lv.Major() && cv.Minor() == lv.Minor() && cv.Patch() >= lv.Patch() {
			return
		}

		Warn("** There is a new version of the Plural CLI, please upgrade it with your package manager **\n")
	}
}
