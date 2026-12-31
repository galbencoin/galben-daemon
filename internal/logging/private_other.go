//go:build !unix && !windows

package logging

import "os"

// privateFile can only check the type of the file on this platform.
func privateFile(_ string, info os.FileInfo) bool {
	return info.Mode().IsRegular()
}
