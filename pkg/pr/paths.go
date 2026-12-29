package pr

import (
	"fmt"
	"os"
	"path/filepath"
)

// readContained reads a file named by a pr template, which can only be within one of the given root directories once
// symlinks are resolved.  With no usable roots, nothing can be read.
func readContained(path string, roots ...string) ([]byte, os.FileMode, error) {
	resolved, err := resolvePath(path)
	if err != nil {
		return nil, 0, err
	}

	for _, root := range roots {
		if root == "" {
			continue
		}

		dir, err := resolvePath(root)
		if err != nil {
			return nil, 0, err
		}

		rel, err := filepath.Rel(dir, resolved)
		if err != nil || !filepath.IsLocal(rel) {
			continue
		}

		info, err := os.Stat(resolved)
		if err != nil {
			return nil, 0, err
		}

		data, err := os.ReadFile(resolved)
		return data, info.Mode(), err
	}

	return nil, 0, fmt.Errorf("path %q is outside of the directories this template can read from", path)
}

func resolvePath(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}

	return filepath.EvalSymlinks(abs)
}
