// Package oserr classifies system errors that each platform reports with
// different codes.
package oserr

import (
	"errors"
	"os"

	"golang.org/x/sys/windows"
)

// AddressInUse reports whether another program already uses the port.
func AddressInUse(err error) bool { return errors.Is(err, windows.WSAEADDRINUSE) }

// Permission reports whether the system denied the operation. Windows also
// returns WSAEACCES for ports that the system has reserved.
func Permission(err error) bool {
	return errors.Is(err, os.ErrPermission) || errors.Is(err, windows.WSAEACCES)
}

// NoSpace reports whether the volume is full.
func NoSpace(err error) bool {
	return errors.Is(err, windows.ERROR_DISK_FULL) || errors.Is(err, windows.ERROR_HANDLE_DISK_FULL)
}

// BrokenPipe reports whether the other end of a pipe was closed.
func BrokenPipe(err error) bool {
	return errors.Is(err, windows.ERROR_BROKEN_PIPE) || errors.Is(err, windows.ERROR_NO_DATA)
}
