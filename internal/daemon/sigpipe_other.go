//go:build !unix

package daemon

// survivePipe has nothing to do, because this platform has no such signal.
func survivePipe() {}
