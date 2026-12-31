//go:build !windows

package daemon

import "os"

// chmod changes who can access a file.
var chmod = os.Chmod
