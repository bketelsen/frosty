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

// IsCredential reports whether OpenSecret resolves name in systemd's credentials
// directory. systemd makes that directory reachable only by the unit (mode 0550,
// with an ACL for the unit's user) and gives files mode 0440, so group bits there
// do not widen access.
func IsCredential(name string) bool {
	return os.Getenv("CREDENTIALS_DIRECTORY") != "" && !filepath.IsAbs(name) && filepath.IsLocal(name)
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
