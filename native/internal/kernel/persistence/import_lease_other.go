//go:build !windows

package persistence

import (
	"errors"
	"os"
)

func leaseFrozenFile(path string) (*os.File, error) {
	return nil, errors.New("exclusive source read lease requires Windows")
}
