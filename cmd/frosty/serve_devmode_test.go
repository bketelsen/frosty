//go:build devmode

package main

import "testing"

func TestDevListenRejectsNonLoopback(t *testing.T) {
	path := writeConfig(t, t.TempDir())
	for _, addr := range []string{"0.0.0.0:8080", "[::]:8080", ":8080", "example.invalid:8080", ""} {
		checkServeError(t, "loopback", "-config", path, "-dev-listen", addr)
	}
}
