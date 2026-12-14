package main

import (
	"io/fs"
	"os"
	"path/filepath"

	"github.com/lattiq/consent/backend/content"
	"github.com/lattiq/consent/backend/internal/config"
)

// loadContent reads the shipped labels and message templates: from dir when given, else from
// the copy embedded in the binary.
func loadContent(dir string) (*config.Content, error) {
	if dir != "" {
		return config.LoadContent(dir)
	}
	tmp, err := os.MkdirTemp("", "consent-content-")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	err = fs.WalkDir(content.FS, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		target := filepath.Join(tmp, path)
		if d.IsDir() {
			return os.MkdirAll(target, 0o700)
		}
		data, err := fs.ReadFile(content.FS, path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, 0o600)
	})
	if err != nil {
		return nil, err
	}
	return config.LoadContent(tmp)
}
