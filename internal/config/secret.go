package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// ReadSecret resolves relative names in systemd's credentials directory when set.
func ReadSecret(name string) (string, error) {
	path := name
	if dir := os.Getenv("CREDENTIALS_DIRECTORY"); dir != "" && !filepath.IsAbs(name) {
		if !filepath.IsLocal(name) {
			return "", fmt.Errorf("invalid credential path %q", name)
		}
		path = filepath.Join(dir, name)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	value := strings.TrimSpace(string(data))
	if value == "" {
		return "", fmt.Errorf("empty secret file %q", path)
	}
	return value, nil
}
