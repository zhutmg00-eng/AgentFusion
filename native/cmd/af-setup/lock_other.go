//go:build !windows

package main

import (
	"errors"
	"sync"
)

// Packaged deployment is Windows-only. Serialize unit-test transports in other builds.
var testLocks sync.Map

func setupLock(dir string) (func(), error) {
	if _, busy := testLocks.LoadOrStore(dir, true); busy {
		return nil, errors.New("setup facility busy")
	}
	return func() { testLocks.Delete(dir) }, nil
}
