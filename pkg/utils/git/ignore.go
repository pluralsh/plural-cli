package git

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
)

// AppendGitIgnore creates or appends to an existing '.gitignore' file.
func AppendGitIgnore(dir string, entries []string) (err error) {
	filePath := filepath.Join(dir, ".gitignore")

	if err = os.MkdirAll(dir, 0755); err != nil {
		return err
	}

	f, err := os.OpenFile(filePath, os.O_RDWR|os.O_CREATE|os.O_APPEND, 0644)
	if err != nil {
		return err
	}

	defer func() {
		if closeErr := f.Close(); err == nil {
			err = closeErr
		}
	}()

	info, err := f.Stat()
	if err != nil {
		return err
	}
	separator := ""
	if info.Size() > 0 {
		var last [1]byte
		if _, err := f.ReadAt(last[:], info.Size()-1); err != nil {
			return err
		}
		if last[0] != '\n' {
			separator = "\n"
		}
	}
	scanner := bufio.NewScanner(f)
	set := make(map[string]struct{})
	for scanner.Scan() {
		set[scanner.Text()] = struct{}{}
	}
	if err := scanner.Err(); err != nil {
		return err
	}

	for _, entry := range entries {
		if _, exists := set[entry]; exists {
			continue
		}

		if _, err = fmt.Fprintf(f, "%s%s\n", separator, entry); err != nil {
			return err
		}
		separator = ""
		set[entry] = struct{}{}
	}

	return err
}
