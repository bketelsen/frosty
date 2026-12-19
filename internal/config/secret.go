package config

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// OpenSecret resolves relative names in systemd's credentials directory when set.
func OpenSecret(name string) (*os.File, error) {
	path := name
	if dir := os.Getenv("CREDENTIALS_DIRECTORY"); dir != "" && !filepath.IsAbs(name) {
		if !filepath.IsLocal(name) {
			return nil, fmt.Errorf("invalid credential path %q", name)
		}
		path = filepath.Join(dir, name)
	}
	return os.Open(path)
}

func ReadSecret(name string) (string, error) {
	f, err := OpenSecret(name)
	if err != nil {
		return "", err
	}
	defer f.Close()
	data, err := io.ReadAll(f)
	if err != nil {
		return "", err
	}
	value := strings.TrimSpace(string(data))
	if value == "" {
		return "", fmt.Errorf("empty secret file %q", f.Name())
	}
	return value, nil
}
