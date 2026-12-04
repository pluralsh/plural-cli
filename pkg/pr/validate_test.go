package pr_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pluralsh/plural-cli/pkg/pr"
)

func TestApplyRejectsInvalidRegexes(t *testing.T) {
	cases := []struct {
		name    string
		updates *pr.UpdateSpec
		ctx     map[string]interface{}
		err     string
	}{
		{
			// the pattern a user's pull request automation failed on, as "unknown error" in console
			name: "an unbalanced regex replacement",
			updates: &pr.UpdateSpec{RegexReplacements: []pr.RegexReplacement{
				{Regex: `tag: (.*)`, Replacement: "tag: v2", File: "values.yaml"},
				{Regex: `(image: (.*)`, Replacement: "x", File: "values.yaml"},
			}},
			err: `updates.regexReplacements[1].regex "(image: (.*)" isn't a valid regular expression: missing closing )`,
		},
		{
			name:    "a templated regex replacement is checked as rendered",
			updates: &pr.UpdateSpec{RegexReplacements: []pr.RegexReplacement{{Regex: `{{ context.key }}: (.*`, Replacement: "x", File: "values.yaml"}}},
			ctx:     map[string]interface{}{"key": "image"},
			err:     `updates.regexReplacements[0].regex "image: (.*" isn't a valid regular expression: missing closing )`,
		},
		{
			name:    "file patterns",
			updates: &pr.UpdateSpec{Files: []string{`values[.yaml`}, MatchStrategy: "any", Regexes: []string{"a"}},
			err:     `updates.files[0] "values[.yaml" isn't a valid regular expression: missing closing ]`,
		},
		{
			name:    "PCRE-only syntax RE2 doesn't support",
			updates: &pr.UpdateSpec{Files: []string{`.*`}, MatchStrategy: "any", Regexes: []string{`image: (?=v)(.*)`}},
			err:     `updates.regexes[0] "image: (?=v)(.*)" isn't a valid regular expression: invalid or unsupported Perl syntax`,
		},
		{
			// it used to panic out of ReplaceAllFunc while recursing; it's caught up front now
			name:    "an invalid regex after the first in a recursive match",
			updates: &pr.UpdateSpec{Files: []string{`.*`}, MatchStrategy: "recursive", Regexes: []string{`image: (.*)`, `(v[0-9]`}},
			err:     `updates.regexes[1] "(v[0-9]" isn't a valid regular expression: missing closing )`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			wd, err := os.Getwd()
			require.NoError(t, err)
			require.NoError(t, os.Chdir(dir))
			t.Cleanup(func() { _ = os.Chdir(wd) })
			const values = "image: nginx\ntag: v1\n"
			require.NoError(t, os.WriteFile(filepath.Join(dir, "values.yaml"), []byte(values), 0o644))

			err = pr.Apply(&pr.PrTemplate{Context: tc.ctx, Spec: pr.PrTemplateSpec{Updates: tc.updates}})
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.err)

			// nothing is written when any regex is invalid, even one that would have been applied first
			data, err := os.ReadFile(filepath.Join(dir, "values.yaml"))
			require.NoError(t, err)
			assert.Equal(t, values, string(data))
		})
	}
}
