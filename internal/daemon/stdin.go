package daemon

import (
	"io"
	"os"
)

// stdin is a variable so that tests can close it.
var stdin io.Reader = os.Stdin

// watchStdin calls stop when the standard input ends, whatever the reason. Its
// content has no meaning. A read cannot be interrupted, so the goroutine lasts
// as long as the process.
func watchStdin(stop func()) {
	go func(r io.Reader) {
		_, _ = io.Copy(io.Discard, r)
		stop()
	}(stdin)
}
