//go:build !linux

package delivery

import "errors"

func freeBytes(string) (uint64, error) {
	return 0, errors.New("free disk space is only checked on Linux")
}
