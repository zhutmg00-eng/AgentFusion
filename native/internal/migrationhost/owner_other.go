//go:build !windows && !linux && !darwin && !freebsd && !netbsd && !openbsd && !dragonfly

package migrationhost

import (
	"errors"
	"os"
)

func lockOwner(string) (*os.File, error) {
	return nil, errors.New("this platform has no pilot writer lock")
}
