//go:build !windows

package daemon

import (
	"errors"
	"os"
)

// createPrivateDir creates a missing directory that only its owner can access.
// It does not change an existing one.
func createPrivateDir(path string) error {
	return os.MkdirAll(path, 0700)
}

// protectDir corrects the permissions of a directory that belongs to the
// daemon. It does not follow a link.
func protectDir(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return errors.New("expected a directory")
	}
	if info.Mode().Perm() == 0700 {
		return nil
	}
	return os.Chmod(path, 0700)
}

// pipeName has no use on this platform.
func pipeName() string { return "" }
