//go:build !windows

// Package oserr classifies system errors that each platform reports with
// different codes.
package oserr

import (
	"errors"
	"syscall"
)

// AddressInUse reports whether another program already uses the port.
func AddressInUse(err error) bool { return errors.Is(err, syscall.EADDRINUSE) }

// Permission reports whether the system denied the operation.
func Permission(err error) bool {
	return errors.Is(err, syscall.EACCES) || errors.Is(err, syscall.EPERM)
}

// NoSpace reports whether the volume is full.
func NoSpace(err error) bool { return errors.Is(err, syscall.ENOSPC) }

// BrokenPipe reports whether the other end of a pipe was closed.
func BrokenPipe(err error) bool { return errors.Is(err, syscall.EPIPE) }
