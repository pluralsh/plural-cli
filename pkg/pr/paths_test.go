package pr_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/pluralsh/plural-cli/pkg/pr"
)

func TestApplyContainsReads(t *testing.T) {
	cases := []struct {
		name     string
		source   string
		external bool
		context  map[string]interface{}
		allowed  bool
	}{
		{name: "file in the checkout", source: "file", allowed: true},
		{name: "absolute path in the checkout", source: "{{ context.checkout }}/file", allowed: true},
		{name: "symlink within the checkout", source: "inner-link", allowed: true},
		{name: "external template", source: "file", external: true, allowed: true},
		{name: "external template directory", source: ".", external: true, allowed: true},
		{name: "absolute path", source: "{{ context.outside }}/file"},
		{name: "procfs", source: "/proc/self/environ"},
		{name: "relative traversal", source: "../outside/file"},
		{name: "external traversal", source: "../outside/file", external: true},
		{name: "traversal from the context", source: "{{ context.path }}", context: map[string]interface{}{"path": "../outside/file"}},
		{name: "symlinked file", source: "file-link"},
		{name: "symlinked directory", source: "dir-link"},
		{name: "symlink in a directory", source: "nested"},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			root := t.TempDir()
			checkout, external, outside := filepath.Join(root, "checkout"), filepath.Join(root, "external"), filepath.Join(root, "outside")
			for _, dir := range []string{checkout, external, outside, filepath.Join(checkout, "nested")} {
				require.NoError(t, os.MkdirAll(dir, 0755))
				require.NoError(t, os.WriteFile(filepath.Join(dir, "file"), []byte(filepath.Base(dir)), 0644))
			}
			require.NoError(t, os.Symlink("file", filepath.Join(checkout, "inner-link")))
			require.NoError(t, os.Symlink(filepath.Join(outside, "file"), filepath.Join(checkout, "file-link")))
			require.NoError(t, os.Symlink(outside, filepath.Join(checkout, "dir-link")))
			require.NoError(t, os.Symlink(filepath.Join(outside, "file"), filepath.Join(checkout, "nested", "link")))
			t.Chdir(checkout)

			context := map[string]interface{}{"outside": outside, "checkout": checkout}
			for k, v := range c.context {
				context[k] = v
			}

			err := pr.Apply(&pr.PrTemplate{
				Context: context,
				Spec: pr.PrTemplateSpec{Creates: &pr.CreateSpec{
					ExternalDir: external,
					Templates:   []*pr.CreateTemplate{{Source: c.source, Destination: "out", External: c.external}},
				}},
			})

			if c.allowed {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, "outside of the directories")
		})
	}
}

func TestLuaCannotChangeReadableDirectories(t *testing.T) {
	cases := []struct {
		name     string
		creates  *pr.CreateSpec
		template string
	}{
		{name: "with creates in the spec", creates: &pr.CreateSpec{}, template: `{source = "file", destination = "out", external = true}`},
		{name: "without creates in the spec", template: `{source = "file", destination = "out", external = true}`},
		{name: "without an external source", creates: &pr.CreateSpec{}, template: `{source = context.outside .. "/file", destination = "out"}`},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			root := t.TempDir()
			checkout, external, outside := filepath.Join(root, "checkout"), filepath.Join(root, "external"), filepath.Join(root, "outside")
			for _, dir := range []string{checkout, external, outside} {
				require.NoError(t, os.MkdirAll(dir, 0755))
			}
			require.NoError(t, os.WriteFile(filepath.Join(outside, "file"), []byte("outside"), 0644))
			t.Chdir(checkout)

			if c.creates != nil {
				c.creates.ExternalDir = external
			}

			err := pr.Apply(&pr.PrTemplate{
				Context: map[string]interface{}{"outside": outside},
				Spec: pr.PrTemplateSpec{
					Creates: c.creates,
					Lua: &pr.LuaSpec{
						ExternalDir: external,
						Script: `
							prAutomation["creates"] = {externalDir = context.outside, ExternalDir = context.outside, templates = {` + c.template + `}}
							prAutomation["lua"] = {externalDir = context.outside}
						`,
					},
				},
			})

			require.Error(t, err)
			require.NoFileExists(t, filepath.Join(checkout, "out"))
		})
	}
}

func TestLuaReadsStayInTheCheckout(t *testing.T) {
	cases := []struct {
		path    string
		allowed bool
	}{
		{path: "file", allowed: true},
		{path: "inner-link", allowed: true},
		{path: "file-link"},
		{path: "dir-link/file"},
		{path: "../checkout-sibling/file"},
	}

	for _, c := range cases {
		t.Run(c.path, func(t *testing.T) {
			root := t.TempDir()
			checkout, outside := filepath.Join(root, "checkout"), filepath.Join(root, "checkout-sibling")
			for _, dir := range []string{checkout, outside} {
				require.NoError(t, os.MkdirAll(dir, 0755))
				require.NoError(t, os.WriteFile(filepath.Join(dir, "file"), []byte(filepath.Base(dir)), 0644))
			}
			require.NoError(t, os.WriteFile(filepath.Join(checkout, "template"), []byte("{{ context.content }}"), 0644))
			require.NoError(t, os.Symlink("file", filepath.Join(checkout, "inner-link")))
			require.NoError(t, os.Symlink(filepath.Join(outside, "file"), filepath.Join(checkout, "file-link")))
			require.NoError(t, os.Symlink(outside, filepath.Join(checkout, "dir-link")))
			t.Chdir(checkout)

			require.NoError(t, pr.Apply(&pr.PrTemplate{
				Context: map[string]interface{}{"path": c.path},
				Spec: pr.PrTemplateSpec{
					Lua:     &pr.LuaSpec{Script: `context["content"] = require("fs").read(context.path) or "denied"`},
					Creates: &pr.CreateSpec{Templates: []*pr.CreateTemplate{{Source: "template", Destination: "out"}}},
				},
			}))

			out, err := os.ReadFile(filepath.Join(checkout, "out"))
			require.NoError(t, err)
			if c.allowed {
				require.Equal(t, "checkout", string(out))
				return
			}
			require.Equal(t, "denied", string(out))
		})
	}
}
